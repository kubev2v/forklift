// Package announce serves a mutual-TLS HTTPS endpoint that lists the exported disks.
package announce

import (
	"context"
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

	"github.com/kubev2v/forklift/pkg/lib/clusterprofile"
	"github.com/kubev2v/forklift/pkg/lib/tlsconfig"
)

// Server announces the current set of exports over HTTPS with mutual TLS.
type Server struct {
	http *http.Server

	mu     sync.RWMutex
	byPort map[int]Export
}

// New builds an HTTPS server that presents ServerCert/ServerKey from certsDir
// and requires a client certificate signed by CACert. The TLS configuration
// honors the FORKLIFT_TLS_PROFILE environment variable (the appliance never
// sees the apiserver CR) via pkg/lib/tlsconfig.
func New(addr, certsDir string) (*Server, error) {
	certPEM, err := os.ReadFile(filepath.Join(certsDir, ServerCert))
	if err != nil {
		return nil, fmt.Errorf("reading server certificate: %w", err)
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

	// Appliances map FORKLIFT_TLS_PROFILE (shipped in orchestrator.env);
	// they have no route to the apiserver CR.
	profile := clusterprofile.FromEnv()
	cfg, err := tlsconfig.Server(tlsconfig.Options{
		Profile:           profile,
		CertFile:          filepath.Join(certsDir, ServerCert),
		KeyFile:           filepath.Join(certsDir, ServerKey),
		ClientCAs:         pool,
		RequireClientCert: true,
	})
	if err != nil {
		return nil, fmt.Errorf("configuring TLS: %w", err)
	}

	s.http = tlsconfig.NewServer(addr, mux, cfg)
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

// ListenAndServe starts serving. The TLS config carries a hot-reloading
// GetCertificate, so rotation of the certs directory does not need a restart.
func (s *Server) ListenAndServe() error {
	return s.http.ListenAndServeTLS("", "")
}

// Shutdown gracefully stops the server.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.http.Shutdown(ctx)
}
