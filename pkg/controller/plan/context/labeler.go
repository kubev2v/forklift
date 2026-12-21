package context

import (
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	"github.com/kubev2v/forklift/pkg/labeler"
)

const (
	LabelMigration = "migration"
	LabelPlan      = "plan"
	LabelVM        = "vmID"
	// migration-done label (value=Migration.UID), set when migration ownership is transferred to the VM
	LabelMigrationDone = "migration-done"
)

// TODO: comments, prune methods
type Labeler struct {
	*Context
	labeler.Labeler
}

func (r *Labeler) PlanLabels() map[string]string {
	return map[string]string{
		LabelPlan: string(r.Plan.GetUID()),
	}
}

func (r *Labeler) MigrationLabels() map[string]string {
	return map[string]string{
		LabelMigration: string(r.Migration.UID),
		LabelPlan:      string(r.Plan.GetUID()),
	}
}

func (r *Labeler) MigrationVMLabels(vmRef ref.Ref) map[string]string {
	labels := r.MigrationLabels()
	labels[LabelVM] = vmRef.ID
	return labels
}

func (r *Labeler) PlanVMLabels(vmRef ref.Ref) map[string]string {
	labels := r.PlanLabels()
	labels[LabelVM] = vmRef.ID
	return labels
}
