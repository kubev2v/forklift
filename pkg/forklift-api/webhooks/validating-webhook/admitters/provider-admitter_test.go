package admitters

import (
	"encoding/json"
	"strings"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	admissionv1 "k8s.io/api/admission/v1beta1"
	authenticationv1 "k8s.io/api/authentication/v1"
	authz "k8s.io/api/authorization/v1"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func typedProvider(providerType api.ProviderType, settings map[string]string) api.Provider {
	return api.Provider{
		Spec: api.ProviderSpec{
			Type:     &providerType,
			Settings: settings,
		},
	}
}

// admitProvider runs the provider admitter on an admission review carrying
// the given provider, the way the webhook server does. An optional client
// backs the SubjectAccessReview checks.
func admitProvider(t *testing.T, provider api.Provider, operation admissionv1.Operation, cl ...client.Client) *admissionv1.AdmissionResponse {
	t.Helper()
	raw, err := json.Marshal(provider)
	if err != nil {
		t.Fatalf("marshal provider: %v", err)
	}
	review := &admissionv1.AdmissionReview{
		Request: &admissionv1.AdmissionRequest{
			Operation: operation,
			UserInfo:  authenticationv1.UserInfo{Username: "alice"},
			Object:    runtime.RawExtension{Raw: raw},
		},
	}
	admitter := &ProviderAdmitter{}
	if len(cl) > 0 {
		admitter.Client = cl[0]
	}
	return admitter.Admit(review)
}

// TestAdmitDatacenterSetting asserts the admission behavior of the
// datacenter setting: the combination with a direct ESXi SDK endpoint is
// rejected on create and update, and every other combination — including
// the setting on non-vSphere providers — is allowed.
func TestAdmitDatacenterSetting(t *testing.T) {
	cases := []struct {
		name        string
		provider    api.Provider
		operation   admissionv1.Operation
		allowed     bool
		wantMessage []string // substrings expected in the rejection message
	}{
		{
			name:        "rejects datacenter with esxi endpoint on create",
			provider:    typedProvider(api.VSphere, map[string]string{api.Datacenter: "DC0", api.SDK: api.ESXI}),
			operation:   admissionv1.Create,
			allowed:     false,
			wantMessage: []string{"datacenter", "ESXi"},
		},
		{
			name:        "rejects datacenter with esxi endpoint on update",
			provider:    typedProvider(api.VSphere, map[string]string{api.Datacenter: "DC0", api.SDK: api.ESXI}),
			operation:   admissionv1.Update,
			allowed:     false,
			wantMessage: []string{"datacenter", "ESXi"},
		},
		{
			name:      "accepts datacenter with vcenter endpoint",
			provider:  typedProvider(api.VSphere, map[string]string{api.Datacenter: "DC0", api.SDK: api.VCenter}),
			operation: admissionv1.Create,
			allowed:   true,
		},
		{
			name:      "accepts datacenter without sdk endpoint",
			provider:  typedProvider(api.VSphere, map[string]string{api.Datacenter: "DC0"}),
			operation: admissionv1.Create,
			allowed:   true,
		},
		{
			name:      "accepts empty datacenter with esxi endpoint",
			provider:  typedProvider(api.VSphere, map[string]string{api.Datacenter: "", api.SDK: api.ESXI}),
			operation: admissionv1.Create,
			allowed:   true,
		},
		{
			name:      "ignores datacenter on non-vSphere providers",
			provider:  typedProvider(api.OVirt, map[string]string{api.Datacenter: "DC0", api.SDK: api.ESXI}),
			operation: admissionv1.Create,
			allowed:   true,
		},
		{
			name:        "still rejects an invalid sdk endpoint",
			provider:    typedProvider(api.VSphere, map[string]string{api.Datacenter: "DC0", api.SDK: "bogus"}),
			operation:   admissionv1.Create,
			allowed:     false,
			wantMessage: []string{"invalid SDK endpoint type"},
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			response := admitProvider(t, tt.provider, tt.operation)
			if response.Allowed != tt.allowed {
				t.Fatalf("admission allowed = %v, want %v", response.Allowed, tt.allowed)
			}
			if tt.allowed {
				return
			}
			if response.Result == nil {
				t.Fatal("rejected admission response has no result")
			}
			for _, want := range tt.wantMessage {
				if !strings.Contains(response.Result.Message, want) {
					t.Errorf("rejection message %q does not contain %q", response.Result.Message, want)
				}
			}
		})
	}
}

// credentialProvider builds a vSphere provider referencing a secret, the
// way a user-provisioned provider looks.
func credentialProvider(namespace, secretNamespace string) api.Provider {
	pt := api.VSphere
	return api.Provider{
		ObjectMeta: metav1.ObjectMeta{Name: "provider", Namespace: namespace},
		Spec: api.ProviderSpec{
			Type: &pt,
			URL:  "https://vcenter.example.com/sdk",
			Secret: core.ObjectReference{
				Name:      "creds",
				Namespace: secretNamespace,
			},
		},
	}
}

// TestAdmitProviderSecretAccess asserts that a provider is only admitted
// when the secret it references lives in the provider's own namespace and
// the requesting user is authorized to read it.
//
// The provider controller reads the secret with its own cluster-wide
// privileges and the plan controller copies its contents verbatim into a
// Secret in the plan's tenant-chosen target namespace, so a provider may
// never reference a secret the requesting user could not have read.
func TestAdmitProviderSecretAccess(t *testing.T) {
	cases := []struct {
		name        string
		provider    api.Provider
		objects     []client.Object
		deny        func(*authz.ResourceAttributes) bool
		allowed     bool
		wantMessage []string
	}{
		{
			name:        "rejects a secret reference from another namespace",
			provider:    credentialProvider("ns1", "other-ns"),
			deny:        allowAll,
			allowed:     false,
			wantMessage: []string{"must be in the provider namespace", "ns1", "other-ns"},
		},
		{
			name:        "rejects a secret the user cannot read",
			provider:    credentialProvider("ns1", "ns1"),
			deny:        denySecretsIn("ns1"),
			allowed:     false,
			wantMessage: []string{"secrets", "creds", "ns1"},
		},
		{
			name:        "resolves an empty secret namespace to the provider namespace",
			provider:    credentialProvider("ns1", ""),
			deny:        denySecretsIn("ns1"),
			allowed:     false,
			wantMessage: []string{"secrets", "ns1"},
		},
		{
			name:     "accepts a secret the user can read",
			provider: credentialProvider("ns1", "ns1"),
			deny:     allowAll,
			allowed:  true,
		},
		{
			name: "accepts a provider without a secret reference",
			provider: func() api.Provider {
				provider := credentialProvider("ns1", "")
				provider.Spec.Secret.Name = ""
				return provider
			}(),
			deny:    denySecretsIn("ns1"),
			allowed: true,
		},
		{
			name: "accepts the host provider without secret authorization",
			provider: func() api.Provider {
				pt := api.OpenShift
				return api.Provider{
					ObjectMeta: metav1.ObjectMeta{Name: "host", Namespace: "ns1"},
					Spec:       api.ProviderSpec{Type: &pt},
				}
			}(),
			deny:    denySecretsIn("ns1"),
			allowed: true,
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			cl := subjectAccessReviewClient(t, testScheme(t), tt.objects, tt.deny)
			response := admitProvider(t, tt.provider, admissionv1.Create, cl)
			assertAdmission(t, response, tt.allowed, tt.wantMessage)
		})
	}
}
