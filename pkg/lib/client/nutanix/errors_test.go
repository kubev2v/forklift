package nutanix

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	liberr "github.com/kubev2v/forklift/pkg/lib/error"
)

// TestUnauthorizedReturnsStatusError verifies that a 401 surfaces as a typed
// error, even after wrapping, so callers can stop retrying rejected
// credentials.
func TestUnauthorizedReturnsStatusError(t *testing.T) {
	const body = `{"state": "ERROR", "code": 401, "details": "User locked out"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/nutanix/v3/clusters/list" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"entities":[]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	client := newTestClient(server.URL)
	status, err := client.Get(server.URL+"/thing", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("expected status %d, got %d", http.StatusUnauthorized, status)
	}
	if err == nil {
		t.Fatal("expected an error for HTTP 401")
	}

	wrapped := liberr.Wrap(err, "listing things")
	code, ok := StatusCode(wrapped)
	if !ok || code != http.StatusUnauthorized {
		t.Fatalf("expected StatusCode to find 401 through wrapping, got %d, %v", code, ok)
	}
	if !strings.Contains(err.Error(), "User locked out") {
		t.Fatalf("expected the response body in the error, got %q", err.Error())
	}
}

// TestUnauthorizedTruncatedBodyReturnsStatusError verifies that a 401 whose
// body cannot be read still surfaces the typed authentication error, instead
// of an ordinary read-body failure that callers would retry.
func TestUnauthorizedTruncatedBodyReturnsStatusError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Declare a large Content-Length but close with only a partial body,
		// so the client's read fails with an unexpected EOF.
		w.Header().Set("Content-Length", "4096")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"state": "ERROR"`))
	}))
	defer server.Close()

	client := newTestClient(server.URL)
	status, err := client.Connect()
	if status != http.StatusUnauthorized {
		t.Fatalf("expected status %d, got %d", http.StatusUnauthorized, status)
	}
	if code, ok := StatusCode(err); !ok || code != http.StatusUnauthorized {
		t.Fatalf("expected a typed 401 error for a truncated body, got %v", err)
	}
}

// TestUnauthorizedConnectReturnsStatusError verifies that a rejected
// connectivity probe also carries the typed error.
func TestUnauthorizedConnectReturnsStatusError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	client := newTestClient(server.URL)
	status, err := client.Connect()
	if status != http.StatusUnauthorized {
		t.Fatalf("expected status %d, got %d", http.StatusUnauthorized, status)
	}
	if code, ok := StatusCode(err); !ok || code != http.StatusUnauthorized {
		t.Fatalf("expected a typed 401 error, got %v", err)
	}
}

// TestOtherErrorStatusesUnchanged verifies that non-401 error responses keep
// returning the status without an error, as existing callers expect.
func TestOtherErrorStatusesUnchanged(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/nutanix/v3/clusters/list" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"entities":[]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := newTestClient(server.URL)
	status, err := client.Get(server.URL+"/missing", nil)
	if err != nil {
		t.Fatalf("expected no error for HTTP 404, got %v", err)
	}
	if status != http.StatusNotFound {
		t.Fatalf("expected status %d, got %d", http.StatusNotFound, status)
	}
}
