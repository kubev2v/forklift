package admitters

import (
	"encoding/json"
	"strings"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	admissionv1 "k8s.io/api/admission/v1beta1"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func vsphereProvider(namespace string) *api.Provider {
	providerType := api.VSphere
	settings := map[string]string{api.SDK: api.ESXI}
	return &api.Provider{
		ObjectMeta: metav1.ObjectMeta{Name: "test-provider", Namespace: namespace},
		Spec: api.ProviderSpec{
			Type:     &providerType,
			Settings: settings,
		},
	}
}

func hostSecret(namespace string, data map[string][]byte) *core.Secret {
	return &core.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "host-secret",
			Namespace: namespace,
			Labels: map[string]string{
				"createdForResourceType": "hosts",
				"createdForResource":     "host-21",
			},
		},
		Data: data,
	}
}

func admitHostSecret(t *testing.T, cl client.Client, secret *core.Secret) *admissionv1.AdmissionResponse {
	t.Helper()
	raw, err := json.Marshal(secret)
	if err != nil {
		t.Fatalf("marshal secret: %v", err)
	}
	review := &admissionv1.AdmissionReview{
		Request: &admissionv1.AdmissionRequest{
			Operation: admissionv1.Create,
			Object:    runtime.RawExtension{Raw: raw},
		},
	}
	return (&SecretAdmitter{Client: cl}).Admit(review)
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := core.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.SchemeBuilder.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

// Admission checks that the referenced provider exists, is readable and is a
// vSphere provider whenever a provider reference is present; the endpoint type
// (ESXi vs vCenter) is only knowable from the provider, so a credential-less
// secret must reference one. A secret that carries its own credentials and
// references no provider is admitted as-is.
// Host secrets referencing an ESXi endpoint provider are admitted without
// credentials (the provider secret can authenticate to the host and is
// resolved at use time by the host controller).
// Host secrets referencing a vCenter endpoint provider must carry their own
// credentials; the webhook rejects them otherwise.
func TestValidateHostSecretAdmission(t *testing.T) {
	scheme := testScheme(t)

	vcenterProvider := func() *api.Provider {
		p := vsphereProvider("test-namespace")
		settings := map[string]string{api.SDK: api.VCenter}
		p.Spec.Settings = settings
		return p
	}
	ovirtProvider := func() *api.Provider {
		p := vsphereProvider("test-namespace")
		ovirt := api.OVirt
		p.Spec.Type = &ovirt
		return p
	}

	cases := []struct {
		name        string
		objects     []client.Object
		data        map[string][]byte
		allowed     bool
		wantMessage []string // substrings expected in the rejection message
	}{
		{
			name:    "ESXi provider with credentials is admitted",
			objects: []client.Object{vsphereProvider("test-namespace")},
			data: map[string][]byte{
				"provider": []byte("test-provider"),
				"ip":       []byte("192.168.100.10"),
				"user":     []byte("admin"),
				"password": []byte("secret"),
			},
			allowed: true,
		},
		{
			name:    "ESXi provider without credentials is admitted",
			objects: []client.Object{vsphereProvider("test-namespace")},
			data: map[string][]byte{
				"provider": []byte("test-provider"),
				"ip":       []byte("192.168.100.10"),
			},
			allowed: true,
		},
		{
			name:    "vCenter provider with credentials is admitted",
			objects: []client.Object{vcenterProvider()},
			data: map[string][]byte{
				"provider": []byte("test-provider"),
				"user":     []byte("admin"),
				"password": []byte("secret"),
			},
			allowed: true,
		},
		{
			name:    "vCenter provider without credentials is rejected",
			objects: []client.Object{vcenterProvider()},
			data: map[string][]byte{
				"provider": []byte("test-provider"),
			},
			allowed:     false,
			wantMessage: []string{"vCenter", "user", "password"},
		},
		{
			name:    "vCenter provider with user but no password is rejected",
			objects: []client.Object{vcenterProvider()},
			data: map[string][]byte{
				"provider": []byte("test-provider"),
				"user":     []byte("admin"),
			},
			allowed:     false,
			wantMessage: []string{"vCenter", "user", "password"},
		},
		{
			name:    "vCenter provider with empty user is rejected",
			objects: []client.Object{vcenterProvider()},
			data: map[string][]byte{
				"provider": []byte("test-provider"),
				"user":     []byte(""),
				"password": []byte("secret"),
			},
			allowed:     false,
			wantMessage: []string{"vCenter", "user", "password"},
		},
		{
			name:    "missing provider reference is rejected",
			objects: nil,
			data: map[string][]byte{
				"provider": []byte("does-not-exist"),
			},
			allowed:     false,
			wantMessage: []string{"does-not-exist", "not found"},
		},
		{
			name: "provider in a different namespace is rejected with a cross-namespace message",
			objects: []client.Object{func() *api.Provider {
				p := vsphereProvider("other-namespace")
				return p
			}()},
			data: map[string][]byte{
				"provider": []byte("test-provider"),
				"user":     []byte("admin"),
				"password": []byte("secret"),
			},
			allowed:     false,
			wantMessage: []string{"test-provider", "other-namespace", "namespace"},
		},
		{
			name:    "host secret without a provider reference and without credentials is rejected",
			objects: nil,
			data: map[string][]byte{
				"ip": []byte("192.168.100.10"),
			},
			allowed:     false,
			wantMessage: []string{"provider"},
		},
		{
			name:    "host secret without a provider reference and with credentials is admitted",
			objects: nil,
			data: map[string][]byte{
				"user":     []byte("admin"),
				"password": []byte("secret"),
			},
			allowed: true,
		},
		{
			name:    "non-vSphere provider is rejected",
			objects: []client.Object{ovirtProvider()},
			data: map[string][]byte{
				"provider": []byte("test-provider"),
			},
			allowed:     false,
			wantMessage: []string{"test-provider", "vSphere"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objects...).Build()
			secret := hostSecret("test-namespace", tc.data)
			response := admitHostSecret(t, cli, secret)
			if response.Allowed != tc.allowed {
				var message string
				if response.Result != nil {
					message = response.Result.Message
				}
				t.Fatalf("allowed = %v, want %v (message: %s)", response.Allowed, tc.allowed, message)
			}
			if !tc.allowed && response.Result != nil {
				for _, want := range tc.wantMessage {
					if !strings.Contains(response.Result.Message, want) {
						t.Errorf("rejection message %q does not contain %q", response.Result.Message, want)
					}
				}
			}
		})
	}
}
