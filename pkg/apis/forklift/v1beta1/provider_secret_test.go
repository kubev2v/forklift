package v1beta1

import (
	"errors"
	"testing"

	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestSecretKeyEmptyNamespaceMeansProviderNamespace(t *testing.T) {
	p := &Provider{
		ObjectMeta: metav1.ObjectMeta{Name: "vsphere", Namespace: "openshift-mtv"},
		Spec: ProviderSpec{
			Secret: core.ObjectReference{Name: "vsphere-creds"},
		},
	}
	key, err := p.SecretKey()
	if err != nil {
		t.Fatalf("empty secret namespace should be accepted: %v", err)
	}
	if key.Namespace != "openshift-mtv" || key.Name != "vsphere-creds" {
		t.Fatalf("got %v, want openshift-mtv/vsphere-creds", key)
	}
}

func TestSecretKeyRejectsCrossNamespace(t *testing.T) {
	p := &Provider{
		ObjectMeta: metav1.ObjectMeta{Name: "vsphere", Namespace: "openshift-mtv"},
		Spec: ProviderSpec{
			Secret: core.ObjectReference{Name: "vsphere-creds", Namespace: "other"},
		},
	}
	_, err := p.SecretKey()
	var nsErr *SecretNamespaceError
	if !errors.As(err, &nsErr) {
		t.Fatalf("expected SecretNamespaceError, got: %v", err)
	}
}

func TestSecretKeyAcceptsMatchingNamespace(t *testing.T) {
	p := &Provider{
		ObjectMeta: metav1.ObjectMeta{Name: "vsphere", Namespace: "openshift-mtv"},
		Spec: ProviderSpec{
			Secret: core.ObjectReference{Name: "vsphere-creds", Namespace: "openshift-mtv"},
		},
	}
	key, err := p.SecretKey()
	if err != nil {
		t.Fatalf("matching secret namespace should be accepted: %v", err)
	}
	if key.Namespace != "openshift-mtv" || key.Name != "vsphere-creds" {
		t.Fatalf("got %v, want openshift-mtv/vsphere-creds", key)
	}
}
