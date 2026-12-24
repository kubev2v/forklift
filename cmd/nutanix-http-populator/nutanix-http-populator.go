// nutanix-http-populator downloads a Nutanix catalog image over HTTP and
// writes it into the target volume.
//
// Auth comes from the EnvFrom secret wired by the populator machinery:
//   - Basic Auth: user + password (Prism Element /file)
//   - Cookie header: Cookie env (Prism Central entity_download; also used if
//     entity_download is rewritten to v3 /file on the same host). The Cookie
//     value is the raw cookie string, not a "Cookie: …" header line.
//
// TLS: cacert env (mapped from ca.crt) and insecureSkipVerify.
//
// Concurrent downloads against one Prism are limited with k8s Leases (same
// slot pattern as the vSphere copy-offload populator).
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kubev2v/forklift/pkg/lib/clusterprofile"
	"github.com/kubev2v/forklift/pkg/lib/tlsconfig"
	"github.com/kubev2v/forklift/pkg/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/klog/v2"
)

const (
	maxDownloadAttempts       = 8
	downloadRetryBase         = 2 * time.Second
	entityDownloadPathPrefix  = "/entity_download/"
	httpDialTimeout           = 30 * time.Second
	httpResponseHeaderTimeout = 60 * time.Second
	httpBodyIdleTimeout       = 5 * time.Minute
)

var errBodyIdleTimeout = errors.New("download body idle timeout")

// statusError is returned for non-200 Prism HTTP responses. Error() keeps the
// status=NNN form so migration auth-failure detection can match the pod log.
type statusError struct {
	Code int
	Body string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("download failed: status=%d body=%q", e.Code, e.Body)
}

type config struct {
	volumePath           string
	url                  string
	pvcSize              int64
	crName               string
	crNS                 string
	ownerUID             string
	secretName           string
	leaseKey             string
	leaseNamespace       string
	leaseDurationSeconds int
	downloadSlots        int
}

func main() {
	cfg := &config{}
	flag.StringVar(&cfg.volumePath, "volume-path", "", "Path to populate (block device or disk.img)")
	flag.StringVar(&cfg.url, "url", "", "HTTP(S) download URL for the catalog image")
	flag.Int64Var(&cfg.pvcSize, "pvc-size", 0, "Size of the source disk (bytes)")
	flag.StringVar(&cfg.crName, "cr-name", "", "Custom Resource name")
	flag.StringVar(&cfg.crNS, "cr-namespace", "", "Custom Resource namespace")
	flag.StringVar(&cfg.ownerUID, "owner-uid", "", "Owner UID (target PVC UID), used as the progress label")
	flag.StringVar(&cfg.secretName, "secret-name", "", "Secret name (credentials via EnvFrom)")
	flag.StringVar(&cfg.leaseKey, "lease-key", "", "DNS label identifying the Prism provider for download leases")
	flag.StringVar(&cfg.leaseNamespace, "lease-namespace", "openshift-mtv", "Namespace for download lease objects")
	flag.IntVar(&cfg.leaseDurationSeconds, "lease-duration-seconds", 30, "Lease duration in seconds (renewed while downloading)")
	flag.IntVar(&cfg.downloadSlots, "download-slots", 2, "Max concurrent downloads for this lease key")
	flag.Parse()

	if cfg.volumePath == "" || cfg.url == "" {
		klog.Fatal("volume-path and url are required")
	}
	if cfg.pvcSize <= 0 {
		klog.Fatal("pvc-size must be greater than 0")
	}

	metrics.StartPrometheusEndpoint()

	progress := prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "nutanix_http_populator_progress",
			Help: "Percentage of the Nutanix disk downloaded over HTTP",
		},
		[]string{"ownerUID"},
	)
	if err := prometheus.Register(progress); err != nil {
		klog.Error("progress gauge not registered: ", err)
	}

	ctx := context.Background()
	run := func(ctx context.Context) error {
		klog.Infof("Downloading %s -> %s (pvc-size=%d)", cfg.url, cfg.volumePath, cfg.pvcSize)
		return download(ctx, cfg, progress)
	}

	if cfg.leaseKey != "" {
		locker, err := newDownloadLeaseLocker(cfg.downloadSlots, cfg.leaseNamespace, cfg.leaseDurationSeconds)
		if err != nil {
			fatalErr(err)
		}
		klog.Infof("Waiting for download lease key=%s slots=%d ns=%s", cfg.leaseKey, cfg.downloadSlots, cfg.leaseNamespace)
		err = locker.withLock(ctx, cfg.leaseKey, run)
		if err != nil {
			fatalErr(err)
		}
	} else {
		if err := run(ctx); err != nil {
			fatalErr(err)
		}
	}
	progress.WithLabelValues(cfg.ownerUID).Set(100)
	klog.Info("Finished populating the volume. Progress: 100%")
}

