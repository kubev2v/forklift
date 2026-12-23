/*
Copyright 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package tlsconfig is the single serving/dialing TLS engine for Forklift
// components. It materializes a *tls.Config from a clusterprofile.Profile,
// resolves serving certificates (explicit paths → the shared
// /var/run/secrets/serving-cert convention → error, or a loudly-logged,
// dev-only self-signed certificate behind FORKLIFT_DEV_SELF_SIGNED=true),
// hot-reloads rotated certificates via GetCertificate, and constructs
// http.Servers with hardened timeouts.
package tlsconfig

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/kubev2v/forklift/pkg/lib/clusterprofile"
	"github.com/kubev2v/forklift/pkg/lib/logging"

	"k8s.io/client-go/util/cert"
)

// DefaultCertDir is the shared serving-cert convention directory.
// OpenShift service-ca (or cert-manager on vanilla Kubernetes) mints the
// tls.crt/tls.key pair there.
// A package var (not a const) so tests can point the convention at a
// temporary directory; do not change it in production code.
var DefaultCertDir = "/var/run/secrets/serving-cert"

// DefaultCertFile and DefaultKeyFile are the conventional file names.
const (
	DefaultCertFile = "tls.crt"
	DefaultKeyFile  = "tls.key"
)

// DevSelfSignedEnv enables the dev/e2e-only self-signed fallback.
const DevSelfSignedEnv = "FORKLIFT_DEV_SELF_SIGNED"

// HTTP2Compatible reports whether cipherSuites permits HTTP/2.
// Go requires at least one of TLS_ECDHE_(RSA|ECDSA)_WITH_AES_128_GCM_SHA256;
// an empty list is compatible (the Go default set includes both).
// controller-runtime's metrics server pre-sets NextProtos: [h2], which
// makes the server refuse to start otherwise.
func HTTP2Compatible(cipherSuites []uint16) bool {
	if len(cipherSuites) == 0 {
		return true
	}
	for _, s := range cipherSuites {
		if s == tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256 ||
			s == tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256 {
			return true
		}
	}
	return false
}

// ConventionServingCertPresent reports whether the shared serving-cert
// convention pair exists.
func ConventionServingCertPresent() bool {
	_, err := os.Stat(filepath.Join(DefaultCertDir, DefaultCertFile))
	return err == nil
}

var log = logging.WithName("tlsconfig")

// Options control Server().
type Options struct {
	// Profile is required.
	Profile *clusterprofile.Profile
	// CertFile/KeyFile are explicit paths. Empty means the default
	// convention (DefaultCertDir) is used.
	CertFile, KeyFile string
	// ClientCAs enables mTLS client certificate verification.
	ClientCAs *x509.CertPool
	// RequireClientCert requires and verifies client certificates.
	RequireClientCert bool
	// DevSelfSigned allows a throwaway self-signed certificate when no
	// certificate is available. Dev/e2e only. Can also be enabled with
	// FORKLIFT_DEV_SELF_SIGNED=true.
	DevSelfSigned bool
}

// configBase builds the profile/auth portion of the serving config.
// CipherSuites only apply to TLS <= 1.2; TLS 1.3 suites are not
// configurable in Go. CurvePreferences applies to all TLS versions.
func configBase(profile *clusterprofile.Profile, clientCAs *x509.CertPool, requireClientCert bool) *tls.Config {
	cfg := &tls.Config{
		MinVersion:       profile.MinTLSVersion,
		CipherSuites:     profile.CipherSuites,
		CurvePreferences: profile.CurvePreferences,
	}
	if clientCAs != nil {
		cfg.ClientCAs = clientCAs
		if requireClientCert {
			cfg.ClientAuth = tls.RequireAndVerifyClientCert
		} else {
			cfg.ClientAuth = tls.VerifyClientCertIfGiven
		}
	}
	return cfg
}

// certFiles resolves certificate paths: explicit paths when given, else
// the serving-cert convention.
func certFiles(certFile, keyFile string) (string, string) {
	if certFile != "" {
		return certFile, keyFile
	}
	return filepath.Join(DefaultCertDir, DefaultCertFile), filepath.Join(DefaultCertDir, DefaultKeyFile)
}

// devSelfSignedEnabled resolves the option, including the env var.
func devSelfSignedEnabled(enabled bool) bool {
	return enabled || os.Getenv(DevSelfSignedEnv) == "true"
}

// SelfSigned returns a throwaway self-signed *tls.Config for endpoints that
// are scraped over HTTPS by a client that does not verify the certificate —
// the populator /metrics endpoints, scraped by the volume-populator
// machinery at https://<PodIP>:8443/metrics with InsecureSkipVerify.
// Do not use this for anything user-facing.
func SelfSigned(profile *clusterprofile.Profile) (*tls.Config, error) {
	if profile == nil {
		return nil, errors.New("tlsconfig: a clusterprofile.Profile is required")
	}
	cfg := configBase(profile, nil, false)
	if err := withSelfSigned(cfg, "generating a throwaway self-signed certificate for a metrics endpoint (scraped with InsecureSkipVerify)"); err != nil {
		return nil, err
	}
	return cfg, nil
}

// withSelfSigned fills cfg with a throwaway self-signed certificate.
// reason is logged to explain why a throwaway cert is acceptable there.
func withSelfSigned(cfg *tls.Config, reason string) error {
	log.Info(reason)
	certPEM, keyPEM, err := cert.GenerateSelfSignedCertKey("", nil, nil)
	if err != nil {
		return fmt.Errorf("tlsconfig: failed to generate a self-signed certificate: %w", err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return fmt.Errorf("tlsconfig: failed to load the generated self-signed certificate: %w", err)
	}
	cfg.Certificates = []tls.Certificate{pair}
	return nil
}

// Server builds the *tls.Config for a Forklift HTTPS server.
// Certificate resolution order: explicit paths → DefaultCertDir
// ({tls.crt,tls.key}) → error (self-signed only when dev-self-signed is
// enabled). The certificate is validated at startup; failures are returned
// to the caller (fail-fast with clear logs). Rotated files are picked up
// without a restart via GetCertificate.
func Server(opts Options) (*tls.Config, error) {
	if opts.Profile == nil {
		return nil, errors.New("tlsconfig: a clusterprofile.Profile is required")
	}
	if opts.RequireClientCert && opts.ClientCAs == nil {
		return nil, errors.New("tlsconfig: RequireClientCert requires a ClientCAs pool")
	}
	if (opts.CertFile == "") != (opts.KeyFile == "") {
		return nil, errors.New("tlsconfig: CertFile and KeyFile must be set together")
	}
	opts.DevSelfSigned = devSelfSignedEnabled(opts.DevSelfSigned)

	cfg := configBase(opts.Profile, opts.ClientCAs, opts.RequireClientCert)
	certFile, keyFile := certFiles(opts.CertFile, opts.KeyFile)
	if _, err := os.Stat(certFile); err == nil {
		// Startup validation; the validated pair seeds the loader.
		pair, err := loadCertificate(certFile, keyFile)
		if err != nil {
			return nil, err
		}
		cfg.GetCertificate = certificateLoader(certFile, keyFile, pair)
		return cfg, nil
	}
	if opts.CertFile != "" {
		// Explicit paths were given but the certificate is unusable.
		if err := Validate(opts.CertFile, opts.KeyFile); err != nil {
			return nil, err
		}
	}
	if !opts.DevSelfSigned {
		return nil, fmt.Errorf("tlsconfig: no serving certificate found at %s (and %s); refusing to start without one", certFile, keyFile)
	}
	if err := withSelfSigned(cfg, "no serving certificate found; FORKLIFT_DEV_SELF_SIGNED is set — generating a throwaway self-signed certificate (dev/e2e only)"); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Timeouts control the http.Server deadlines. A zero duration disables the
// corresponding deadline (Go treats 0 as no timeout).
type Timeouts struct {
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
}

// DefaultTimeouts returns the hardened deadlines used by NewServer.
func DefaultTimeouts() Timeouts {
	return Timeouts{
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// Client builds the *tls.Config for a Forklift HTTPS dialer honoring the
// given profile. A nil caPool means the system pool is used.
func Client(profile *clusterprofile.Profile, caPool *x509.CertPool) (*tls.Config, error) {
	if profile == nil {
		return nil, errors.New("tlsconfig: a clusterprofile.Profile is required")
	}
	return &tls.Config{
		MinVersion:       profile.MinTLSVersion,
		CipherSuites:     profile.CipherSuites,
		CurvePreferences: profile.CurvePreferences,
		RootCAs:          caPool,
	}, nil
}

// NewServer constructs an *http.Server with hardened timeouts.
// A single Timeouts argument may be passed to override the defaults — e.g.
// the OVA proxy upload endpoint disables its whole-body deadlines there.
// A zero field in a provided Timeouts disables that deadline. When no
// Timeouts is given, DefaultTimeouts() is used.
func NewServer(addr string, handler http.Handler, cfg *tls.Config, timeouts ...Timeouts) *http.Server {
	t := DefaultTimeouts()
	if len(timeouts) > 0 {
		t = timeouts[0]
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		TLSConfig:         cfg,
		ReadHeaderTimeout: t.ReadHeaderTimeout,
		ReadTimeout:       t.ReadTimeout,
		WriteTimeout:      t.WriteTimeout,
		IdleTimeout:       t.IdleTimeout,
	}
	// HTTP/2 requires an ECDHE AES-128-GCM-SHA256 suite. Rather than rely on
	// Go's automatic HTTP/2 fallback logging, disable HTTP/2 explicitly when
	// the selected TLS <= 1.2 profile cannot negotiate it. TLS 1.3-only
	// profiles are always HTTP/2-compatible.
	if !HTTP2Compatible(cfg.CipherSuites) {
		protocols := &http.Protocols{}
		protocols.SetHTTP1(true)
		srv.Protocols = protocols
	}
	return srv
}

// loadCertificate loads, parses, and checks the validity window of the
// pair, returning the parsed key pair (Leaf set).
func loadCertificate(certFile, keyFile string) (*tls.Certificate, error) {
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("tlsconfig: failed to load certificate %s and key %s: %w", certFile, keyFile, err)
	}
	if len(pair.Certificate) == 0 {
		return nil, fmt.Errorf("tlsconfig: no certificates found in %s", certFile)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("tlsconfig: failed to parse certificate in %s: %w", certFile, err)
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) {
		return nil, fmt.Errorf("tlsconfig: certificate in %s is not valid before %s", certFile, leaf.NotBefore)
	}
	if now.After(leaf.NotAfter) {
		return nil, fmt.Errorf("tlsconfig: certificate in %s expired on %s", certFile, leaf.NotAfter)
	}
	pair.Leaf = leaf
	return &pair, nil
}

// Validate checks that the PEM pair parses, the certificate is within its
// validity window, and the key matches the certificate.
func Validate(certFile, keyFile string) error {
	_, err := loadCertificate(certFile, keyFile)
	return err
}

// certificateLoader returns a GetCertificate func that reads the pair from
// disk on every handshake, mtime-cached, so service-ca rotation needs no
// pod restart. seed is the pair validated at startup (may be nil). A
// rotation that fails to parse or fails the validity window leaves the
// last good certificate (starting with the seed) in place.
//
// The seed's mtimes are deliberately left unset: the first handshake
// reloads from disk, so a rotation that happens between the startup
// validation and this loader's construction is picked up instead of
// binding the seed to the new files' timestamps.
func certificateLoader(certFile, keyFile string, seed *tls.Certificate) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	var (
		mu        sync.Mutex
		cached    = seed
		certMtime time.Time
		keyMtime  time.Time
	)
	return func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		cstat, cerr := os.Stat(certFile)
		kstat, kerr := os.Stat(keyFile)
		if cerr == nil && kerr == nil {
			mu.Lock()
			defer mu.Unlock()
			if cached != nil && cstat.ModTime().Equal(certMtime) && kstat.ModTime().Equal(keyMtime) {
				return cached, nil
			}
			pair, err := loadCertificate(certFile, keyFile)
			if err != nil {
				if cached != nil {
					log.Error(err, "failed to reload the rotated serving certificate; keeping the previous one")
					return cached, nil
				}
				return nil, err
			}
			cached = pair
			certMtime, keyMtime = cstat.ModTime(), kstat.ModTime()
			return cached, nil
		}
		mu.Lock()
		defer mu.Unlock()
		if cached != nil {
			log.Error(nil, "serving certificate files are unreadable; keeping the previous one", "certError", cerr, "keyError", kerr)
			return cached, nil
		}
		if cerr != nil {
			return nil, cerr
		}
		return nil, kerr
	}
}
