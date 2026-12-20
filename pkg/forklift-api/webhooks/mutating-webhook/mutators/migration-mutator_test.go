package mutators

import (
	"encoding/json"
	"testing"

	. "github.com/onsi/gomega"
	admissionv1 "k8s.io/api/admission/v1beta1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/provider"
)

func TestMigrationMutatorStampsOffloadMapVersion(t *testing.T) {
	g := NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(api.SchemeBuilder.AddToScheme(scheme)).To(Succeed())

	storageMap := &api.StorageMap{
		ObjectMeta: meta.ObjectMeta{Name: "shared", Namespace: "mtv", ResourceVersion: "7"},
		Spec: api.StorageMapSpec{
			Provider: provider.Pair{
				Source:      core.ObjectReference{Name: "vsphere", Namespace: "mtv"},
				Destination: core.ObjectReference{Name: "host", Namespace: "mtv"},
			},
			Map: []api.StoragePair{{
				OffloadPlugin: &api.OffloadPlugin{
					VSphereXcopyPluginConfig: &api.VSphereXcopyPluginConfig{SecretRef: "array-creds"},
				},
			}},
		},
	}
	p := &api.Plan{
		ObjectMeta: meta.ObjectMeta{Name: "plan", Namespace: "mtv"},
		Spec: api.PlanSpec{
			Map: plan.Map{Storage: core.ObjectReference{Name: "shared", Namespace: "mtv"}},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(p, storageMap).Build()

	migration := api.Migration{
		Spec: api.MigrationSpec{Plan: core.ObjectReference{Name: "plan", Namespace: "mtv"}},
	}
	raw, err := json.Marshal(migration)
	g.Expect(err).NotTo(HaveOccurred())

	resp := (&MigrationMutator{Client: c}).Mutate(&admissionv1.AdmissionReview{
		Request: &admissionv1.AdmissionRequest{Object: runtime.RawExtension{Raw: raw}},
	})
	g.Expect(resp.Allowed).To(BeTrue())
	g.Expect(resp.Patch).NotTo(BeEmpty())

	var ops []map[string]interface{}
	g.Expect(json.Unmarshal(resp.Patch, &ops)).To(Succeed())
	g.Expect(ops).To(HaveLen(1))
	annotations := ops[0]["value"].(map[string]interface{})
	g.Expect(annotations[api.AnnAuthorizedStorageMapVersion]).To(Equal(api.AuthorizedStorageMapVersion(storageMap)))
}
