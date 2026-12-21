package admitters

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	apisplan "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/provider"
	libref "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	admissionv1 "k8s.io/api/admission/v1beta1"
	authenticationv1 "k8s.io/api/authentication/v1"
	authz "k8s.io/api/authorization/v1"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func namedProvider(name, namespace string, providerType api.ProviderType) *api.Provider {
	return &api.Provider{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec:       api.ProviderSpec{Type: &providerType},
	}
}

// subjectAccessReviewClient builds a fake client that answers
// SubjectAccessReview creation with an allow decision derived from deny:
// every review whose resource attributes match is denied, all others are
// allowed. Every other client call is delegated to the fake client.
func subjectAccessReviewClient(t *testing.T, scheme *runtime.Scheme, objects []client.Object, deny func(*authz.ResourceAttributes) bool) client.Client {
	t.Helper()
	return fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objects...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				review, ok := obj.(*authz.SubjectAccessReview)
				if !ok {
					return c.Create(ctx, obj, opts...)
				}
				review.Status.Allowed = true
				review.Status.Reason = "allowed by test"
				if attrs := review.Spec.ResourceAttributes; attrs != nil && deny(attrs) {
					review.Status.Allowed = false
					review.Status.Reason = "denied by test"
				}
				return nil
			},
		}).
		Build()
}

func admissionReview(t *testing.T, object interface{}) *admissionv1.AdmissionReview {
	t.Helper()
	raw, err := json.Marshal(object)
	if err != nil {
		t.Fatalf("marshal object: %v", err)
	}
	return &admissionv1.AdmissionReview{
		Request: &admissionv1.AdmissionRequest{
			Operation: admissionv1.Create,
			UserInfo:  authenticationv1.UserInfo{Username: "alice"},
			Object:    runtime.RawExtension{Raw: raw},
		},
	}
}

func updateAdmissionReview(t *testing.T, oldObject, object interface{}) *admissionv1.AdmissionReview {
	t.Helper()
	raw, err := json.Marshal(object)
	if err != nil {
		t.Fatalf("marshal object: %v", err)
	}
	oldRaw, err := json.Marshal(oldObject)
	if err != nil {
		t.Fatalf("marshal old object: %v", err)
	}
	return &admissionv1.AdmissionReview{
		Request: &admissionv1.AdmissionRequest{
			Operation: admissionv1.Update,
			UserInfo:  authenticationv1.UserInfo{Username: "alice"},
			Object:    runtime.RawExtension{Raw: raw},
			OldObject: runtime.RawExtension{Raw: oldRaw},
		},
	}
}

// assertAdmission asserts the admission decision and the substrings
// expected in a rejection message.
func assertAdmission(t *testing.T, response *admissionv1.AdmissionResponse, allowed bool, wantMessage []string) {
	t.Helper()
	message := ""
	if response.Result != nil {
		message = response.Result.Message
	}
	if response.Allowed != allowed {
		t.Fatalf("admission allowed = %v, want %v (message: %s)", response.Allowed, allowed, message)
	}
	if len(wantMessage) > 0 && !allowed {
		if response.Result == nil {
			t.Fatal("rejected admission response has no result")
		}
		for _, want := range wantMessage {
			if !strings.Contains(response.Result.Message, want) {
				t.Errorf("rejection message %q does not contain %q", response.Result.Message, want)
			}
		}
	}
}

func luksVM(name, namespace string) apisplan.VM {
	return apisplan.VM{LUKS: core.ObjectReference{Name: name, Namespace: namespace}}
}

// warmHostPlan builds a warm-migration plan from a vSphere source to the
// host cluster; storage validation is skipped for warm plans so the test
// focuses on the secret authorization checks.
func warmHostPlan(vms ...apisplan.VM) api.Plan {
	return api.Plan{
		ObjectMeta: metav1.ObjectMeta{Name: "plan", Namespace: "ns1"},
		Spec: api.PlanSpec{
			TargetNamespace: "target-ns",
			Warm:            true,
			Provider: provider.Pair{
				Source:      core.ObjectReference{Kind: "Provider", Namespace: "ns1", Name: "source"},
				Destination: core.ObjectReference{Kind: "Provider", Namespace: "ns1", Name: "dest-host"},
			},
			VMs: vms,
		},
	}
}

func planClientObjects() []client.Object {
	return []client.Object{
		namedProvider("source", "ns1", api.VSphere),
		namedProvider("dest-host", "ns1", api.OpenShift), // no URL: host cluster
	}
}

// credentialedProvider builds a provider that references a secret in its
// own namespace, the way a user-provisioned source provider looks.
func credentialedProvider(name, namespace string, secretNamespace string) *api.Provider {
	provider := namedProvider(name, namespace, api.VSphere)
	provider.Spec.Secret = core.ObjectReference{Name: name + "-creds", Namespace: secretNamespace}
	return provider
}

