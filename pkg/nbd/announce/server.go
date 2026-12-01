// Package announce serves a mutual-TLS HTTPS endpoint that lists the exported disks.
package announce

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Server announces the current set of exports over HTTPS with mutual TLS.
type Server struct {
	http *http.Server

	mu     sync.RWMutex
	byPort map[int]Export
}

// New builds an HTTPS server that presents ServerCert/ServerKey from certsDir
// and requires a client certificate signed by CACert.
func New(addr, certsDir string) (*Server, error) {
	certPEM, err := os.ReadFile(filepath.Join(certsDir, ServerCert))
	if err != nil {
		return nil, fmt.Errorf("reading server certificate: %w", err)
	}
	key, err := os.ReadFile(filepath.Join(certsDir, ServerKey))
	if err != nil {
		return nil, fmt.Errorf("reading server key: %w", err)
	}
	cert, err := tls.X509KeyPair(certPEM, key)
	if err != nil {
		return nil, fmt.Errorf("loading server keypair: %w", err)
	}

	caPEM, err := os.ReadFile(filepath.Join(certsDir, CACert))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", CACert, err)
	}
	// Activation compares the running process's directory with the expected generation.
	if name := filepath.Base(certsDir); strings.HasPrefix(name, "certs-") && Generation(caPEM, certPEM) != name {
		return nil, fmt.Errorf("credentials do not match published generation %s", name)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("%s contained no valid certificates", CACert)
	}

	s := &Server{byPort: make(map[int]Export)}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /disks", s.handleDisks)
	mux.HandleFunc("GET /", s.handleDisks)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})

	s.http = &http.Server{
		Addr:    addr,
		Handler: mux,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    pool,
		},
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s, nil
}

// SetReady publishes or withdraws the export at its assigned port.
func (s *Server) SetReady(e Export, ready bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ready {
		s.byPort[e.Port] = e
	} else {
		delete(s.byPort, e.Port)
	}
}

func (s *Server) handleDisks(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	exports := make([]Export, 0, len(s.byPort))
	for _, port := range slices.Sorted(maps.Keys(s.byPort)) {
		exports = append(exports, s.byPort[port])
	}
	s.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(exports); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// ListenAndServe starts serving. The key/cert are already loaded into TLSConfig, so
// the empty string arguments to ServeTLS are intentional.
func (s *Server) ListenAndServe() error {
	ln, err := tls.Listen("tcp", s.http.Addr, s.http.TLSConfig)
	if err != nil {
		return err
	}
	return s.http.Serve(ln)
}

// Shutdown gracefully stops the server.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.http.Shutdown(ctx)
}