// fatalErr writes the error to the pod termination log so the migration
// controller can detect auth failures (e.g. status=401) and refresh cookies.
func fatalErr(err error) {
	msg := err.Error()
	if len(msg) > 4096 {
		msg = msg[:4096]
	}
	_ = os.WriteFile("/dev/termination-log", []byte(msg), 0o644)
	klog.Fatal(err)
}

// download tries the configured URL first. If that fails and the URL is an
// entity_download Location, rewrite to v3 /file on the same host and retry.
// Some AOS builds reject entity_download while /file still works.
func download(ctx context.Context, cfg *config, progress *prometheus.GaugeVec) error {
	err := downloadRetries(ctx, cfg, progress, cfg.url, false)
	if err == nil {
		return nil
	}
	fileURL, forceBasic, ok := entityDownloadFallback(err, cfg.url)
	if !ok {
		return err
	}
	auth := "Cookie"
	if forceBasic {
		auth = "Basic Auth"
	}
	klog.Warningf("entity_download failed (%v); falling back to %s with %s", err, fileURL, auth)
	return downloadRetries(ctx, cfg, progress, fileURL, forceBasic)
}

// entityDownloadFallback decides whether to rewrite a failed entity_download
// URL to v3 /file. status=401 is never rewritten so cookie refresh can run.
// When a Cookie is present, /file keeps that Cookie — Prism Central Basic Auth
// must not be sent to a Prism Element VIP.
func entityDownloadFallback(err error, rawURL string) (fileURL string, forceBasic bool, ok bool) {
	if err == nil {
		return "", false, false
	}
	var se *statusError
	if errors.As(err, &se) && se.Code == http.StatusUnauthorized {
		return "", false, false
	}
	fileURL, ok = entityDownloadToV3FileURL(rawURL)
	if !ok {
		return "", false, false
	}
	forceBasic = os.Getenv("Cookie") == ""
	return fileURL, forceBasic, true
}

func downloadRetries(ctx context.Context, cfg *config, progress *prometheus.GaugeVec, url string, forceBasic bool) error {
	var lastErr error
	for attempt := 1; attempt <= maxDownloadAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if attempt > 1 {
			progress.WithLabelValues(cfg.ownerUID).Set(0)
			delay := time.Duration(attempt-1) * downloadRetryBase
			klog.Infof("Retrying download attempt %d/%d after %v (last error: %v)",
				attempt, maxDownloadAttempts, delay, lastErr)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}

		lastErr = downloadOnce(ctx, cfg, progress, url, forceBasic, attempt)
		if lastErr == nil {
			return nil
		}
		if !isRetryable(lastErr) {
			return lastErr
		}
		klog.Warningf("Transient download failure on attempt %d/%d: %v",
			attempt, maxDownloadAttempts, lastErr)
	}
	return fmt.Errorf("download failed after %d attempts: %w", maxDownloadAttempts, lastErr)
}

func applyDownloadAuth(req *http.Request, forceBasic bool) error {
	// HTTPS only: cleartext would expose env/URL credentials and allow
	// unauthenticated image substitution on the path.
	if req.URL == nil || !strings.EqualFold(req.URL.Scheme, "https") {
		scheme := ""
		if req.URL != nil {
			scheme = req.URL.Scheme
		}
		return fmt.Errorf("refusing Prism download over %q (HTTPS required)", scheme)
	}
	if !forceBasic {
		if cookie := os.Getenv("Cookie"); cookie != "" {
			req.Header.Set("Cookie", cookie)
			return nil
		}
	}
	user := os.Getenv("user")
	password := os.Getenv("password")
	if user != "" || password != "" {
		req.SetBasicAuth(user, password)
	}
	return nil
}