// TestAdmitPlanSecretAccess asserts that a plan is only admitted when the
// requesting user is authorized to read the secrets the plan references
// across namespaces and the secrets of the target namespace the plan
// copies them to.
func TestAdmitPlanSecretAccess(t *testing.T) {
	cases := []struct {
		name        string
		plan        api.Plan
		objects     []client.Object
		deny        func(*authz.ResourceAttributes) bool
		allowed     bool
		wantMessage []string
	}{
		{
			name:    "rejects a LUKS secret from a namespace the user cannot read",
			plan:    warmHostPlan(luksVM("keys", "secret-ns")),
			objects: planClientObjects(),
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace == "secret-ns"
			},
			allowed:     false,
			wantMessage: []string{"secrets", "secret-ns"},
		},
		{
			name:    "accepts a LUKS secret the user can read",
			plan:    warmHostPlan(luksVM("keys", "secret-ns")),
			objects: planClientObjects(),
			deny: func(a *authz.ResourceAttributes) bool {
				return false
			},
			allowed: true,
		},
		{
			name:    "resolves a LUKS secret without a namespace to the plan namespace",
			plan:    warmHostPlan(luksVM("keys", "")),
			objects: planClientObjects(),
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace == "ns1" && a.Name == "keys"
			},
			allowed:     false,
			wantMessage: []string{"secrets", "ns1"},
		},
		{
			name:    "rejects a user who cannot read secrets in the target namespace",
			plan:    warmHostPlan(),
			objects: planClientObjects(),
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace == "target-ns"
			},
			allowed:     false,
			wantMessage: []string{"secrets", "target-ns"},
		},
		{
			name: "skips the target namespace check for a remote destination",
			plan: func() api.Plan {
				plan := warmHostPlan()
				plan.Spec.Provider.Destination.Name = "dest-remote"
				return plan
			}(),
			objects: append(planClientObjects(), namedProvider("dest-remote", "ns1", api.VSphere)),
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace == "target-ns"
			},
			allowed: true,
		},
		{
			name: "rejects a remote destination provider secret the user cannot read",
			plan: func() api.Plan {
				plan := warmHostPlan()
				plan.Spec.Provider.Destination.Name = "dest-remote"
				return plan
			}(),
			objects: []client.Object{
				namedProvider("source", "ns1", api.VSphere),
				credentialedProvider("dest-remote", "ns1", "ns1"),
			},
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace == "ns1" && a.Name == "dest-remote-creds"
			},
			allowed:     false,
			wantMessage: []string{"secrets", "dest-remote-creds", "ns1"},
		},
		{
			name: "accepts a remote destination provider secret the user can read",
			plan: func() api.Plan {
				plan := warmHostPlan()
				plan.Spec.Provider.Destination.Name = "dest-remote"
				return plan
			}(),
			objects: []client.Object{
				namedProvider("source", "ns1", api.VSphere),
				credentialedProvider("dest-remote", "ns1", "ns1"),
			},
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Name != "dest-remote-creds"
			},
			allowed: true,
		},
		{
			name: "rejects a source provider secret the user cannot read in the provider's namespace",
			plan: warmHostPlan(),
			objects: []client.Object{
				credentialedProvider("source", "ns1", "ns1"),
				namedProvider("dest-host", "ns1", api.OpenShift),
			},
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace == "ns1" && a.Name == "source-creds"
			},
			allowed:     false,
			wantMessage: []string{"secrets", "source-creds", "ns1"},
		},
		{
			name:    "rejects a source provider secret referenced across namespaces",
			plan:    warmHostPlan(),
			objects: []client.Object{credentialedProvider("source", "ns1", "other-ns"), namedProvider("dest-host", "ns1", api.OpenShift)},
			deny:    allowAll,
			allowed: false,
			wantMessage: []string{
				"must be in the provider namespace",
			},
		},
		{
			name: "accepts a source provider secret the user can read",
			plan: warmHostPlan(),
			objects: []client.Object{
				credentialedProvider("source", "ns1", "ns1"),
				namedProvider("dest-host", "ns1", api.OpenShift),
			},
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace == "ns1" && a.Name != "source-creds"
			},
			allowed: true,
		},
		{
			name: "accepts a host source provider that references no secret",
			plan: func() api.Plan {
				plan := warmHostPlan()
				plan.Spec.Provider.Source.Name = "source-host"
				plan.Spec.VMs = []apisplan.VM{{Ref: libref.Ref{ID: "vm-1", Name: "vm-1"}}}
				return plan
			}(),
			objects: append(planClientObjects(), namedProvider("source-host", "ns1", api.OpenShift)),
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace != "target-ns"
			},
			allowed: true,
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			cl := subjectAccessReviewClient(t, testScheme(t), tt.objects, tt.deny)
			response := (&PlanAdmitter{Client: cl}).Admit(admissionReview(t, tt.plan))
			assertAdmission(t, response, tt.allowed, tt.wantMessage)
		})
	}
}

