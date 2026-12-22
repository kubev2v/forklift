package mutators

import (
	"encoding/json"
	"errors"
	"testing"

	k8snet "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/provider"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	admissionv1 "k8s.io/api/admission/v1beta1"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	transferNetworkProviderNS = "provider-ns"
	transferNetworkOtherNS    = "other-ns"
	transferNetworkSecretName = "provider-secret"
	transferNetworkTargetNS   = "target-ns"
)

func transferNetworkScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := core.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.SchemeBuilder.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := k8snet.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func transferNetworkClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	return fake.NewClientBuilder().
		WithScheme(transferNetworkScheme(t)).
		WithObjects(objs...).
		Build()
}

func transferNetworkPlan() api.Plan {
	return api.Plan{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "plan",
			Namespace: "plan-ns",
		},
		Spec: api.PlanSpec{
			TargetNamespace: transferNetworkTargetNS,
			Provider: provider.Pair{
				Destination: core.ObjectReference{
					Name:      "destination",
					Namespace: transferNetworkProviderNS,
				},
			},
		},
	}
}

func transferNetworkProvider(secretNamespace string, host bool) *api.Provider {
	vsphere := api.VSphere
	openshift := api.OpenShift
	providerType := &vsphere
	spec := api.ProviderSpec{
		Type: providerType,
		URL:  "https://destination.example.com",
		Secret: core.ObjectReference{
			Name:      transferNetworkSecretName,
			Namespace: secretNamespace,
		},
	}
	if host {
		// A host provider has no URL and needs no secret.
		spec.Type = &openshift
		spec.URL = ""
	}
	return &api.Provider{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "destination",
			Namespace:   transferNetworkProviderNS,
			Annotations: map[string]string{"forklift.konveyor.io/defaultTransferNetwork": "nad"},
		},
		Spec: spec,
	}
}

func transferNetworkSecret(namespace string) *core.Secret {
	return &core.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      transferNetworkSecretName,
			Namespace: namespace,
		},
		Data: map[string][]byte{
			"token":    []byte("token"),
			"url":      []byte("https://destination.example.com"),
			"insecure": []byte("true"),
		},
	}
}

func transferNetworkNAD() *k8snet.NetworkAttachmentDefinition {
	return &k8snet.NetworkAttachmentDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nad",
			Namespace: transferNetworkTargetNS,
		},
	}
}

func newTransferNetworkMutator(plan api.Plan, cl client.Client) *PlanMutator {
	return &PlanMutator{plan: plan, Client: cl}
}

// A plan that already carries a transfer network must pass through untouched,
// without any API access.
func TestSetTransferNetworkExplicitTransferNetwork(t *testing.T) {
	plan := transferNetworkPlan()
	explicit := &core.ObjectReference{Namespace: "explicit-ns", Name: "explicit-nad"}
	plan.Spec.TransferNetwork = explicit

	// The fake client holds no objects; any Get would fail and surface as an error.
	mutator := newTransferNetworkMutator(plan, transferNetworkClient(t))
	changed, err := mutator.setTransferNetworkIfNotSet()
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if changed {
		t.Fatal("expected the plan to be left unchanged")
	}
	if plan.Spec.TransferNetwork != explicit {
		t.Fatal("expected the explicit transfer network to be preserved")
	}
}

// A cross-namespace provider secret reference must fail before the Secret is
// read; the referenced Secret is created in the other namespace so that a
// regression to a direct spec.secret lookup would not error here.
func TestSetTransferNetworkCrossNamespaceSecret(t *testing.T) {
	plan := transferNetworkPlan()
	cl := transferNetworkClient(t,
		transferNetworkProvider(transferNetworkOtherNS, false),
		transferNetworkSecret(transferNetworkOtherNS),
		transferNetworkNAD(),
	)
	mutator := newTransferNetworkMutator(plan, cl)
	changed, err := mutator.setTransferNetworkIfNotSet()
	if err == nil {
		t.Fatal("expected an error for a cross-namespace secret reference")
	}
	var nsErr *api.SecretNamespaceError
	if !errors.As(err, &nsErr) {
		t.Fatalf("expected a SecretNamespaceError, got: %v", err)
	}
	if changed {
		t.Fatal("expected the plan to be left unchanged")
	}
	if mutator.plan.Spec.TransferNetwork != nil {
		t.Fatal("expected no transfer network to be set")
	}
}

// A host provider is addressed with the plan's client; no provider secret is
// read, even when the provider references one in another namespace.
func TestSetTransferNetworkHostProviderBypassesSecret(t *testing.T) {
	plan := transferNetworkPlan()
	provider := transferNetworkProvider(transferNetworkOtherNS, true)
	provider.Spec.Secret = core.ObjectReference{
		Name:      transferNetworkSecretName,
		Namespace: transferNetworkOtherNS,
	}
	// No secret exists anywhere; a host provider must not read one.
	cl := transferNetworkClient(t, provider, transferNetworkNAD())
	mutator := newTransferNetworkMutator(plan, cl)
	changed, err := mutator.setTransferNetworkIfNotSet()
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if !changed {
		t.Fatal("expected the plan's transfer network to be set from the annotated default")
	}
	if mutator.plan.Spec.TransferNetwork == nil {
		t.Fatal("expected a transfer network to be set")
	}
	if mutator.plan.Spec.TransferNetwork.Namespace != transferNetworkTargetNS || mutator.plan.Spec.TransferNetwork.Name != "nad" {
		t.Fatalf("unexpected transfer network: %+v", mutator.plan.Spec.TransferNetwork)
	}
}

// A host provider whose default transfer network does not exist passes
// without an error and without setting a transfer network.
func TestSetTransferNetworkHostProviderMissingNAD(t *testing.T) {
	plan := transferNetworkPlan()
	provider := transferNetworkProvider("", true)
	cl := transferNetworkClient(t, provider)
	mutator := newTransferNetworkMutator(plan, cl)
	changed, err := mutator.setTransferNetworkIfNotSet()
	if err != nil {
		t.Fatalf("expected no error for a missing network-attachment-definition, got: %v", err)
	}
	if changed {
		t.Fatal("expected the plan to be left unchanged")
	}
	if mutator.plan.Spec.TransferNetwork != nil {
		t.Fatal("expected no transfer network to be set")
	}
}

// Via the admission path, a cross-namespace reference is rejected without
// patching the plan.
func TestMutateCrossNamespaceSecretRejected(t *testing.T) {
	plan := transferNetworkPlan()
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	cl := transferNetworkClient(t,
		transferNetworkProvider(transferNetworkOtherNS, false),
		transferNetworkSecret(transferNetworkOtherNS),
		transferNetworkNAD(),
	)
	mutator := &PlanMutator{Client: cl}
	review := &admissionv1.AdmissionReview{
		Request: &admissionv1.AdmissionRequest{
			Operation: admissionv1.Create,
			Object:    runtime.RawExtension{Raw: raw},
		},
	}
	resp := mutator.Mutate(review)
	if resp.Allowed {
		t.Fatal("expected the plan to be rejected")
	}
	if len(resp.Patch) != 0 {
		t.Fatal("expected no patch to be produced")
	}
}