func downloadOnce(ctx context.Context, cfg *config, progress *prometheus.GaugeVec, rawURL string, forceBasic bool, attempt int) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	if err := applyDownloadAuth(req, forceBasic); err != nil {
		return err
	}

	client := &http.Client{
		Timeout: 0,
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   httpDialTimeout,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSClientConfig:       tlsConfigFromEnv(),
			TLSHandshakeTimeout:   httpDialTimeout,
			ResponseHeaderTimeout: httpResponseHeaderTimeout,
		},
		CheckRedirect: func(redir *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if redir.URL == nil || !strings.EqualFold(redir.URL.Scheme, "https") {
				return fmt.Errorf("refusing redirect to non-HTTPS URL")
			}
			// Drop URL userinfo so a cleartext→HTTPS hop cannot carry it.
			redir.URL.User = nil
			return nil
		},
	}

	klog.Infof("Connecting to Prism (attempt %d/%d)...", attempt, maxDownloadAttempts)
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	klog.Infof("HTTP %d in %v (Content-Length=%s Transfer-Encoding=%s)",
		resp.StatusCode, time.Since(start).Round(time.Millisecond),
		resp.Header.Get("Content-Length"), resp.Header.Get("Transfer-Encoding"))
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(
			&idleReader{r: resp.Body, idle: httpBodyIdleTimeout}, 512))
		return &statusError{Code: resp.StatusCode, Body: string(body)}
	}

	file, err := openVolume(cfg.volumePath)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if err := resetVolume(file); err != nil {
		return err
	}

	read, err := copyBodyToVolume(ctx, cfg, progress, &idleReader{r: resp.Body, idle: httpBodyIdleTimeout}, file, start)
	if err != nil {
		return err
	}
	if err := verifyDownloadSize(read, resp.Header.Get("Content-Length"), cfg.pvcSize); err != nil {
		return err
	}
	klog.Infof("Download complete: %d bytes in %v", read, time.Since(start).Round(time.Millisecond))
	return nil
}

// verifyDownloadSize requires read == Content-Length, or pvc-size if unset.
// Short reads wrap io.ErrUnexpectedEOF for retry.
func verifyDownloadSize(read int64, contentLength string, pvcSize int64) error {
	if read == 0 {
		return fmt.Errorf("download returned empty body")
	}
	want, err := expectedDownloadBytes(contentLength, pvcSize)
	if err != nil {
		return err
	}
	if read == want {
		return nil
	}
	if read < want {
		return fmt.Errorf("download truncated: got %d bytes, want %d: %w", read, want, io.ErrUnexpectedEOF)
	}
	return fmt.Errorf("download oversized: got %d bytes, want %d", read, want)
}

func expectedDownloadBytes(contentLength string, pvcSize int64) (int64, error) {
	if contentLength != "" {
		n, err := strconv.ParseInt(contentLength, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid Content-Length %q: %w", contentLength, err)
		}
		if n > 0 {
			return n, nil
		}
	}
	if pvcSize > 0 {
		return pvcSize, nil
	}
	return 0, fmt.Errorf("no Content-Length or pvc-size to validate download size")
}

func copyBodyToVolume(
	ctx context.Context,
	cfg *config,
	progress *prometheus.GaugeVec,
	body io.Reader,
	file *os.File,
	start time.Time,
) (int64, error) {
	done := make(chan struct{})
	var read int64
	go reportDownloadProgress(cfg, progress, &read, done)

	buf := make([]byte, 1<<20)
	firstByte := true
	for {
		if err := ctx.Err(); err != nil {
			close(done)
			return read, err
		}
		n, rerr := body.Read(buf)
		if n > 0 {
			if firstByte {
				klog.Infof("First byte after %v", time.Since(start).Round(time.Millisecond))
				firstByte = false
			}
			if _, werr := file.Write(buf[:n]); werr != nil {
				close(done)
				return read, werr
			}
			read += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			close(done)
			return read, rerr
		}
	}
	close(done)
	return read, nil
}

