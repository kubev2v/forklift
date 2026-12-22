package client

import (
	"errors"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	azureSecretProviderNS = "provider-ns"
	azureSecretOtherNS    = "other-ns"
	azureSecretName       = "provider-secret"
)

func azureSecretScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := api.SchemeBuilder.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := core.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func azureSecretProvider(secretNamespace string) *api.Provider {
	pt := api.Azure
	return &api.Provider{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "provider",
			Namespace: azureSecretProviderNS,
		},
		Spec: api.ProviderSpec{
			Type: &pt,
			Secret: core.ObjectReference{
				Name:      azureSecretName,
				Namespace: secretNamespace,
			},
		},
	}
}

func azureSecret(namespace string) *core.Secret {
	return &core.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      azureSecretName,
			Namespace: namespace,
		},
		Data: map[string][]byte{
			"subscriptionID": []byte("subscription"),
			"resourceGroup":  []byte("resource-group"),
			"clientID":       []byte("client-id"),
		},
	}
}

func azureSecretClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	return fake.NewClientBuilder().
		WithScheme(azureSecretScheme(t)).
		WithObjects(objs...).
		Build()
}

// A cross-namespace secret reference must be rejected before the Secret is
// read; the referenced Secret is created in the other namespace so that a
// regression to a direct spec.secret lookup would succeed instead of erroring.
func TestGetProviderSecretRejectsCrossNamespace(t *testing.T) {
	c := &Client{Context: &plancontext.Context{
		Client: azureSecretClient(t, azureSecretProvider(azureSecretOtherNS), azureSecret(azureSecretOtherNS)),
	}}
	secret, err := c.getProviderSecret(azureSecretProvider(azureSecretOtherNS))
	if err == nil {
		t.Fatal("expected an error for a cross-namespace secret reference")
	}
	if secret != nil {
		t.Fatal("expected no secret to be returned")
	}
	var nsErr *api.SecretNamespaceError
	if !errors.As(err, &nsErr) {
		t.Fatalf("expected a SecretNamespaceError, got: %v", err)
	}
}

// A secret reference in the provider namespace is resolved to the provider
// namespace's secret, regardless of the namespace recorded in spec.secret.
func TestGetProviderSecretReadsProviderNamespace(t *testing.T) {
	c := &Client{Context: &plancontext.Context{
		Client: azureSecretClient(t, azureSecretProvider(azureSecretProviderNS), azureSecret(azureSecretProviderNS)),
	}}
	secret, err := c.getProviderSecret(azureSecretProvider(azureSecretProviderNS))
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if secret == nil {
		t.Fatal("expected a secret to be returned")
	}
	if secret.Namespace != azureSecretProviderNS {
		t.Fatalf("expected the secret from namespace %q, got %q", azureSecretProviderNS, secret.Namespace)
	}
	if string(secret.Data["subscriptionID"]) != "subscription" {
		t.Fatalf("unexpected secret data: %v", secret.Data)
	}
}
