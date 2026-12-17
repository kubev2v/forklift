package copyappliancetemplate

import (
	"context"
	"errors"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	"github.com/kubev2v/forklift/pkg/controller/base"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	secretGuardProviderNS = "provider-ns"
	secretGuardOtherNS    = "other-ns"
	secretGuardSecretName = "provider-secret"
)

func secretGuardScheme(t *testing.T) *runtime.Scheme {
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

func secretGuardProvider(secretNamespace string) *api.Provider {
	pt := api.VSphere
	return &api.Provider{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "provider",
			Namespace: secretGuardProviderNS,
		},
		Spec: api.ProviderSpec{
			Type: &pt,
			URL:  "https://vcenter.example.com",
			Secret: core.ObjectReference{
				Name:      secretGuardSecretName,
				Namespace: secretNamespace,
			},
		},
	}
}

func secretGuardSecret(namespace string) *core.Secret {
	return &core.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretGuardSecretName,
			Namespace: namespace,
		},
		Data: map[string][]byte{
			"user":               []byte("admin"),
			"password":           []byte("pass"),
			"insecureSkipVerify": []byte("true"),
		},
	}
}

func secretGuardTemplate() *api.CopyApplianceTemplate {
	return &api.CopyApplianceTemplate{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "template",
			Namespace: "target-ns",
		},
		Spec: api.CopyApplianceTemplateSpec{
			Provider: core.ObjectReference{
				Name:      "provider",
				Namespace: secretGuardProviderNS,
			},
			BaseDisk: api.CopyApplianceTemplateBaseDisk{
				ContainerImage: "quay.io/example/base:latest",
			},
			TemplateName: "template-name",
			Datastore:    ref.Ref{ID: "datastore-1"},
			Folder:       ref.Ref{ID: "folder-1"},
			Network:      ref.Ref{ID: "network-1"},
		},
	}
}

func secretGuardClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	return fake.NewClientBuilder().
		WithScheme(secretGuardScheme(t)).
		WithObjects(objs...).
		Build()
}

func secretGuardReconciler(t *testing.T, objs ...client.Object) Reconciler {
	t.Helper()
	return Reconciler{
		Reconciler: base.Reconciler{
			Client: secretGuardClient(t, objs...),
			Log:    logging.WithName("secret-namespace-test"),
		},
		Scheme: secretGuardScheme(t),
	}
}

// A cross-namespace secret reference must be rejected before the Secret is
// read; the referenced Secret is created in the other namespace so that a
// regression to a direct spec.secret lookup would succeed instead of erroring.
func TestValidateRejectsCrossNamespaceSecret(t *testing.T) {
	r := secretGuardReconciler(t,
		secretGuardProvider(secretGuardOtherNS),
		secretGuardSecret(secretGuardOtherNS),
	)
	err := r.validate(context.TODO(), secretGuardTemplate())
	if err == nil {
		t.Fatal("expected an error for a cross-namespace secret reference")
	}
	var nsErr *api.SecretNamespaceError
	if !errors.As(err, &nsErr) {
		t.Fatalf("expected a SecretNamespaceError, got: %v", err)
	}
}

func TestValidateAcceptsSameNamespaceSecret(t *testing.T) {
	r := secretGuardReconciler(t,
		secretGuardProvider(secretGuardProviderNS),
		secretGuardSecret(secretGuardProviderNS),
	)
	if err := r.validate(context.TODO(), secretGuardTemplate()); err != nil {
		t.Fatalf("expected the same-namespace secret reference to validate, got: %v", err)
	}
}

// The runner's providerContext resolves credentials the same way; a
// cross-namespace reference must error before the Secret is read and before
// any connection to vSphere is attempted.
func TestProviderContextRejectsCrossNamespaceSecret(t *testing.T) {
	tmpl := secretGuardTemplate()
	c := &CopyApplianceTemplateContext{
		Client:                secretGuardClient(t, secretGuardProvider(secretGuardOtherNS), secretGuardSecret(secretGuardOtherNS)),
		Scheme:                secretGuardScheme(t),
		CopyApplianceTemplate: tmpl,
	}
	pctx, err := c.providerContext(context.TODO())
	if err == nil {
		if pctx != nil && pctx.Client != nil {
			_ = pctx.Client.Close(context.TODO())
		}
		t.Fatal("expected an error for a cross-namespace secret reference")
	}
	var nsErr *api.SecretNamespaceError
	if !errors.As(err, &nsErr) {
		t.Fatalf("expected a SecretNamespaceError, got: %v", err)
	}
}
