package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// blockingCloser hangs in Read until Close, matching a stalled HTTP body.
type blockingCloser struct {
	closed atomic.Bool
	wait   chan struct{}
}

func (b *blockingCloser) Read(p []byte) (int, error) {
	<-b.wait
	if b.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	return 0, io.EOF
}

func (b *blockingCloser) Close() error {
	if b.closed.CompareAndSwap(false, true) {
		close(b.wait)
	}
	return nil
}

func TestIdleReaderTimeoutClosesBody(t *testing.T) {
	body := &blockingCloser{wait: make(chan struct{})}
	t.Cleanup(func() { _ = body.Close() })
	r := &idleReader{r: body, idle: 20 * time.Millisecond}
	n, err := r.Read(make([]byte, 32))
	if n != 0 || err != errBodyIdleTimeout {
		t.Fatalf("got n=%d err=%v, want idle timeout", n, err)
	}
	if !body.closed.Load() {
		t.Fatal("expected underlying body to be closed so the Read goroutine can exit")
	}
}

func TestVerifyDownloadSize(t *testing.T) {
	tests := []struct {
		name          string
		read          int64
		contentLength string
		pvcSize       int64
		wantErr       string
		wantRetryable bool
	}{
		{
			name:          "content-length match",
			read:          100,
			contentLength: "100",
			pvcSize:       100,
		},
		{
			name:          "content-length truncated",
			read:          50,
			contentLength: "100",
			pvcSize:       100,
			wantErr:       "download truncated",
			wantRetryable: true,
		},
		{
			name:          "prefer content-length over pvc-size",
			read:          100,
			contentLength: "100",
			pvcSize:       200,
		},
		{
			name:    "chunked match pvc-size",
			read:    100,
			pvcSize: 100,
		},
		{
			name:          "chunked truncated vs pvc-size",
			read:          50,
			pvcSize:       100,
			wantErr:       "download truncated",
			wantRetryable: true,
		},
		{
			name:    "empty body",
			read:    0,
			pvcSize: 100,
			wantErr: "empty body",
		},
		{
			name:          "oversized vs content-length",
			read:          150,
			contentLength: "100",
			pvcSize:       100,
			wantErr:       "download oversized",
		},
		{
			name:          "invalid content-length",
			read:          10,
			contentLength: "nope",
			pvcSize:       10,
			wantErr:       "invalid Content-Length",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := verifyDownloadSize(tt.read, tt.contentLength, tt.pvcSize)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tt.wantErr)
			}
			if tt.wantRetryable != isRetryable(err) {
				t.Fatalf("isRetryable=%v want %v for %v", isRetryable(err), tt.wantRetryable, err)
			}
		})
	}
}

func TestApplyDownloadAuth_RejectsHTTP(t *testing.T) {
	t.Setenv("Cookie", "")
	t.Setenv("user", "")
	t.Setenv("password", "")
	req, err := http.NewRequest(http.MethodGet, "http://pe.example:9440/file", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyDownloadAuth(req, false); err == nil {
		t.Fatal("expected HTTP downloads to be rejected")
	}
}

func TestApplyDownloadAuth_RejectsHTTPWithURLUserinfo(t *testing.T) {
	t.Setenv("Cookie", "")
	t.Setenv("user", "")
	t.Setenv("password", "")
	req, err := http.NewRequest(http.MethodGet, "http://name:secret@pe.example:9440/file", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyDownloadAuth(req, false); err == nil {
		t.Fatal("expected HTTP URL with userinfo to be rejected before send")
	}
}

func TestApplyDownloadAuth_HTTPSWithBasicAuth(t *testing.T) {
	t.Setenv("Cookie", "")
	t.Setenv("user", "admin")
	t.Setenv("password", "secret")
	req, err := http.NewRequest(http.MethodGet, "https://pe.example:9440/file", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyDownloadAuth(req, true); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := req.BasicAuth(); !ok {
		t.Fatal("expected Basic Auth to be set")
	}
}

func TestEntityDownloadToV3FileURL(t *testing.T) {
	got, ok := entityDownloadToV3FileURL("https://pe.example:9440/entity_download/abc-uuid")
	if !ok {
		t.Fatal("expected rewrite")
	}
	want := "https://pe.example:9440/api/nutanix/v3/images/abc-uuid/file"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if _, ok := entityDownloadToV3FileURL("https://pe.example:9440/api/nutanix/v3/images/abc/file"); ok {
		t.Fatal("v3 /file must not rewrite")
	}
}

func TestEntityDownloadFallback_Preserves401(t *testing.T) {
	raw := "https://pe.example:9440/entity_download/abc-uuid"
	t.Setenv("Cookie", "session=abc")
	_, _, ok := entityDownloadFallback(&statusError{Code: http.StatusUnauthorized, Body: "expired"}, raw)
	if ok {
		t.Fatal("status=401 must not fall back")
	}
}

func TestEntityDownloadFallback_CookiePath(t *testing.T) {
	raw := "https://pe.example:9440/entity_download/abc-uuid"
	wantFile := "https://pe.example:9440/api/nutanix/v3/images/abc-uuid/file"
	t.Setenv("Cookie", "session=abc")
	fileURL, forceBasic, ok := entityDownloadFallback(&statusError{Code: http.StatusServiceUnavailable}, raw)
	if !ok {
		t.Fatal("expected fallback")
	}
	if fileURL != wantFile {
		t.Fatalf("fileURL=%q want %q", fileURL, wantFile)
	}
	if forceBasic {
		t.Fatal("Cookie path must not force Basic Auth against PE")
	}
}

func TestEntityDownloadFallback_BasicAuth(t *testing.T) {
	raw := "https://pe.example:9440/entity_download/abc-uuid"
	wantFile := "https://pe.example:9440/api/nutanix/v3/images/abc-uuid/file"
	t.Setenv("Cookie", "")
	fileURL, forceBasic, ok := entityDownloadFallback(&statusError{Code: http.StatusServiceUnavailable}, raw)
	if !ok {
		t.Fatal("expected fallback")
	}
	if fileURL != wantFile {
		t.Fatalf("fileURL=%q want %q", fileURL, wantFile)
	}
	if !forceBasic {
		t.Fatal("expected Basic Auth when no Cookie is present")
	}
}

func TestEntityDownloadFallback_NonEntityDownload(t *testing.T) {
	_, _, ok := entityDownloadFallback(
		&statusError{Code: http.StatusServiceUnavailable},
		"https://pe.example:9440/api/nutanix/v3/images/abc/file",
	)
	if ok {
		t.Fatal("v3 /file must not fall back")
	}
}

func TestIsRetryable(t *testing.T) {
	if isRetryable(context.Canceled) {
		t.Fatal("context.Canceled must not retry")
	}
	if !isRetryable(context.DeadlineExceeded) {
		t.Fatal("context.DeadlineExceeded (response-header timeout) must retry")
	}
	if !isRetryable(errBodyIdleTimeout) {
		t.Fatal("body idle timeout must retry")
	}
	if !isRetryable(syscall.ECONNRESET) {
		t.Fatal("ECONNRESET must retry")
	}
	if !isRetryable(&statusError{Code: http.StatusTooManyRequests}) {
		t.Fatal("status 429 must retry")
	}
	if isRetryable(&statusError{Code: http.StatusUnauthorized}) {
		t.Fatal("status 401 must not retry")
	}
	if isRetryable(nil) {
		t.Fatal("nil must not retry")
	}
}
