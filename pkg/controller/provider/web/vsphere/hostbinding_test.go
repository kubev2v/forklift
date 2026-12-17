package vsphere

import (
	"strings"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"

	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func testHost() *api.Host {
	return &api.Host{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "host-1",
			Namespace:  "test-namespace",
			Generation: 3,
		},
		Spec: api.HostSpec{
			Provider:  core.ObjectReference{Name: "test-provider", Namespace: "test-namespace"},
			Secret:    core.ObjectReference{Name: "host-secret", Namespace: "test-namespace"},
			IpAddress: "192.168.100.10",
		},
		Status: api.HostStatus{
			ObservedGeneration: 3,
			Conditions: libcnd.Conditions{
				List: []libcnd.Condition{{Type: libcnd.Ready, Status: libcnd.True, Category: libcnd.Required}},
			},
		},
	}
}

func testProvider() *api.Provider {
	settings := map[string]string{api.SDK: api.ESXI}
	return &api.Provider{
		ObjectMeta: metav1.ObjectMeta{Name: "test-provider", Namespace: "test-namespace"},
		Spec: api.ProviderSpec{
			Settings: settings,
		},
	}
}

func testSecret() *core.Secret {
	return &core.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "host-secret", Namespace: "test-namespace"},
		Data:       map[string][]byte{"user": []byte("u"), "password": []byte("p")},
	}
}

func testInventoryHost() *Host {
	return &Host{
		ManagementServerIp: "192.168.100.10",
		NetworkAdapters:    []NetworkAdapter{{IpAddress: "192.168.100.11"}},
	}
}

func TestCheckHostBindingValid(t *testing.T) {
	if err := CheckHostBinding(testHost(), testProvider(), testSecret(), testInventoryHost()); err != nil {
		t.Fatalf("expected a valid binding, got: %v", err)
	}
}

func TestCheckHostBindingStaleGeneration(t *testing.T) {
	host := testHost()
	host.Status.ObservedGeneration = 2
	err := CheckHostBinding(host, testProvider(), testSecret(), testInventoryHost())
	if err == nil || !strings.Contains(err.Error(), "generation") {
		t.Fatalf("expected a generation error, got: %v", err)
	}
}

func TestCheckHostBindingSecretNamespace(t *testing.T) {
	host := testHost()
	host.Spec.Secret.Namespace = "other-namespace"
	err := CheckHostBinding(host, testProvider(), testSecret(), testInventoryHost())
	if err == nil || !strings.Contains(err.Error(), "namespace") {
		t.Fatalf("expected a namespace error, got: %v", err)
	}
}

func TestCheckHostBindingSecretProviderKeyMismatch(t *testing.T) {
	secret := testSecret()
	secret.Data["provider"] = []byte("other-provider")
	err := CheckHostBinding(testHost(), testProvider(), secret, testInventoryHost())
	if err == nil || !strings.Contains(err.Error(), "other-provider") {
		t.Fatalf("expected a provider key error, got: %v", err)
	}
}

func TestCheckHostBindingSecretProviderKeyMatches(t *testing.T) {
	secret := testSecret()
	secret.Data["provider"] = []byte("test-provider")
	if err := CheckHostBinding(testHost(), testProvider(), secret, testInventoryHost()); err != nil {
		t.Fatalf("expected a valid binding, got: %v", err)
	}
}

func TestCheckHostBindingAddressNotReported(t *testing.T) {
	host := testHost()
	host.Spec.IpAddress = "10.0.0.5"
	err := CheckHostBinding(host, testProvider(), testSecret(), testInventoryHost())
	if err == nil || !strings.Contains(err.Error(), "10.0.0.5") {
		t.Fatalf("expected an address error, got: %v", err)
	}
}

func TestCheckHostBindingAddressMatchesAdapter(t *testing.T) {
	host := testHost()
	host.Spec.IpAddress = "192.168.100.11"
	if err := CheckHostBinding(host, testProvider(), testSecret(), testInventoryHost()); err != nil {
		t.Fatalf("expected a valid binding, got: %v", err)
	}
}

func TestCheckHostBindingNotReady(t *testing.T) {
	host := testHost()
	host.Status.Conditions = libcnd.Conditions{}
	err := CheckHostBinding(host, testProvider(), testSecret(), testInventoryHost())
	if err == nil || !strings.Contains(err.Error(), "Ready") {
		t.Fatalf("expected a Ready error, got: %v", err)
	}
}
