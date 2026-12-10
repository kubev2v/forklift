package provider

import (
	"context"
	"strings"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/controller/base"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	secretNamespaceTestProviderNS = "provider-ns"
	secretNamespaceTestOtherNS    = "other-ns"
	secretNamespaceTestSecretName = "provider-secret"
)

func secretNamespaceTestScheme(t *testing.T) *runtime.Scheme {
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

func secretNamespaceTestProvider() *api.Provider {
	pt := api.Nutanix
	return &api.Provider{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "provider",
			Namespace: secretNamespaceTestProviderNS,
		},
		Spec: api.ProviderSpec{
			Type: &pt,
			URL:  "https://prism.example.com:9440",
			Secret: core.ObjectReference{
				Name:      secretNamespaceTestSecretName,
				Namespace: secretNamespaceTestOtherNS,
			},
		},
	}
}

func secretNamespaceTestSecret(namespace string) *core.Secret {
	return &core.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretNamespaceTestSecretName,
			Namespace: namespace,
		},
		Data: map[string][]byte{
			"user":               []byte("admin"),
			"password":           []byte("pass"),
			"insecureSkipVerify": []byte("true"),
		},
	}
}

func newSecretNamespaceTestReconciler(t *testing.T, objs ...client.Object) Reconciler {
	t.Helper()
	cl := fake.NewClientBuilder().
		WithScheme(secretNamespaceTestScheme(t)).
		WithObjects(objs...).
		Build()
	return Reconciler{Reconciler: base.Reconciler{
		Client: cl,
		Log:    logging.WithName("secret-namespace-test"),
	}}
}

func TestValidateSecretCrossNamespace(t *testing.T) {
	host := api.OpenShift
	hostProvider := &api.Provider{
		ObjectMeta: metav1.ObjectMeta{Name: "host", Namespace: secretNamespaceTestProviderNS},
		Spec: api.ProviderSpec{
			Type: &host,
			Secret: core.ObjectReference{
				Name:      secretNamespaceTestSecretName,
				Namespace: secretNamespaceTestOtherNS,
			},
		},
	}
	unsetRefProvider := secretNamespaceTestProvider()
	unsetRefProvider.Spec.Secret = core.ObjectReference{}
	sameNamespaceProvider := secretNamespaceTestProvider()
	sameNamespaceProvider.Spec.Secret.Namespace = sameNamespaceProvider.Namespace

	cases := []struct {
		name       string
		provider   *api.Provider
		wantReason string
	}{
		{
			name:       "rejects secret in another namespace",
			provider:   secretNamespaceTestProvider(),
			wantReason: NotInNamespace,
		},
		{
			name:     "accepts secret in the provider namespace",
			provider: sameNamespaceProvider,
		},
		{
			name:       "rejects an unset reference",
			provider:   unsetRefProvider,
			wantReason: NotSet,
		},
		{
			name:     "ignores host providers",
			provider: hostProvider,
		},
	}

	other := secretNamespaceTestSecret(secretNamespaceTestOtherNS)
	own := secretNamespaceTestSecret(secretNamespaceTestProviderNS)
	r := newSecretNamespaceTestReconciler(t, other, own)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := r.validateSecret(tc.provider); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			condition := tc.provider.Status.FindCondition(SecretNotValid)
			if tc.wantReason != "" {
				if condition == nil {
					t.Fatal("expected SecretNotValid condition")
				}
				if condition.Reason != tc.wantReason {
					t.Errorf("expected reason %q, got %q", tc.wantReason, condition.Reason)
				}
				if condition.Category != Critical {
					t.Errorf("expected category %q, got %q", Critical, condition.Category)
				}
				if tc.wantReason == NotInNamespace {
					if !strings.Contains(condition.Message, secretNamespaceTestProviderNS) ||
						!strings.Contains(condition.Message, secretNamespaceTestOtherNS) {
						t.Errorf("expected both namespaces in message, got %q", condition.Message)
					}
					if tc.provider.Status.Phase != ValidationFailed {
						t.Errorf("expected phase %q, got %q", ValidationFailed, tc.provider.Status.Phase)
					}
				}
			} else if condition != nil {
				t.Fatalf("did not expect SecretNotValid condition, got %#v", condition)
			}
		})
	}
}

// TestValidateSecretNamespaceRecovery simulates a blocked provider whose
// reference is corrected: the condition is re-staged by the next reconcile and
// dropped once validation passes, so the controller can retry the connection.
func TestValidateSecretNamespaceRecovery(t *testing.T) {
	own := secretNamespaceTestSecret(secretNamespaceTestProviderNS)
	r := newSecretNamespaceTestReconciler(t, own)
	provider := secretNamespaceTestProvider()

	if _, err := r.validateSecret(provider); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !provider.Status.HasCondition(SecretNotValid) {
		t.Fatal("precondition: expected SecretNotValid condition")
	}

	provider.Status.BeginStagingConditions()
	provider.Spec.Secret.Namespace = provider.Namespace
	if _, err := r.validateSecret(provider); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	provider.Status.EndStagingConditions()

	if provider.Status.HasCondition(SecretNotValid) {
		t.Fatal("expected the condition to be cleared after the namespace is fixed")
	}
}

