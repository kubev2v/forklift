package migrator

import (
	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	basemigrator "github.com/kubev2v/forklift/pkg/controller/plan/migrator/base"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libitr "github.com/kubev2v/forklift/pkg/lib/itinerary"
)

// Pipeline converts the template itinerary into UI pipeline steps with
// progress tracking.
func (r *Migrator) Pipeline(vm plan.VM) (pipeline []*plan.Step, err error) {
	steps, err := r.Itinerary(vm).List()
	if err != nil {
		return nil, liberr.Wrap(err)
	}
	for _, step := range steps {
		switch step.Name {
		case api.PhaseStarted:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        basemigrator.Initialize,
						Description: "Initialize migration.",
						Progress:    libitr.Progress{Total: 1},
						Phase:       api.StepPending,
					},
				})
		case api.PhaseCreateCopyAppliance:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        basemigrator.ApplianceDeployment,
						Description: "Deploy copy appliance.",
						Progress:    libitr.Progress{Total: 1},
						Phase:       api.StepPending,
					},
				})
		case api.PhaseCopyDisks, api.PhaseAllocateDisks, api.PhaseCopyDisksVirtV2V:
			tasks, pErr := r.builder.Tasks(vm.Ref)
			if pErr != nil {
				err = liberr.Wrap(pErr)
				return
			}
			total := int64(0)
			for _, task := range tasks {
				total += task.Progress.Total
			}
			var taskDescription, taskName string
			switch step.Name {
			case api.PhaseCopyDisks:
				taskName = basemigrator.DiskTransfer
				taskDescription = "Transfer disks."
			case api.PhaseAllocateDisks:
				taskName = basemigrator.DiskAllocation
				taskDescription = "Allocate disks."
			case api.PhaseCopyDisksVirtV2V:
				taskName = basemigrator.DiskTransferV2v
				taskDescription = "Copy disks."
			}
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        taskName,
						Description: taskDescription,
						Progress: libitr.Progress{
							Total: total,
						},
						Annotations: map[string]string{
							"unit": "MB",
						},
						Phase: api.StepPending,
					},
					Tasks: tasks,
				})
		case api.PhaseConvertGuest:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        basemigrator.ImageConversion,
						Description: "Convert image to kubevirt.",
						Progress:    libitr.Progress{Total: 1},
						Phase:       api.StepPending,
					},
				})
		case PhaseCreateTemplate:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        CreateTemplate,
						Description: "Create template.",
						Progress:    libitr.Progress{Total: 1},
						Phase:       api.StepPending,
					},
				})
		case api.PhaseTeardownCopyAppliance:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        basemigrator.ApplianceTeardown,
						Description: "Tear down copy appliance.",
						Progress:    libitr.Progress{Total: 1},
						Phase:       api.StepPending,
					},
				})
		}
	}

	if len(pipeline) == 0 {
		err = liberr.New("Empty pipeline.", "vm", vm.String())
		return
	}

	r.Log.V(2).Info(
		"Pipeline built.",
		"vm",
		vm.String())
	return
}

// Step maps a phase to the pipeline step that executes it.
func (r *Migrator) Step(status *plan.VMStatus) (step string) {
	switch status.Phase {
	case api.PhaseStarted:
		step = basemigrator.Initialize
	case api.PhaseCreateCopyAppliance, api.PhaseWaitForCopyAppliance:
		step = basemigrator.ApplianceDeployment
	case api.PhaseCreateDataVolumes:
		// Map to the disk step that follows so the completed Initialize step
		// is not reopened.
		if _, found := status.FindStep(basemigrator.DiskTransfer); found {
			step = basemigrator.DiskTransfer
		} else {
			step = basemigrator.DiskAllocation
		}
	case api.PhaseCopyDisks:
		step = basemigrator.DiskTransfer
	case api.PhaseAllocateDisks:
		step = basemigrator.DiskAllocation
	case api.PhaseCopyDisksVirtV2V:
		step = basemigrator.DiskTransferV2v
	case api.PhaseCreateGuestConversionPod, api.PhaseConvertGuest:
		step = basemigrator.ImageConversion
	case PhaseCreateTemplate:
		step = CreateTemplate
	case api.PhaseTeardownCopyAppliance:
		step = basemigrator.ApplianceTeardown
	default:
		step = basemigrator.Unknown
	}
	return
}
