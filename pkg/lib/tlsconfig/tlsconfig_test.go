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

package tlsconfig

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kubev2v/forklift/pkg/lib/clusterprofile"
)

func testProfile() *clusterprofile.Profile {
	return &clusterprofile.Profile{
		MinTLSVersion:    tls.VersionTLS12,
		CipherSuites:     []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
		CurvePreferences: []tls.CurveID{tls.CurveP256},
		Source:           clusterprofile.SourceDefault,
		Detail:           "test",
	}
}

type testCert struct {
	certPEM, keyPEM []byte
	certificate     *x509.Certificate
}

func makeCert(t *testing.T, commonName string, notBefore, notAfter time.Time) testCert {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return testCert{certPEM: certPEM, keyPEM: keyPEM, certificate: leaf}
}

func writePair(t *testing.T, dir string, tc testCert) (certFile, keyFile string) {
	t.Helper()
	certFile = filepath.Join(dir, "tls.crt")
	keyFile = filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, tc.certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, tc.keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func validPair(t *testing.T, commonName string) testCert {
	t.Helper()
	return makeCert(t, commonName, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
}

func TestServerRequiresProfile(t *testing.T) {
	_, err := Server(Options{})
	if err == nil {
		t.Fatal("expected an error when no profile is given")
	}
}

func TestServerExplicitPaths(t *testing.T) {
	dir := t.TempDir()
	tc := validPair(t, "explicit")
	certFile, keyFile := writePair(t, dir, tc)

	cfg, err := Server(Options{Profile: testProfile(), CertFile: certFile, KeyFile: keyFile})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %#x, want TLS 1.2", cfg.MinVersion)
	}
	if len(cfg.CurvePreferences) != 1 || cfg.CurvePreferences[0] != tls.CurveP256 {
		t.Errorf("CurvePreferences = %v, want [P-256]", cfg.CurvePreferences)
	}
	if cfg.GetCertificate == nil {
		t.Error("GetCertificate is nil; want hot-reloading loader")
	}
	leaf, err := cfg.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if got := leaf.Leaf.Subject.CommonName; got != "explicit" {
		t.Errorf("served certificate CN = %q, want %q", got, "explicit")
	}
}

func TestServerMissingCertFailsWithoutDevSelfSigned(t *testing.T) {
	_, err := Server(Options{Profile: testProfile(), CertFile: filepath.Join(t.TempDir(), "missing.crt"), KeyFile: filepath.Join(t.TempDir(), "missing.key")})
	if err == nil {
		t.Fatal("expected an error when the certificate is missing and dev-self-signed is off")
	}
}

func TestServerDevSelfSigned(t *testing.T) {
	t.Setenv(DevSelfSignedEnv, "true")
	// Isolate the convention path: an empty directory (no mounted pair).
	original := DefaultCertDir
	DefaultCertDir = t.TempDir()
	t.Cleanup(func() { DefaultCertDir = original })

	cfg, err := Server(Options{Profile: testProfile()})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Certificates) != 1 {
		t.Errorf("len(Certificates) = %d, want 1 (generated self-signed)", len(cfg.Certificates))
	}
}

func TestServerCertFileAndKeyFileMustBeTogether(t *testing.T) {
	_, err := Server(Options{Profile: testProfile(), CertFile: "only-cert.crt"})
	if err == nil {
		t.Fatal("expected an error when only CertFile is set")
	}
}

func TestValidateRejectsGarbage(t *testing.T) {
	dir := t.TempDir()
	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, []byte("not a pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, []byte("not a pem either"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Validate(certFile, keyFile); err == nil {
		t.Fatal("expected an error for garbage PEM input")
	}
}

func TestValidateRejectsExpired(t *testing.T) {
	dir := t.TempDir()
	tc := makeCert(t, "expired", time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour))
	certFile, keyFile := writePair(t, dir, tc)
	if err := Validate(certFile, keyFile); err == nil {
		t.Fatal("expected an error for an expired certificate")
	}
}

func TestValidateRejectsKeyMismatch(t *testing.T) {
	dir := t.TempDir()
	a := validPair(t, "a")
	b := validPair(t, "b")
	certFile, _ := writePair(t, dir, a)
	_, keyFile := writePair(t, t.TempDir(), b)
	if err := os.WriteFile(keyFile, b.keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Validate(certFile, keyFile); err == nil {
		t.Fatal("expected an error for a mismatched key")
	}
}

func TestHotReload(t *testing.T) {
	dir := t.TempDir()
	a := validPair(t, "rotation-a")
	b := validPair(t, "rotation-b")
	certFile, keyFile := writePair(t, dir, a)
	cfg, err := Server(Options{Profile: testProfile(), CertFile: certFile, KeyFile: keyFile})
	if err != nil {
		t.Fatal(err)
	}

	first, err := cfg.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if got := first.Leaf.Subject.CommonName; got != "rotation-a" {
		t.Fatalf("CN = %q, want rotation-a", got)
	}

	// Rotate the pair, forcing distinct mtimes.
	writePair(t, dir, b)
	mtime := time.Now().Add(time.Hour)
	if err := os.Chtimes(certFile, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(keyFile, mtime, mtime); err != nil {
		t.Fatal(err)
	}

	second, err := cfg.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if got := second.Leaf.Subject.CommonName; got != "rotation-b" {
		t.Errorf("CN = %q, want rotation-b after rotation", got)
	}
}

func TestHTTP2Compatible(t *testing.T) {
	cases := []struct {
		name string
		list []uint16
		want bool
	}{
		{"nil (Go default)", nil, true},
		{"AES-128-GCM RSA", []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256}, true},
		{"AES-128-GCM ECDSA", []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256}, true},
		{"AES-256-only", []uint16{tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384}, false},
		{"no 128-GCM among others", []uint16{tls.TLS_AES_128_GCM_SHA256, tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HTTP2Compatible(tc.list); got != tc.want {
				t.Errorf("HTTP2Compatible(%v) = %v, want %v", tc.list, got, tc.want)
			}
		})
	}
}

