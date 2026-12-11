package provider

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	libcontainer "github.com/kubev2v/forklift/pkg/lib/inventory/container"
	libmodel "github.com/kubev2v/forklift/pkg/lib/inventory/model"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// stoppingCollector is a minimal collector that implements authFailureStopper.
type stoppingCollector struct {
	owner   *api.Provider
	authErr error
	stopped int
}

func (c *stoppingCollector) Name() string       { return "test" }
func (c *stoppingCollector) Owner() meta.Object { return c.owner }
func (c *stoppingCollector) Start() error       { return nil }
func (c *stoppingCollector) Shutdown()          {}
func (c *stoppingCollector) HasParity() bool    { return false }
func (c *stoppingCollector) DB() libmodel.DB    { return nil }
func (c *stoppingCollector) Test() (int, error) { return http.StatusOK, nil }
func (c *stoppingCollector) Reset()             {}
func (c *stoppingCollector) AuthFailure() error { return c.authErr }
func (c *stoppingCollector) StopForAuthFailure(err error) {
	c.stopped++
	if c.authErr == nil {
		c.authErr = err
	}
}
func (c *stoppingCollector) Follow(interface{}, []string, interface{}) error {
	return nil
}
func (c *stoppingCollector) Version() (string, string, string, string, error) {
	return "", "", "", "", nil
}

// newNutanixAuthTest returns a Nutanix provider pointed at a server that
// rejects every request, a reconciler whose container holds a
// stoppingCollector for it, and a counter of requests made to the server.
func newNutanixAuthTest(t *testing.T) (*api.Provider, *core.Secret, Reconciler, *stoppingCollector, *atomic.Int32) {
	t.Helper()
	requests := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	secret := &core.Secret{
		ObjectMeta: meta.ObjectMeta{
			Name:            "nutanix-secret",
			Namespace:       nutanixTestNamespace,
			ResourceVersion: "1",
		},
		Data: map[string][]byte{
			"user":               []byte("admin"),
			"password":           []byte("wrong"),
			"insecureSkipVerify": []byte("true"),
		},
	}
	provider := nutanixProviderWithSecret(secret.Name)
	provider.UID = types.UID("nutanix-provider")
	provider.Spec.URL = server.URL
	provider.Spec.Settings = map[string]string{api.NutanixPrismType: api.NutanixPrismCentral}
	provider.Status.SecretResourceVersion = secret.ResourceVersion

	r := newNutanixReconciler(t)
	r.container = libcontainer.New()
	collector := &stoppingCollector{owner: provider}
	if err := r.container.Add(collector); err != nil {
		t.Fatalf("add collector: %v", err)
	}

	return provider, secret, r, collector, requests
}

// TestTestConnection_CollectorAuthFailureSkipsLogin verifies that when the
// collector already stopped on rejected credentials, the reconciler reports it
// without trying the same credentials again.
func TestTestConnection_CollectorAuthFailureSkipsLogin(t *testing.T) {
	provider, secret, r, collector, requests := newNutanixAuthTest(t)
	collector.authErr = errors.New("HTTP status 401")

	if err := r.testConnection(provider, secret); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !provider.Status.HasCondition(ConnectionAuthFailed) {
		t.Fatal("expected ConnectionAuthFailed")
	}
	if provider.Status.HasCondition(ConnectionAuthRetry) {
		t.Fatal("did not expect ConnectionAuthRetry")
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("expected no login attempts, got %d", n)
	}
}

// TestTestConnection_ChangedSecretIsTested verifies that a Secret change
// triggers a fresh connection test even though the collector built from the
// previous Secret stopped on an auth failure.
func TestTestConnection_ChangedSecretIsTested(t *testing.T) {
	provider, secret, r, collector, requests := newNutanixAuthTest(t)
	collector.authErr = errors.New("HTTP status 401")
	secret.ResourceVersion = "2"

	if err := r.testConnection(provider, secret); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n := requests.Load(); n != 1 {
		t.Fatalf("expected one login attempt with the changed Secret, got %d", n)
	}
	if !provider.Status.HasCondition(ConnectionAuthFailed) {
		t.Fatal("expected ConnectionAuthFailed for the rejected new credentials")
	}
	if collector.stopped != 0 {
		t.Fatal("did not expect the collector built from the previous Secret to be stopped")
	}
}

// TestTestConnection_AuthFailureStopsCollector verifies that a 401 from the
// reconciler's own test stops the collector that uses the same Secret, so it
// does not keep polling with the rejected credentials.
func TestTestConnection_AuthFailureStopsCollector(t *testing.T) {
	provider, secret, r, collector, requests := newNutanixAuthTest(t)

	if err := r.testConnection(provider, secret); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n := requests.Load(); n != 1 {
		t.Fatalf("expected one login attempt, got %d", n)
	}
	if !provider.Status.HasCondition(ConnectionAuthFailed) {
		t.Fatal("expected ConnectionAuthFailed")
	}
	if collector.stopped != 1 {
		t.Fatalf("expected the collector to be stopped once, got %d", collector.stopped)
	}
}