func reportDownloadProgress(cfg *config, progress *prometheus.GaugeVec, read *int64, done <-chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			if cfg.pvcSize <= 0 {
				continue
			}
			pct := (float64(*read) / float64(cfg.pvcSize)) * 100
			if pct > 100 {
				pct = 100
			}
			progress.WithLabelValues(cfg.ownerUID).Set(pct)
			klog.Infof("Progress: %.0f%% (%d/%d bytes)", pct, *read, cfg.pvcSize)
		}
	}
}

// entityDownloadToV3FileURL rewrites a PE entity_download Location to the
// documented v3 image /file URL on the same host.
func entityDownloadToV3FileURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false
	}
	if !strings.HasPrefix(u.Path, entityDownloadPathPrefix) {
		return "", false
	}
	imageUUID := strings.TrimPrefix(u.Path, entityDownloadPathPrefix)
	if imageUUID == "" || strings.Contains(imageUUID, "/") {
		return "", false
	}
	u.Path = "/api/nutanix/v3/images/" + imageUUID + "/file"
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), true
}

func isRetryable(err error) bool {
	if err == nil {
		return false
	}
	// Parent cancel must not retry. ResponseHeaderTimeout (Go 1.26+) and
	// similar phase deadlines surface as context.DeadlineExceeded and should.
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, errBodyIdleTimeout) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) {
		return true
	}
	var se *statusError
	if errors.As(err, &se) {
		return se.Code == http.StatusTooManyRequests || se.Code == http.StatusServiceUnavailable
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	// Remaining transport strings are not always wrapped as typed errors.
	s := err.Error()
	return strings.Contains(s, "Server closed idle connection") ||
		strings.Contains(s, "timeout awaiting response headers")
}

// idleReader fails a Read that makes no progress within idle.
type idleReader struct {
	r    io.Reader
	idle time.Duration
	buf  []byte
}

func (i *idleReader) Read(p []byte) (int, error) {
	type result struct {
		n   int
		err error
	}
	// Read into a private buffer so a late unblock after idle timeout cannot
	// race-write into the caller's p. Close the underlying body on timeout so
	// the blocked Read returns and the goroutine exits. Reuse i.buf across
	// calls, clear it on timeout so a late write cannot touch a later Read.
	if cap(i.buf) < len(p) {
		i.buf = make([]byte, len(p))
	} else {
		i.buf = i.buf[:len(p)]
	}
	buf := i.buf
	ch := make(chan result, 1)
	go func() {
		n, err := i.r.Read(buf)
		ch <- result{n, err}
	}()
	timer := time.NewTimer(i.idle)
	defer timer.Stop()
	select {
	case res := <-ch:
		copy(p, buf[:res.n])
		return res.n, res.err
	case <-timer.C:
		i.buf = nil
		if c, ok := i.r.(io.Closer); ok {
			_ = c.Close()
		}
		return 0, errBodyIdleTimeout
	}
}

func openVolume(volumePath string) (*os.File, error) {
	flags := os.O_RDWR
	if strings.HasSuffix(volumePath, "disk.img") {
		flags |= os.O_CREATE
	}
	return os.OpenFile(volumePath, flags, 0650)
}

// resetVolume rewinds the target so a retry overwrites from offset 0 instead of appending.
func resetVolume(file *os.File) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := file.Truncate(0); err != nil {
		// Block devices often reject Truncate; seeking to 0 is enough there.
		klog.V(2).Infof("Truncate skipped: %v", err)
	}
	return nil
}

func tlsConfigFromEnv() *tls.Config {
	// Dial with the environment/default profile (Intermediate floor).
	cfg, err := tlsconfig.Client(clusterprofile.FromEnv(), nil)
	if err != nil {
		klog.Fatalf("failed to build the TLS client configuration: %v", err)
	}
	if os.Getenv("insecureSkipVerify") == "true" {
		cfg.InsecureSkipVerify = true // #nosec G402 - honoring the provider's insecureSkipVerify setting
	}
	if ca := os.Getenv("cacert"); ca != "" {
		pool := x509.NewCertPool()
		if pool.AppendCertsFromPEM([]byte(ca)) {
			cfg.RootCAs = pool
		}
	}
	return cfg
}