func TestGetSecretRejectsCrossNamespaceReference(t *testing.T) {
	other := secretNamespaceTestSecret(secretNamespaceTestOtherNS)
	own := secretNamespaceTestSecret(secretNamespaceTestProviderNS)
	r := newSecretNamespaceTestReconciler(t, other, own)
	provider := secretNamespaceTestProvider()

	secret, err := r.getSecret(provider)
	if err == nil {
		t.Fatalf("expected an error for a cross-namespace reference, got secret %v", secret)
	}
	if !strings.Contains(err.Error(), provider.Namespace) || !strings.Contains(err.Error(), other.Namespace) {
		t.Fatalf("expected both namespaces in the error, got %q", err.Error())
	}
}

func TestGetSecretReadsProviderNamespace(t *testing.T) {
	own := secretNamespaceTestSecret(secretNamespaceTestProviderNS)
	own.Data["owner"] = []byte("provider-namespace")
	r := newSecretNamespaceTestReconciler(t, own)
	provider := secretNamespaceTestProvider()
	provider.Spec.Secret.Namespace = provider.Namespace

	secret, err := r.getSecret(provider)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if secret.Namespace != secretNamespaceTestProviderNS {
		t.Errorf("expected secret from %q, got %q", secretNamespaceTestProviderNS, secret.Namespace)
	}
	if string(secret.Data["owner"]) != "provider-namespace" {
		t.Errorf("expected the provider-namespace secret, got data %v", secret.Data)
	}
}

func TestValidateSecretUsesProviderNamespace(t *testing.T) {
	other := secretNamespaceTestSecret(secretNamespaceTestOtherNS)
	r := newSecretNamespaceTestReconciler(t, other)
	provider := secretNamespaceTestProvider()

	secret, err := r.validateSecret(provider)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if secret != nil {
		t.Fatalf("validateSecret returned a secret for a mismatched reference: %v", secret)
	}
	condition := provider.Status.FindCondition(SecretNotValid)
	if condition == nil || condition.Reason != NotInNamespace {
		t.Fatalf("expected the NotInNamespace condition to be preserved, got %#v", condition)
	}

	own := secretNamespaceTestSecret(secretNamespaceTestProviderNS)
	own.Data["owner"] = []byte("provider-namespace")
	r = newSecretNamespaceTestReconciler(t, other, own)
	provider = secretNamespaceTestProvider()
	provider.Spec.Secret.Namespace = provider.Namespace

	secret, err = r.validateSecret(provider)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if secret == nil || string(secret.Data["owner"]) != "provider-namespace" {
		t.Fatalf("expected the provider-namespace secret, got %v", secret)
	}
	if provider.Status.HasCondition(SecretNotValid) {
		t.Fatal("did not expect SecretNotValid for a valid provider-namespace secret")
	}
}

type recordingSecretClient struct {
	client.Client
	secretGets []types.NamespacedName
}

func (c *recordingSecretClient) Get(
	ctx context.Context,
	key client.ObjectKey,
	obj client.Object,
	opts ...client.GetOption,
) error {
	if _, ok := obj.(*core.Secret); ok {
		c.secretGets = append(c.secretGets, key)
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func TestValidateSecretMissingSecretInProviderNamespace(t *testing.T) {
	r := newSecretNamespaceTestReconciler(t)
	provider := secretNamespaceTestProvider()
	provider.Spec.Secret.Namespace = provider.Namespace

	secret, err := r.validateSecret(provider)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if secret != nil {
		t.Fatalf("expected no secret, got %v", secret)
	}
	condition := provider.Status.FindCondition(SecretNotValid)
	if condition == nil || condition.Reason != NotFound {
		t.Fatalf("expected the NotFound condition, got %#v", condition)
	}
}

func TestUpdateContainerSkipsSecretReadWhenBlocked(t *testing.T) {
	cl := &recordingSecretClient{
		Client: fake.NewClientBuilder().
			WithScheme(secretNamespaceTestScheme(t)).
			WithObjects(secretNamespaceTestSecret(secretNamespaceTestOtherNS)).
			Build(),
	}
	r := Reconciler{Reconciler: base.Reconciler{
		Client: cl,
		Log:    logging.WithName("secret-namespace-test"),
	}}
	provider := secretNamespaceTestProvider()
	provider.Status.SetCondition(libcnd.Condition{
		Type:     SecretNotValid,
		Status:   True,
		Category: Critical,
		Reason:   NotInNamespace,
		Message:  "blocked",
	})

	if err := r.updateContainer(provider); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cl.secretGets) != 0 {
		t.Fatalf("expected no secret reads for a blocked provider, got %v", cl.secretGets)
	}
}
