package plan

import (
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/provider"
	core "k8s.io/api/core/v1"
)

func TestOffloadProvidersMatch(t *testing.T) {
	plan := &api.Plan{
		Spec: api.PlanSpec{
			Provider: provider.Pair{
				Source:      core.ObjectReference{Name: "vsphere", Namespace: "mtv"},
				Destination: core.ObjectReference{Name: "host", Namespace: "mtv"},
			},
		},
	}
	matching := &api.StorageMap{
		Spec: api.StorageMapSpec{Provider: plan.Spec.Provider},
	}
	if !offloadProvidersMatch(plan, matching) {
		t.Fatal("expected matching provider pairs to agree")
	}

	mismatch := &api.StorageMap{
		Spec: api.StorageMapSpec{
			Provider: provider.Pair{
				Source:      core.ObjectReference{Name: "other", Namespace: "dev"},
				Destination: plan.Spec.Provider.Destination,
			},
		},
	}
	if offloadProvidersMatch(plan, mismatch) {
		t.Fatal("expected a different source provider to disagree")
	}

	emptySource := &api.StorageMap{
		Spec: api.StorageMapSpec{
			Provider: provider.Pair{
				Destination: plan.Spec.Provider.Destination,
			},
		},
	}
	if offloadProvidersMatch(plan, emptySource) {
		t.Fatal("expected an empty map source provider to disagree")
	}
}
