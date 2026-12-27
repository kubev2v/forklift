package migrator

import (
	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	basemigrator "github.com/kubev2v/forklift/pkg/controller/plan/migrator/base"
	libitr "github.com/kubev2v/forklift/pkg/lib/itinerary"
)

// Itinerary is the template migration flow: the cold-migration steps minus
// the power phases (vSphere forbids power operations on templates), hooks,
// the guest-reboot wait, the OpenStack image-conversion phase and the
// preflight inspection. itinerary_test.go asserts this phase list.
func (r *Migrator) Itinerary(vm plan.VM) *libitr.Itinerary {
	if r.IsResumeConversion() {
		return r.resumeItinerary(vm)
	}
	itinerary := &libitr.Itinerary{
		Name: "Template",
		Pipeline: libitr.Pipeline{
			{Name: api.PhaseStarted},
			{Name: api.PhaseCreateCopyAppliance, All: basemigrator.CopyAppliance},
			{Name: api.PhaseWaitForCopyAppliance, All: basemigrator.CopyAppliance},
			{Name: api.PhaseCreateDataVolumes},
			{Name: api.PhaseCopyDisks, All: basemigrator.CDIDiskCopy},
			{Name: api.PhaseAllocateDisks, All: basemigrator.VirtV2vDiskCopy},
			{Name: api.PhaseCreateGuestConversionPod, All: basemigrator.RequiresConversion},
			{Name: api.PhaseConvertGuest, All: basemigrator.RequiresConversion},
			{Name: api.PhaseCopyDisksVirtV2V, All: basemigrator.RequiresConversion | basemigrator.VirtV2vDiskCopy},
			{Name: PhaseCreateTemplate},
			{Name: api.PhaseTeardownCopyAppliance, All: basemigrator.CopyAppliance},
			{Name: api.PhaseCompleted},
		},
		Predicate: basemigrator.NewPredicate(r.Context, &vm),
	}
	return itinerary
}

// resumeItinerary skips the disk copy (the earlier migration already
// copied the disks) and runs conversion, then creates the VMTemplate.
func (r *Migrator) resumeItinerary(vm plan.VM) *libitr.Itinerary {
	itinerary := &libitr.Itinerary{
		Name: "TemplateResume",
		Pipeline: libitr.Pipeline{
			{Name: api.PhaseStarted},
			{Name: api.PhaseCreateGuestConversionPod, All: basemigrator.RequiresConversion},
			{Name: api.PhaseConvertGuest, All: basemigrator.RequiresConversion},
			{Name: PhaseCreateTemplate},
			{Name: api.PhaseCompleted},
		},
		Predicate: basemigrator.NewPredicate(r.Context, &vm),
	}
	return itinerary
}
