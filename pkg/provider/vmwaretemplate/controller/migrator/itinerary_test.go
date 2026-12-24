package migrator

import (
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	basemigrator "github.com/kubev2v/forklift/pkg/controller/plan/migrator/base"
)

func newTestContext(planSpecType api.MigrationType) *plancontext.Context {
	vsphere := api.VSphere
	return &plancontext.Context{
		Plan: &api.Plan{
			Spec: api.PlanSpec{
				Type: planSpecType,
			},
		},
		Source: plancontext.Source{
			Provider: &api.Provider{
				Spec: api.ProviderSpec{
					Type: &vsphere,
				},
			},
		},
	}
}

func newTestBaseMigrator(planSpecType api.MigrationType) *basemigrator.BaseMigrator {
	return &basemigrator.BaseMigrator{Context: newTestContext(planSpecType)}
}

func newTestMigrator(planSpecType api.MigrationType) *Migrator {
	return &Migrator{Context: newTestContext(planSpecType)}
}

func testVM() plan.VM {
	return plan.VM{Ref: ref.Ref{ID: "vm-1", Name: "src-template"}}
}

func TestItineraryIsColdLike(t *testing.T) {
	m := newTestMigrator(api.MigrationTemplate)
	itr := m.Itinerary(testVM())

	phaseNames := map[string]bool{}
	for _, step := range itr.Pipeline {
		phaseNames[step.Name] = true
	}
	for _, phase := range []string{
		api.PhaseStarted,
		api.PhaseCreateDataVolumes,
		api.PhaseCopyDisks,
		api.PhaseCreateGuestConversionPod,
		api.PhaseConvertGuest,
		PhaseCreateTemplate,
		api.PhaseCompleted,
	} {
		if !phaseNames[phase] {
			t.Errorf("itinerary missing phase %q", phase)
		}
	}

	for _, phase := range []string{
		api.PhaseStorePowerState,
		api.PhasePowerOffSource,
		api.PhaseWaitForPowerOff,
		api.PhasePreHook,
		api.PhasePostHook,
		api.PhaseWaitForGuestReboots,
		api.PhaseConvertOpenstackSnapshot,
		api.PhasePreflightInspection,
	} {
		if phaseNames[phase] {
			t.Errorf("itinerary must not include phase %q", phase)
		}
	}

	// Warm-only phases must not appear for template plans.
	for _, phase := range []string{
		api.PhaseCreateInitialSnapshot,
		api.PhaseCopyingPaused,
		api.PhaseCreateSnapshot,
	} {
		if phaseNames[phase] {
			t.Errorf("itinerary must not include warm phase %q", phase)
		}
	}
}

func TestStepMapsCreateVMToCreateTemplate(t *testing.T) {
	m := newTestMigrator(api.MigrationTemplate)
	status := &plan.VMStatus{
		VM:    testVM(),
		Phase: PhaseCreateTemplate,
	}
	if got := m.Step(status); got != CreateTemplate {
		t.Errorf("Step(PhaseCreateTemplate) = %q, want %q", got, CreateTemplate)
	}

	status.Phase = api.PhaseConvertGuest
	if got := m.Step(status); got != basemigrator.ImageConversion {
		t.Errorf("Step(PhaseConvertGuest) = %q, want %q", got, basemigrator.ImageConversion)
	}
}

func TestStepMapsCreateDataVolumesToDiskStep(t *testing.T) {
	m := newTestMigrator(api.MigrationTemplate)

	withDiskTransfer := &plan.VMStatus{
		VM:    testVM(),
		Phase: api.PhaseCreateDataVolumes,
		Pipeline: []*plan.Step{
			{Task: plan.Task{Name: basemigrator.DiskTransfer}},
		},
	}
	if got := m.Step(withDiskTransfer); got != basemigrator.DiskTransfer {
		t.Errorf("Step(PhaseCreateDataVolumes) = %q, want %q", got, basemigrator.DiskTransfer)
	}

	withDiskAllocation := &plan.VMStatus{
		VM:    testVM(),
		Phase: api.PhaseCreateDataVolumes,
		Pipeline: []*plan.Step{
			{Task: plan.Task{Name: basemigrator.DiskAllocation}},
		},
	}
	if got := m.Step(withDiskAllocation); got != basemigrator.DiskAllocation {
		t.Errorf("Step(PhaseCreateDataVolumes) = %q, want %q", got, basemigrator.DiskAllocation)
	}
}

func TestTemplateItineraryMatchesColdMinusOmittedPhases(t *testing.T) {
	// Template itinerary == cold itinerary minus the omitted phases.
	cold := newTestBaseMigrator(api.MigrationCold).Itinerary(testVM())
	tmpl := newTestMigrator(api.MigrationTemplate).Itinerary(testVM())

	omittedPhases := map[string]bool{
		api.PhaseStorePowerState:          true,
		api.PhasePowerOffSource:           true,
		api.PhaseWaitForPowerOff:          true,
		api.PhasePreHook:                  true,
		api.PhasePostHook:                 true,
		api.PhaseWaitForGuestReboots:      true,
		api.PhaseConvertOpenstackSnapshot: true,
		api.PhasePreflightInspection:      true,
	}
	var want []string
	for _, step := range cold.Pipeline {
		if omittedPhases[step.Name] {
			continue
		}
		name := step.Name
		if name == api.PhaseCreateVM {
			name = PhaseCreateTemplate
		}
		want = append(want, name)
	}
	var got []string
	for _, step := range tmpl.Pipeline {
		got = append(got, step.Name)
	}
	if len(want) != len(got) {
		t.Fatalf("template itinerary diverged from cold itinerary minus omitted phases:\nwant: %v\ngot:  %v", want, got)
	}
	for i := range want {
		if want[i] != got[i] {
			t.Fatalf("template itinerary diverged from cold itinerary at index %d:\nwant: %v\ngot:  %v", i, want, got)
		}
	}
}

func TestResumeConversionItinerary(t *testing.T) {
	m := newTestMigrator(api.MigrationTemplate)
	m.Migration = &api.Migration{
		Spec: api.MigrationSpec{
			ResumeConversion: true,
		},
	}
	itr := m.Itinerary(testVM())

	phaseNames := map[string]bool{}
	for _, step := range itr.Pipeline {
		phaseNames[step.Name] = true
	}
	for _, phase := range []string{
		api.PhaseStarted,
		api.PhaseCreateGuestConversionPod,
		api.PhaseConvertGuest,
		PhaseCreateTemplate,
		api.PhaseCompleted,
	} {
		if !phaseNames[phase] {
			t.Errorf("resume itinerary missing phase %q", phase)
		}
	}
	for _, phase := range []string{
		api.PhaseCreateDataVolumes,
		api.PhaseCopyDisks,
		api.PhaseAllocateDisks,
		api.PhaseCopyDisksVirtV2V,
		api.PhaseStorePowerState,
		api.PhasePowerOffSource,
	} {
		if phaseNames[phase] {
			t.Errorf("resume itinerary must not include phase %q", phase)
		}
	}
}
