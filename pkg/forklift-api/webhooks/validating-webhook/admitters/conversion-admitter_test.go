package admitters

import (
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	authz "k8s.io/api/authorization/v1"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func baseConversion() api.Conversion {
	return api.Conversion{
		ObjectMeta: metav1.ObjectMeta{Name: "conv", Namespace: "ns1"},
		Spec: api.ConversionSpec{
			Type:            api.InPlace,
			Connection:      api.Connection{Secret: core.ObjectReference{Name: "conn", Namespace: "ns1"}},
			TargetNamespace: "target-ns",
		},
	}
}

func denySecretsIn(namespaces ...string) func(*authz.ResourceAttributes) bool {
	return func(a *authz.ResourceAttributes) bool {
		if a.Resource != "secrets" {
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

func allowAll(*authz.ResourceAttributes) bool {
	return false
}

// TestAdmitConversionSecretAccess asserts that a conversion is only
// admitted when the requesting user is authorized to read the secrets the
// conversion references across namespaces and the secrets of the namespace
// its pod runs in.
func TestAdmitConversionSecretAccess(t *testing.T) {
	cases := []struct {
		name        string
		conversion  api.Conversion
		objects     []client.Object
		deny        func(*authz.ResourceAttributes) bool
		allowed     bool
		wantMessage []string
	}{
		{
			name: "rejects a connection secret from a namespace the user cannot read",
			conversion: func() api.Conversion {
				conversion := baseConversion()
				conversion.Spec.Connection.Secret.Namespace = "secret-ns"
				return conversion
			}(),
			deny:        denySecretsIn("secret-ns"),
			allowed:     false,
			wantMessage: []string{"secrets", "secret-ns"},
		},
		{
			name:       "accepts a connection secret the user can read",
			conversion: baseConversion(),
			deny:       allowAll,
			allowed:    true,
		},
		{
			name:        "rejects a user who cannot read secrets in the target namespace",
			conversion:  baseConversion(),
			deny:        denySecretsIn("target-ns"),
			allowed:     false,
			wantMessage: []string{"secrets", "target-ns"},
		},
		{
			name: "resolves an empty target namespace to the conversion namespace",
			conversion: func() api.Conversion {
				conversion := baseConversion()
				conversion.Spec.TargetNamespace = ""
				return conversion
			}(),
			// Deny only the namespace-wide check so the named connection
			// secret check in the same namespace passes.
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace == "ns1" && a.Name == ""
			},
			allowed:     false,
			wantMessage: []string{"secrets", "ns1"},
		},
		{
			name: "rejects a LUKS disk-encryption secret from a namespace the user cannot read",
			conversion: func() api.Conversion {
				conversion := baseConversion()
				conversion.Spec.DiskEncryption = &api.DiskEncryption{
					Type:   api.DiskEncryptionTypeLUKS,
					Secret: core.ObjectReference{Name: "keys", Namespace: "secret-ns"},
				}
				return conversion
			}(),
			deny:        denySecretsIn("secret-ns"),
			allowed:     false,
			wantMessage: []string{"secrets", "secret-ns"},
		},
		{
			name: "accepts Clevis disk encryption without a secret",
			conversion: func() api.Conversion {
				conversion := baseConversion()
				conversion.Spec.DiskEncryption = &api.DiskEncryption{
					Type: api.DiskEncryptionTypeClevis,
				}
				return conversion
			}(),
			deny:    allowAll,
			allowed: true,
		},
		{
			name: "skips the target namespace check for a remote destination",
			conversion: func() api.Conversion {
				conversion := baseConversion()
				conversion.Spec.Destination = core.ObjectReference{Name: "dest-remote", Namespace: "ns1"}
				return conversion
			}(),
			objects: []client.Object{namedProvider("dest-remote", "ns1", api.VSphere)},
			deny:    denySecretsIn("target-ns"),
			allowed: true,
		},
		{
			name: "skips the connection secret check for a remote InPlace destination",
			conversion: func() api.Conversion {
				conversion := baseConversion()
				conversion.Spec.Destination = core.ObjectReference{Name: "dest-remote", Namespace: "ns1"}
				conversion.Spec.Connection.Secret.Namespace = "secret-ns"
				return conversion
			}(),
			objects: []client.Object{namedProvider("dest-remote", "ns1", api.VSphere)},
			deny:    denySecretsIn("secret-ns"),
			allowed: true,
		},
		{
			name: "still checks the connection secret for remote vSphere DeepInspection",
			conversion: func() api.Conversion {
				conversion := baseConversion()
				conversion.Spec.Type = api.DeepInspection
				conversion.Spec.Destination = core.ObjectReference{Name: "dest-remote", Namespace: "ns1"}
				conversion.Spec.Connection.Secret.Namespace = "secret-ns"
				return conversion
			}(),
			objects:     []client.Object{namedProvider("dest-remote", "ns1", api.VSphere)},
			deny:        denySecretsIn("secret-ns"),
			allowed:     false,
			wantMessage: []string{"secrets", "secret-ns"},
		},
		{
			name: "skips the connection secret check for remote Hyper-V DeepInspection",
			conversion: func() api.Conversion {
				conversion := baseConversion()
				conversion.Spec.Type = api.DeepInspection
				conversion.Spec.Destination = core.ObjectReference{Name: "dest-remote", Namespace: "ns1"}
				conversion.Spec.Connection.Secret.Namespace = "secret-ns"
				conversion.Spec.Settings = map[string]string{"V2V_SOURCE": "hyperv"}
				return conversion
			}(),
			// Remote OpenShift (non-empty URL) so destinationIsHost is false.
			objects: []client.Object{func() client.Object {
				p := namedProvider("dest-remote", "ns1", api.OpenShift)
				p.Spec.URL = "https://remote.example"
				return p
			}()},
			deny:    denySecretsIn("secret-ns"),
			allowed: true,
		},
		{
			name: "fails closed when the destination provider cannot be found",
			conversion: func() api.Conversion {
				conversion := baseConversion()
				conversion.Spec.Destination = core.ObjectReference{Name: "ghost", Namespace: "ns1"}
				return conversion
			}(),
			deny:        allowAll,
			allowed:     false,
			wantMessage: []string{"ghost"},
		},
		// DeepInspection conversions are created standalone (without a
		// plan) and run a tenant-chosen inspection image that mounts the
		// connection and LUKS secrets; they pass through the same checks.
		{
			name: "rejects a standalone deep-inspection connection secret from a namespace the user cannot read",
			conversion: func() api.Conversion {
				conversion := baseConversion()
				conversion.Spec.Type = api.DeepInspection
				conversion.Spec.Connection.Secret.Namespace = "secret-ns"
				return conversion
			}(),
			deny:        denySecretsIn("secret-ns"),
			allowed:     false,
			wantMessage: []string{"secrets", "secret-ns"},
		},
		{
			name: "rejects a standalone deep-inspection LUKS secret from a namespace the user cannot read",
			conversion: func() api.Conversion {
				conversion := baseConversion()
				conversion.Spec.Type = api.DeepInspection
				conversion.Spec.DiskEncryption = &api.DiskEncryption{
					Type:   api.DiskEncryptionTypeLUKS,
					Secret: core.ObjectReference{Name: "keys", Namespace: "secret-ns"},
				}
				return conversion
			}(),
			deny:        denySecretsIn("secret-ns"),
			allowed:     false,
			wantMessage: []string{"secrets", "secret-ns"},
		},
		{
			name: "accepts a standalone deep-inspection conversion for an authorized user",
			conversion: func() api.Conversion {
				conversion := baseConversion()
				conversion.Spec.Type = api.DeepInspection
				return conversion
			}(),
			deny:    allowAll,
			allowed: true,
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			cl := subjectAccessReviewClient(t, testScheme(t), tt.objects, tt.deny)
			response := (&ConversionAdmitter{Client: cl}).Admit(admissionReview(t, tt.conversion))
			assertAdmission(t, response, tt.allowed, tt.wantMessage)
		})
	}
}
