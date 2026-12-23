package web

import (
	"errors"
	"net/http"
	"testing"

	liberr "github.com/kubev2v/forklift/pkg/lib/error"
)

func TestAsErrorInventoryHTTPAuth(t *testing.T) {
	client := &ProviderClient{}

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		err := client.asError(status, "")
		if err == nil {
			t.Fatalf("status %d: expected error", status)
		}
		if err.Error() != http.StatusText(status) {
			t.Fatalf("status %d: got %q, want %q", status, err.Error(), http.StatusText(status))
		}
		var httpErr InventoryHTTPError
		if !errors.As(err, &httpErr) {
			t.Fatalf("status %d: expected InventoryHTTPError, got %T", status, liberr.Unwrap(err))
		}
		if httpErr.StatusCode != status {
			t.Fatalf("status %d: StatusCode=%d", status, httpErr.StatusCode)
		}
	}
}

func TestAsErrorServiceUnavailableRemainsUntyped(t *testing.T) {
	client := &ProviderClient{}
	err := client.asError(http.StatusServiceUnavailable, "")
	if err == nil {
		t.Fatal("expected error")
	}
	if err.Error() != http.StatusText(http.StatusServiceUnavailable) {
		t.Fatalf("got %q, want %q", err.Error(), http.StatusText(http.StatusServiceUnavailable))
	}
	var httpErr InventoryHTTPError
	if errors.As(err, &httpErr) {
		t.Fatalf("HTTP 503 must not be InventoryHTTPError, got %#v", httpErr)
	}
}