func TestNewServerTimeouts(t *testing.T) {
	cfg := NewServer(":0", http.NewServeMux(), &tls.Config{})
	if cfg.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want 10s", cfg.ReadHeaderTimeout)
	}
	if cfg.ReadTimeout != 60*time.Second {
		t.Errorf("ReadTimeout = %v, want 60s", cfg.ReadTimeout)
	}
	if cfg.WriteTimeout != 60*time.Second {
		t.Errorf("WriteTimeout = %v, want 60s", cfg.WriteTimeout)
	}
	if cfg.IdleTimeout != 120*time.Second {
		t.Errorf("IdleTimeout = %v, want 120s", cfg.IdleTimeout)
	}
}

func TestNewServerHTTP2Gating(t *testing.T) {
	// Incompatible TLS <= 1.2 cipher list: HTTP/2 must be disabled explicitly.
	cfg := NewServer(":0", http.NewServeMux(), &tls.Config{
		CipherSuites: []uint16{tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384},
	})
	if cfg.Protocols == nil || !cfg.Protocols.HTTP1() || cfg.Protocols.HTTP2() {
		t.Errorf("Protocols = %v, want HTTP/1 only", cfg.Protocols)
	}
	// Compatible cipher list: default (auto) protocol set, HTTP/2 allowed.
	cfg = NewServer(":0", http.NewServeMux(), &tls.Config{
		CipherSuites: []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
	})
	if cfg.Protocols != nil {
		t.Errorf("Protocols = %v, want nil (Go default: HTTP/1 + auto HTTP/2)", cfg.Protocols)
	}
	// TLS 1.3-only (Modern) cipher list: HTTP/2-compatible.
	cfg = NewServer(":0", http.NewServeMux(), &tls.Config{
		CipherSuites: []uint16{tls.TLS_AES_128_GCM_SHA256, tls.TLS_AES_256_GCM_SHA384, tls.TLS_CHACHA20_POLY1305_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
	})
	if cfg.Protocols != nil {
		t.Errorf("Protocols = %v, want nil (HTTP/2 allowed)", cfg.Protocols)
	}
}

func TestNewServerTimeoutsOverride(t *testing.T) {
	cfg := NewServer(":0", http.NewServeMux(), &tls.Config{}, Timeouts{
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	})
	if cfg.ReadTimeout != 0 || cfg.WriteTimeout != 0 {
		t.Errorf("ReadTimeout/WriteTimeout = %v/%v, want 0 (disabled)", cfg.ReadTimeout, cfg.WriteTimeout)
	}
	if cfg.ReadHeaderTimeout != 10*time.Second || cfg.IdleTimeout != 120*time.Second {
		t.Errorf("ReadHeaderTimeout/IdleTimeout = %v/%v, want 10s/120s", cfg.ReadHeaderTimeout, cfg.IdleTimeout)
	}
}

func TestClientHonorsProfile(t *testing.T) {
	cfg, err := Client(testProfile(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %#x, want TLS 1.2", cfg.MinVersion)
	}
	if len(cfg.CurvePreferences) != 1 || cfg.CurvePreferences[0] != tls.CurveP256 {
		t.Errorf("CurvePreferences = %v, want [P-256]", cfg.CurvePreferences)
	}
	if cfg.RootCAs != nil {
		t.Error("RootCAs should be nil (system pool) when no pool is given")
	}
}

func TestClientRequiresProfile(t *testing.T) {
	_, err := Client(nil, nil)
	if err == nil {
		t.Fatal("expected an error when no profile is given")
	}
}

func TestServerMTLSConfiguresClientAuth(t *testing.T) {
	dir := t.TempDir()
	tc := validPair(t, "mtls")
	certFile, keyFile := writePair(t, dir, tc)
	pool := x509.NewCertPool()
	pool.AddCert(tc.certificate)

	cfg, err := Server(Options{Profile: testProfile(), CertFile: certFile, KeyFile: keyFile, ClientCAs: pool, RequireClientCert: true})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Errorf("ClientAuth = %v, want RequireAndVerifyClientCert", cfg.ClientAuth)
	}
	if cfg.ClientCAs != pool {
		t.Error("ClientCAs were not propagated")
	}
}
