package nutanix

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// authServer answers every request with an empty entity list, except that it
// returns 401 for all requests once reject is set, or for requests to
// rejectPath when that is set.
type authServer struct {
	*httptest.Server
	reject     atomic.Bool
	rejectPath string
	failPath   string
	requests   atomic.Int32
}

func newAuthServer(t *testing.T) *authServer {
	t.Helper()
	s := &authServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		switch {
		case s.reject.Load() || (s.rejectPath != "" && r.URL.Path == s.rejectPath):
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"state": "ERROR", "code": 401, "details": "User locked out"}`))
		case s.failPath != "" && r.URL.Path == s.failPath:
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"entities":[]}`))
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// TestRun_StopsOnAuthFailure verifies that the first 401 stops collection
// rather than retrying the rejected credentials.
func TestRun_StopsOnAuthFailure(t *testing.T) {
	server := newAuthServer(t)
	collector, _ := newTestCollector(t, server.URL)
	collector.phase = Refresh
	collector.parity.Store(true)

	server.reject.Store(true)
	start := time.Now()
	_ = collector.run()

	if time.Since(start) >= RetryInterval {
		t.Fatal("expected run() to stop without waiting for the retry interval")
	}
	if collector.AuthFailure() == nil {
		t.Fatal("expected AuthFailure() to report the rejected credentials")
	}
	if !collector.canceled() {
		t.Fatal("expected the collector to be stopped after an auth failure")
	}
	if collector.HasParity() {
		t.Fatal("expected parity to be cleared after an auth failure")
	}
}

// TestRun_NonAuthFailureKeepsRunning verifies that other errors keep the
// existing retry behavior.
func TestRun_NonAuthFailureKeepsRunning(t *testing.T) {
	server := newAuthServer(t)
	server.failPath = "/api/nutanix/v3/hosts/list"
	collector, _ := newTestCollector(t, server.URL)
	collector.phase = Refresh

	// Call collect() directly so the test doesn't wait for the retry interval.
	if err := collector.collect(); err == nil {
		t.Fatal("expected collect() to fail on HTTP 500")
	}
	if collector.AuthFailure() != nil {
		t.Fatal("did not expect an auth failure for HTTP 500")
	}
	if collector.canceled() {
		t.Fatal("did not expect the collector to stop for HTTP 500")
	}
}

// TestStorageContainers_AuthFailurePropagates verifies that a 401 from the
// best-effort storage collection still stops collection.
func TestStorageContainers_AuthFailurePropagates(t *testing.T) {
	server := newAuthServer(t)
	server.rejectPath = storageContainersV2Path
	collector, _ := newTestCollector(t, server.URL)

	err := collector.storageContainers()
	if !isAuthFailure(err) {
		t.Fatalf("expected a 401 from storage collection to propagate, got %v", err)
	}
}

// TestStorageContainers_OtherFailureIgnored verifies that non-auth storage
// failures remain best-effort.
func TestStorageContainers_OtherFailureIgnored(t *testing.T) {
	server := newAuthServer(t)
	server.failPath = storageContainersV2Path
	collector, _ := newTestCollector(t, server.URL)

	if err := collector.storageContainers(); err != nil {
		t.Fatalf("expected non-auth storage failures to be ignored, got %v", err)
	}
}

// TestStopForAuthFailure_KeepsFirstError verifies that the first error that
// stopped collection is the one reported.
func TestStopForAuthFailure_KeepsFirstError(t *testing.T) {
	server := newAuthServer(t)
	collector, _ := newTestCollector(t, server.URL)

	server.reject.Store(true)
	_, first := collector.client.web.Get(server.URL+"/first", nil)
	_, second := collector.client.web.Get(server.URL+"/second", nil)
	collector.StopForAuthFailure(first)
	collector.StopForAuthFailure(second)

	if collector.AuthFailure() != first {
		t.Fatalf("expected the first error to be kept, got %v", collector.AuthFailure())
	}
}

// TestRefresh_ExternalAuthStopKeepsParityFalse verifies that an authentication
// stop, issued by the reconciler while a refresh is in flight, cannot publish
// parity afterwards. collect() returns nil in that case (the run loop is
// cancelled), which used to overwrite the parity clear.
func TestRefresh_ExternalAuthStopKeepsParityFalse(t *testing.T) {
	server := newAuthServer(t)
	collector, _ := newTestCollector(t, server.URL)
	collector.phase = Refresh
	collector.parity.Store(true)

	// Simulate the reconciler stopping the collector mid-refresh: parity is
	// already published from a previous cycle and the context is cancelled.
	collector.StopForAuthFailure(errors.New("HTTP status 401: unauthorized"))
	_ = collector.run()

	if collector.HasParity() {
		t.Fatal("expected HasParity() to be false after an external auth stop")
	}
	if collector.parity.Load() {
		t.Fatal("expected parity to stay cleared after an external auth stop")
	}
}
