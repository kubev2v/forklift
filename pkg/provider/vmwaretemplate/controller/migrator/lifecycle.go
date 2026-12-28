package migrator

import (
	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/controller/plan/adapter"
	"github.com/kubev2v/forklift/pkg/lib/logging"
)

// Init sets up the vSphere adapter builder used for disk-transfer tasks.
func (r *Migrator) Init() (err error) {
	a, err := adapter.New(r.Source.Provider)
	if err != nil {
		return
	}
	r.builder, err = a.Builder(r.Context)
	return
}

// Begin is a no-op. Components are initialized in New/Init.
func (r *Migrator) Begin() (err error) {
	return
}

// Complete is a no-op. Cleanup runs in the teardown phases.
func (r *Migrator) Complete(vm *plan.VMStatus) {
}

// Logger returns the context logger.
func (r *Migrator) Logger() (logger logging.LevelLogger) {
	return r.Log
}

// Status returns the VM status for vm, reusing the current migration
// status when one exists. Template plans are never warm.
func (r *Migrator) Status(vm plan.VM) (status *plan.VMStatus) {
	if current, found := r.Plan.Status.Migration.FindVM(vm.Ref); !found {
		status = &plan.VMStatus{VM: vm}
	} else {
		status = current
	}
	return
}

// Reset re-initializes a VM status and sets the pipeline. Template plans
// are never warm. Resume-conversion still applies.
func (r *Migrator) Reset(vm *plan.VMStatus, pipeline []*plan.Step) {
	vm.DeleteCondition(api.ConditionCanceled, api.ConditionFailed)
	vm.MarkReset()
	itr := r.Itinerary(vm.VM)
	step, _ := itr.First()
	vm.Phase = step.Name
	vm.Pipeline = pipeline
	vm.Error = nil
	if r.IsResumeConversion() {
		return
	}
	vm.DisksCopied = false
}
