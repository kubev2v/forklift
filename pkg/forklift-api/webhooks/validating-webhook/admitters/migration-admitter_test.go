package admitters

import (
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	authz "k8s.io/api/authorization/v1"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// hostMigration builds a migration referencing the warm host plan from the
// plan admitter tests.
func hostMigration(planName string) api.Migration {
	return api.Migration{
		ObjectMeta: metav1.ObjectMeta{Name: "migration", Namespace: "ns1"},
		Spec: api.MigrationSpec{
			Plan: core.ObjectReference{Name: planName, Namespace: "ns1"},
		},
	}
}

// migrationPlanObjects builds the plan the migration references: a warm
// plan from a credentialed vSphere source to the host cluster, with an
// optional LUKS secret on its single VM.
func migrationPlanObjects(luks core.ObjectReference) []client.Object {
	plan := warmHostPlan(luksVM(luks.Name, luks.Namespace))
	plan.Name = "plan"
	return []client.Object{&plan}
}

// TestAdmitMigrationSecretAccess asserts that a migration is only
// admitted when the requesting user is authorized to read every secret
// the migration sets in motion: creating the migration is what makes the
// controller read the source provider's credentials and the plan's LUKS
// secrets with its own cluster-wide privileges and copy them into the
// plan's target namespace.
func TestAdmitMigrationSecretAccess(t *testing.T) {
	cases := []struct {
		name        string
		migration   api.Migration
		objects     []client.Object
		deny        func(*authz.ResourceAttributes) bool
		allowed     bool
		wantMessage []string
	}{
		{
			name:      "rejects a LUKS secret the user cannot read",
			migration: hostMigration("plan"),
			objects:   append(migrationPlanObjects(core.ObjectReference{Name: "keys", Namespace: "secret-ns"}), planClientObjects()...),
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace == "secret-ns"
			},
			allowed:     false,
			wantMessage: []string{"secrets", "secret-ns"},
		},
		{
			name:      "rejects a user who cannot read secrets in the target namespace",
			migration: hostMigration("plan"),
			objects:   append(migrationPlanObjects(core.ObjectReference{}), planClientObjects()...),
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace == "target-ns"
			},
			allowed:     false,
			wantMessage: []string{"secrets", "target-ns"},
		},
		{
			name:      "rejects a source provider secret the user cannot read",
			migration: hostMigration("plan"),
			objects: append(
				migrationPlanObjects(core.ObjectReference{}),
				credentialedProvider("source", "ns1", "ns1"),
				namedProvider("dest-host", "ns1", api.OpenShift),
			),
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace == "ns1" && a.Name == "source-creds"
			},
			allowed:     false,
			wantMessage: []string{"secrets", "source-creds", "ns1"},
		},
		{
			name:      "rejects a remote destination provider secret the user cannot read",
			migration: hostMigration("plan"),
			objects: func() []client.Object {
				plan := warmHostPlan()
				plan.Spec.Provider.Destination.Name = "dest-remote"
				return []client.Object{
					&plan,
					namedProvider("source", "ns1", api.VSphere),
					credentialedProvider("dest-remote", "ns1", "ns1"),
				}
			}(),
			deny: func(a *authz.ResourceAttributes) bool {
				return a.Resource == "secrets" && a.Namespace == "ns1" && a.Name == "dest-remote-creds"
			},
			allowed:     false,
			wantMessage: []string{"secrets", "dest-remote-creds", "ns1"},
		},
		{
			name:      "accepts a migration when the user can read every secret the flow copies",
			migration: hostMigration("plan"),
			objects: append(
				migrationPlanObjects(core.ObjectReference{Name: "keys", Namespace: "secret-ns"}),
				credentialedProvider("source", "ns1", "ns1"),
				namedProvider("dest-host", "ns1", api.OpenShift),
			),
			deny:        allowAll,
			allowed:     true,
			wantMessage: nil,
		},
		{
			name:      "fails closed when the referenced plan is missing",
			migration: hostMigration("no-such-plan"),
			objects:   planClientObjects(),
			deny:      allowAll,
			allowed:   false,
			wantMessage: []string{
				"not found",
			},
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			cl := subjectAccessReviewClient(t, testScheme(t), tt.objects, tt.deny)
			response := (&MigrationAdmitter{Client: cl}).Admit(admissionReview(t, tt.migration))
			assertAdmission(t, response, tt.allowed, tt.wantMessage)
		})
	}
}