// TestAdmitPlanPodOverrides asserts that the plan-level pod overrides
// are gated at admission: spec.virtV2vImage is rejected outright (the
// conversion image is cluster-configured), while spec.serviceAccount is
// only admitted when the requesting user could create pods in the
// namespaces where the plan's controller runs them, and that updates
// which leave the overrides untouched are not re-validated.
func TestAdmitPlanPodOverrides(t *testing.T) {
	withImage := func(plan api.Plan) api.Plan {
		plan.Spec.VirtV2vImage = "quay.io/example/virt-v2v:latest"
		return plan
	}
	withServiceAccount := func(plan api.Plan) api.Plan {
		plan.Spec.ServiceAccount = "custom-sa"
		return plan
	}
	denyPodCreate := func(namespaces ...string) func(*authz.ResourceAttributes) bool {
		return func(a *authz.ResourceAttributes) bool {
			if a.Resource != "pods" || a.Verb != "create" {
				return false
			}
			for _, ns := range namespaces {
				if a.Namespace == ns {
					return true
				}
			}
			return false
		}
	}
	denyNothing := func(a *authz.ResourceAttributes) bool { return false }

	cases := []struct {
		name        string
		review      func(t *testing.T) *admissionv1.AdmissionReview
		deny        func(*authz.ResourceAttributes) bool
		allowed     bool
		wantMessage []string
	}{
		{
			name: "rejects spec.virtV2vImage",
			review: func(t *testing.T) *admissionv1.AdmissionReview {
				return admissionReview(t, withImage(warmHostPlan()))
			},
			deny:        denyNothing,
			allowed:     false,
			wantMessage: []string{"spec.virtV2vImage", "virt_v2v_image_fqin"},
		},
		{
			name: "rejects spec.virtV2vImage even when the user can create pods in the target namespace",
			review: func(t *testing.T) *admissionv1.AdmissionReview {
				return admissionReview(t, withImage(warmHostPlan()))
			},
			deny:        denyPodCreate("ns1"),
			allowed:     false,
			wantMessage: []string{"spec.virtV2vImage", "virt_v2v_image_fqin"},
		},
		{
			name: "rejects spec.serviceAccount when the user cannot create pods in the target namespace",
			review: func(t *testing.T) *admissionv1.AdmissionReview {
				return admissionReview(t, withServiceAccount(warmHostPlan()))
			},
			deny:        denyPodCreate("target-ns"),
			allowed:     false,
			wantMessage: []string{"spec.serviceAccount", "target-ns"},
		},
		{
			name: "rejects spec.serviceAccount when the user cannot create pods in the plan namespace",
			review: func(t *testing.T) *admissionv1.AdmissionReview {
				return admissionReview(t, withServiceAccount(warmHostPlan()))
			},
			deny:        denyPodCreate("ns1"),
			allowed:     false,
			wantMessage: []string{"spec.serviceAccount", "ns1"},
		},
		{
			name: "accepts spec.serviceAccount when the user can create pods in both namespaces",
			review: func(t *testing.T) *admissionv1.AdmissionReview {
				return admissionReview(t, withServiceAccount(warmHostPlan()))
			},
			deny:    denyNothing,
			allowed: true,
		},
		{
			name: "accepts a plan without overrides even when the user cannot create pods",
			review: func(t *testing.T) *admissionv1.AdmissionReview {
				return admissionReview(t, warmHostPlan())
			},
			deny:    denyPodCreate("target-ns", "ns1"),
			allowed: true,
		},
		{
			name: "rejects an update that introduces spec.virtV2vImage",
			review: func(t *testing.T) *admissionv1.AdmissionReview {
				return updateAdmissionReview(t, warmHostPlan(), withImage(warmHostPlan()))
			},
			deny:        allowAll,
			allowed:     false,
			wantMessage: []string{"spec.virtV2vImage", "virt_v2v_image_fqin"},
		},
		{
			name: "accepts an unrelated update of a plan that already carries overrides",
			review: func(t *testing.T) *admissionv1.AdmissionReview {
				return updateAdmissionReview(t, withServiceAccount(withImage(warmHostPlan())), withServiceAccount(withImage(warmHostPlan())))
			},
			deny:    denyPodCreate("target-ns", "ns1"),
			allowed: true,
		},
		{
			name: "accepts an update that clears the overrides",
			review: func(t *testing.T) *admissionv1.AdmissionReview {
				return updateAdmissionReview(t, withServiceAccount(withImage(warmHostPlan())), warmHostPlan())
			},
			deny:    denyPodCreate("target-ns", "ns1"),
			allowed: true,
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			cl := subjectAccessReviewClient(t, testScheme(t), planClientObjects(), tt.deny)
			response := (&PlanAdmitter{Client: cl}).Admit(tt.review(t))
			assertAdmission(t, response, tt.allowed, tt.wantMessage)
		})
	}
}
