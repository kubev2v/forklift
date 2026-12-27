package migrator

import (
	"errors"
	"fmt"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	basemigrator "github.com/kubev2v/forklift/pkg/controller/plan/migrator/base"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/provider/vmbuild"
	vmtebuilder "github.com/kubev2v/forklift/pkg/provider/vmwaretemplate/controller/builder"
)

// ExecutePhase handles PhaseCreateTemplate itself and returns false for
// everything else, delegating to the shared executor (disk transfer,
// guest conversion, copy appliance).
func (r *Migrator) ExecutePhase(vm *plan.VMStatus) (ok bool, err error) {
	switch vm.Phase {
	case PhaseCreateTemplate:
		return r.createTemplate(vm)
	default:
		return false, nil
	}
}

// createTemplate creates the VMTemplate on the destination: populate,
// render, ensure by migration labels (adopt PVCs/DVs, set migration-done),
// tear down the copy-transfer machinery, then advance to the next phase.
func (r *Migrator) createTemplate(vm *plan.VMStatus) (ok bool, err error) {
	ok = true

	step, found := vm.FindStep(r.Step(vm))
	if !found {
		vm.AddError(fmt.Sprintf("Step %q not found", r.Step(vm)))
		return ok, nil
	}
	step.MarkStarted()
	step.Phase = api.StepRunning

	vmRef := vm.Ref
	vInventory, pErr := r.Source.Inventory.VM(&vmRef)
	if pErr != nil {
		if errors.As(pErr, &web.NotFoundError{}) {
			step.AddError(fmt.Sprintf("VM %q not found in source inventory", vmRef.String()))
			return ok, nil
		}
		// Inventory initialization or interruption: retry.
		if errors.As(pErr, &web.ProviderNotReadyError{}) {
			return ok, pErr
		}
		step.AddError(pErr.Error())
		return ok, nil
	}
	vsphereVM, isVSphere := vInventory.(*model.VM)
	if !isVSphere {
		step.AddError(fmt.Sprintf("VM %q is of unexpected type %T (only vSphere templates are supported)", vmRef.String(), vInventory))
		return ok, nil
	}

	pvcs, pErr := r.ensurer.ListDiskPVCs(vmRef)
	if pErr != nil {
		if errors.As(pErr, &web.ProviderNotReadyError{}) {
			return ok, pErr
		}
		step.AddError(pErr.Error())
		return ok, nil
	}

	migrationUID := ""
	if r.Migration != nil {
		migrationUID = string(r.Migration.UID)
	}
	info, pErr := vmtebuilder.Populate(vsphereVM, vm, r.Plan, pvcs, vmtebuilder.Options{
		Inventory:         r.Source.Inventory,
		MigrationUID:      migrationUID,
		DestinationClient: r.Destination.Client,
	})
	if pErr != nil {
		if errors.As(pErr, &web.ProviderNotReadyError{}) {
			return ok, pErr
		}
		step.AddError(pErr.Error())
		return ok, nil
	}

	object, pErr := vmbuild.Build(info, vmbuild.VirtualMachineTemplate)
	if pErr != nil {
		step.AddError(pErr.Error())
		return ok, nil
	}

	if pErr = r.ensurer.VirtualMachineTemplate(vm, object); pErr != nil {
		if !errors.As(pErr, &web.ProviderNotReadyError{}) {
			step.AddError(pErr.Error())
			return ok, nil
		}
		return ok, pErr
	}

	// Tear down the copy-transfer machinery. A DataVolume cleanup error
	// fails the VM. Consumer/importer pod cleanup errors are retryable
	// and propagate.
	if pErr = r.ensurer.DeleteDataVolumes(vm); pErr != nil {
		step.AddError(pErr.Error())
		return ok, nil
	}
	if pErr = r.ensurer.DeletePVCConsumerPods(vm); pErr != nil {
		return ok, liberr.Wrap(pErr)
	}
	if pErr = r.ensurer.DeleteImporterPodsForDisks(vm); pErr != nil {
		return ok, liberr.Wrap(pErr)
	}

	basemigrator.NextPhase(r, vm)
	return ok, nil
}
