package base

import (
	"fmt"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/controller/plan/adapter"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libitr "github.com/kubev2v/forklift/pkg/lib/itinerary"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/settings"
)

type BaseMigrator struct {
	*plancontext.Context
	builder adapter.Builder
}

func (r *BaseMigrator) Init() (err error) {
	a, err := adapter.New(r.Source.Provider)
	if err != nil {
		return
	}
	r.builder, err = a.Builder(r.Context)
	if err != nil {
		return
	}
	return
}

func (r *BaseMigrator) Logger() (logger logging.LevelLogger) {
	return r.Log
}

func (r *BaseMigrator) Begin() (err error) {
	return
}

func (r *BaseMigrator) Complete(vm *plan.VMStatus) {
}

func (r *BaseMigrator) Status(vm plan.VM) (status *plan.VMStatus) {
	if current, found := r.Plan.Status.Migration.FindVM(vm.Ref); !found {
		status = &plan.VMStatus{VM: vm}
		if r.Plan.IsWarm() {
			status.Warm = &plan.Warm{}
		}
	} else {
		status = current
		// The itinerary reads the hooks from the status while the pipeline is
		// built from the spec, so a hook removed before a retry must go here too.
		status.Hooks = vm.Hooks
	}
	return
}

func (r *BaseMigrator) Reset(vm *plan.VMStatus, pipeline []*plan.Step) {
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
	if r.Plan.IsWarm() {
		vm.Warm = &plan.Warm{}
	}
}

// Pipeline builds the pipeline for vm from its itinerary.
func (r *BaseMigrator) Pipeline(vm plan.VM) (pipeline []*plan.Step, err error) {
	itinerary := r.Itinerary(vm)
	steps, err := itinerary.List()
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
						Name:        Initialize,
						Description: "Initialize migration.",
						Progress:    libitr.Progress{Total: 1},
						Phase:       api.StepPending,
					},
				})
		case api.PhasePreHook:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        api.PhasePreHook,
						Description: "Run pre-migration hook.",
						Progress:    libitr.Progress{Total: 1},
						Phase:       api.StepPending,
					},
				})
		case api.PhaseAllocateDisks, api.PhaseCopyDisks, api.PhaseCopyDisksVirtV2V, api.PhaseConvertOpenstackSnapshot:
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
				taskName = DiskTransfer
				taskDescription = "Transfer disks."
			case api.PhaseAllocateDisks:
				taskName = DiskAllocation
				taskDescription = "Allocate disks."
			case api.PhaseCopyDisksVirtV2V:
				taskName = DiskTransferV2v
				taskDescription = "Copy disks."
			case api.PhaseConvertOpenstackSnapshot:
				taskName = api.PhaseConvertOpenstackSnapshot
				taskDescription = "Convert OpenStack snapshot."
			default:
				err = liberr.New(fmt.Sprintf("Unknown step '%s'. Not implemented.", step.Name))
				return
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
		case api.PhaseFinalize:
			tasks, pErr := r.builder.Tasks(vm.Ref)
			if pErr != nil {
				err = liberr.Wrap(pErr)
				return
			}
			total := int64(0)
			for _, task := range tasks {
				total += task.Progress.Total
			}
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        Cutover,
						Description: "Finalize disk transfer.",
						Progress: libitr.Progress{
							Total: total,
						},
						Annotations: map[string]string{
							"unit": "MB",
						},
					},
					Tasks: tasks,
				})
		case api.PhaseConvertGuest:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        ImageConversion,
						Description: "Convert image to kubevirt.",
						Progress:    libitr.Progress{Total: 1},
						Phase:       api.StepPending,
					},
				})
		case api.PhasePostHook:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        api.PhasePostHook,
						Description: "Run post-migration hook.",
						Progress:    libitr.Progress{Total: 1},
						Phase:       api.StepPending,
					},
				})
		case api.PhaseCreateVM:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        VMCreation,
						Description: "Create VM.",
						Phase:       api.StepPending,
						Progress:    libitr.Progress{Total: 1},
					},
				})
		case api.PhaseWaitForGuestReboots:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        api.PhaseWaitForGuestReboots,
						Description: "Wait for Windows guest reboot after conversion.",
						Phase:       api.StepPending,
						Progress:    libitr.Progress{Total: 1},
					},
				})
		case api.PhasePreflightInspection:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        PreflightInspection,
						Description: "Inspect VM before migration.",
						Phase:       api.StepPending,
						Progress:    libitr.Progress{Total: 1},
					},
				})
		case api.PhaseWaitForFinalSnapshotRemoval:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        WaitForSnapshotConsolidation,
						Description: "Waiting for final snapshot removal and consolidation",
						Phase:       api.StepPending,
						Progress:    libitr.Progress{Total: 1},
					},
				})
		case api.PhaseCreateCopyAppliance:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        ApplianceDeployment,
						Description: "Deploy copy appliance.",
						Progress:    libitr.Progress{Total: 1},
						Phase:       api.StepPending,
					},
				})
		case api.PhaseTeardownCopyAppliance:
			pipeline = append(
				pipeline,
				&plan.Step{
					Task: plan.Task{
						Name:        ApplianceTeardown,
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

func (r *BaseMigrator) Itinerary(vm plan.VM) (itinerary *libitr.Itinerary) {
	switch {
	case r.IsResumeConversion():
		itinerary = r.resumeConversionItinerary()
	case r.Plan.Spec.Type == api.MigrationOnlyConversion:
		itinerary = r.onlyConversionItinerary()
	case r.Plan.IsWarm():
		if settings.Settings.EnabledForPlan(r.Plan) {
			itinerary = r.warmCopyApplianceItinerary()
		} else {
			itinerary = r.warmItinerary()
		}
	default:
		itinerary = r.coldItinerary()
	}
	itinerary.Predicate = &BasePredicate{vm: &vm, context: r.Context}
	return
}

func (r *BaseMigrator) ExecutePhase(vm *plan.VMStatus) (ok bool, err error) {
	// return ok = false to delegate to default itinerary implementation
	// in plan/migration.go
	return
}

// Step gets the name of the pipeline step corresponding to the current VM phase.
func (r *BaseMigrator) Step(status *plan.VMStatus) (step string) {
	switch status.Phase {
	case api.PhaseStarted, api.PhaseCreateInitialSnapshot, api.PhaseWaitForInitialSnapshot, api.PhaseStoreInitialSnapshotDeltas:
		step = Initialize
	case api.PhaseAllocateDisks:
		step = DiskAllocation
	case api.PhaseCopyDisks, api.PhaseCopyingPaused, api.PhaseRemovePreviousSnapshot,
		api.PhaseWaitForPreviousSnapshotRemoval, api.PhaseCreateSnapshot, api.PhaseWaitForSnapshot,
		api.PhaseStoreSnapshotDeltas, api.PhaseAddCheckpoint, api.PhaseConvertOpenstackSnapshot,
		api.PhaseReleaseCopyAppliance, api.PhaseWaitForCopyApplianceReleased,
		api.PhaseRefreshCopyAppliance, api.PhaseWaitForRefreshedCopyAppliance:
		step = DiskTransfer
	case api.PhaseCreateDataVolumes:
		// When executing Preflight Inspection, this phase maps to the appropriate
		// disk step to avoid UI pipeline artifacts. For CDI flow it maps to DiskTransfer,
		// for virt-v2v flow it maps to DiskAllocation.
		if r.Plan.ShouldRunPreflightInspection() {
			if _, found := status.FindStep(DiskTransfer); found {
				step = DiskTransfer
			} else {
				step = DiskAllocation
			}
		} else {
			step = Initialize
		}
	case api.PhaseRemovePenultimateSnapshot, api.PhaseWaitForPenultimateSnapshotRemoval, api.PhaseCreateFinalSnapshot,
		api.PhaseWaitForFinalSnapshot, api.PhaseAddFinalCheckpoint, api.PhaseFinalize, api.PhaseRemoveFinalSnapshot,
		api.PhaseReleaseCopyApplianceBeforeCutover, api.PhaseWaitForCopyApplianceReleasedBeforeCutover,
		api.PhaseRefreshCopyApplianceBeforeFinalize, api.PhaseWaitForRefreshedCopyApplianceBeforeFinalize,
		api.PhaseReleaseCopyApplianceBeforeFinalSnap, api.PhaseWaitForCopyApplianceReleasedBeforeFinalSnap:
		step = Cutover
	case api.PhaseCreateGuestConversionPod, api.PhaseConvertGuest:
		step = ImageConversion
	case api.PhaseCopyDisksVirtV2V:
		step = DiskTransferV2v
	case api.PhaseCreateVM:
		step = VMCreation
	case api.PhaseWaitForGuestReboots:
		step = api.PhaseWaitForGuestReboots
	case api.PhasePreHook, api.PhasePostHook:
		step = status.Phase
	case api.PhaseStorePowerState, api.PhasePowerOffSource, api.PhaseWaitForPowerOff:
		if r.Plan.IsWarm() {
			step = Cutover
		} else {
			step = Initialize
		}
	case api.PhasePreflightInspection:
		step = PreflightInspection
	case api.PhaseWaitForFinalSnapshotRemoval:
		step = WaitForSnapshotConsolidation
	case api.PhaseCreateCopyAppliance, api.PhaseWaitForCopyAppliance:
		step = ApplianceDeployment
	case api.PhaseTeardownCopyAppliance:
		step = ApplianceTeardown
	default:
		step = Unknown
	}
	return
}

func (r *BaseMigrator) warmCopyApplianceItinerary() *libitr.Itinerary {
	return &libitr.Itinerary{
		Name: "WarmCopyAppliance",
		Pipeline: libitr.Pipeline{
			{Name: api.PhaseStarted},
			{Name: api.PhasePreHook, All: HasPreHook},
			{Name: api.PhaseCreateInitialSnapshot},
			{Name: api.PhaseWaitForInitialSnapshot},
			{Name: api.PhaseStoreInitialSnapshotDeltas, All: HasDeltaTracking},
			{Name: api.PhaseCreateCopyAppliance},
			{Name: api.PhaseWaitForCopyAppliance},
			{Name: api.PhasePreflightInspection, All: RunInspection},
			{Name: api.PhaseCreateDataVolumes},
			// Precopy loop start
			{Name: api.PhaseCopyDisks},
			{Name: api.PhaseReleaseCopyAppliance},
			{Name: api.PhaseWaitForCopyApplianceReleased},
			{Name: api.PhaseCopyingPaused},
			{Name: api.PhaseRemovePreviousSnapshot, All: HasDeltaTracking},
			{Name: api.PhaseWaitForPreviousSnapshotRemoval, All: HasDeltaTracking},
			{Name: api.PhaseCreateSnapshot},
			{Name: api.PhaseWaitForSnapshot},
			// The source VM must be writing to the snapshot delta before the appliance opens the base VMDK.
			{Name: api.PhaseRefreshCopyAppliance},
			{Name: api.PhaseWaitForRefreshedCopyAppliance},
			{Name: api.PhaseStoreSnapshotDeltas, All: HasDeltaTracking},
			{Name: api.PhaseAddCheckpoint},
			// Precopy loop end
			{Name: api.PhaseStorePowerState},
			{Name: api.PhasePowerOffSource},
			{Name: api.PhaseWaitForPowerOff},
			// Detach before snapshot remove so the base VMDK is not locked for consolidation.
			{Name: api.PhaseReleaseCopyApplianceBeforeCutover},
			{Name: api.PhaseWaitForCopyApplianceReleasedBeforeCutover},
			{Name: api.PhaseRemovePenultimateSnapshot, All: HasDeltaTracking},
			{Name: api.PhaseWaitForPenultimateSnapshotRemoval, All: HasDeltaTracking},
			{Name: api.PhaseCreateFinalSnapshot},
			{Name: api.PhaseWaitForFinalSnapshot},
			{Name: api.PhaseRefreshCopyApplianceBeforeFinalize},
			{Name: api.PhaseWaitForRefreshedCopyApplianceBeforeFinalize},
			{Name: api.PhaseAddFinalCheckpoint},
			{Name: api.PhaseFinalize},
			{Name: api.PhaseReleaseCopyApplianceBeforeFinalSnap},
			{Name: api.PhaseWaitForCopyApplianceReleasedBeforeFinalSnap},
			{Name: api.PhaseRemoveFinalSnapshot, All: HasDeltaTracking},
			{Name: api.PhaseCreateGuestConversionPod, All: RequiresConversion},
			{Name: api.PhaseConvertGuest, All: RequiresConversion},
			{Name: api.PhaseCreateVM},
			{Name: api.PhaseWaitForGuestReboots, All: WindowsWaitForGuestReboot},
			{Name: api.PhasePostHook, All: HasPostHook},
			{Name: api.PhaseWaitForFinalSnapshotRemoval, All: HasDeltaTracking | WaitForFinalSnapshotConsolidation},
			{Name: api.PhaseTeardownCopyAppliance},
			{Name: api.PhaseCompleted},
		},
	}
}

func (r *BaseMigrator) warmItinerary() *libitr.Itinerary {
	return &libitr.Itinerary{
		Name: "Warm",
		Pipeline: libitr.Pipeline{
			{Name: api.PhaseStarted},
			{Name: api.PhasePreHook, All: HasPreHook},
			{Name: api.PhaseCreateInitialSnapshot},
			{Name: api.PhaseWaitForInitialSnapshot},
			{Name: api.PhaseStoreInitialSnapshotDeltas, All: HasDeltaTracking},
			{Name: api.PhasePreflightInspection, All: RunInspection},
			{Name: api.PhaseCreateDataVolumes},
			// Precopy loop start
			{Name: api.PhaseCopyDisks},
			{Name: api.PhaseCopyingPaused},
			{Name: api.PhaseRemovePreviousSnapshot, All: HasDeltaTracking},
			{Name: api.PhaseWaitForPreviousSnapshotRemoval, All: HasDeltaTracking},
			{Name: api.PhaseCreateSnapshot},
			{Name: api.PhaseWaitForSnapshot},
			{Name: api.PhaseStoreSnapshotDeltas, All: HasDeltaTracking},
			{Name: api.PhaseAddCheckpoint},
			// Precopy loop end
			{Name: api.PhaseStorePowerState},
			{Name: api.PhasePowerOffSource},
			{Name: api.PhaseWaitForPowerOff},
			{Name: api.PhaseRemovePenultimateSnapshot, All: HasDeltaTracking},
			{Name: api.PhaseWaitForPenultimateSnapshotRemoval, All: HasDeltaTracking},
			{Name: api.PhaseCreateFinalSnapshot},
			{Name: api.PhaseWaitForFinalSnapshot},
			{Name: api.PhaseAddFinalCheckpoint},
			{Name: api.PhaseFinalize},
			{Name: api.PhaseRemoveFinalSnapshot, All: HasDeltaTracking},
			{Name: api.PhaseCreateGuestConversionPod, All: RequiresConversion},
			{Name: api.PhaseConvertGuest, All: RequiresConversion},
			{Name: api.PhaseCreateVM},
			{Name: api.PhaseWaitForGuestReboots, All: WindowsWaitForGuestReboot},
			{Name: api.PhasePostHook, All: HasPostHook},
			{Name: api.PhaseWaitForFinalSnapshotRemoval, All: HasDeltaTracking | WaitForFinalSnapshotConsolidation},
			{Name: api.PhaseCompleted},
		},
	}
}

func (r *BaseMigrator) coldItinerary() *libitr.Itinerary {
	return &libitr.Itinerary{
		Name: "",
		Pipeline: libitr.Pipeline{
			{Name: api.PhaseStarted},
			{Name: api.PhasePreHook, All: HasPreHook},
			{Name: api.PhaseStorePowerState},
			{Name: api.PhasePowerOffSource},
			{Name: api.PhaseWaitForPowerOff},
			{Name: api.PhasePreflightInspection, All: RunInspection},
			{Name: api.PhaseCreateCopyAppliance, All: CopyAppliance},
			{Name: api.PhaseWaitForCopyAppliance, All: CopyAppliance},
			{Name: api.PhaseCreateDataVolumes},
			{Name: api.PhaseCopyDisks, All: CDIDiskCopy},
			{Name: api.PhaseAllocateDisks, All: VirtV2vDiskCopy},
			{Name: api.PhaseCreateGuestConversionPod, All: RequiresConversion},
			{Name: api.PhaseConvertGuest, All: RequiresConversion},
			{Name: api.PhaseCopyDisksVirtV2V, All: RequiresConversion | VirtV2vDiskCopy},
			{Name: api.PhaseConvertOpenstackSnapshot, All: OpenstackImageMigration},
			{Name: api.PhaseCreateVM},
			{Name: api.PhaseWaitForGuestReboots, All: WindowsWaitForGuestReboot},
			{Name: api.PhasePostHook, All: HasPostHook},
			{Name: api.PhaseTeardownCopyAppliance, All: CopyAppliance},
			{Name: api.PhaseCompleted},
		},
	}
}

func (r *BaseMigrator) onlyConversionItinerary() *libitr.Itinerary {
	return &libitr.Itinerary{
		Name: "OnlyConversion",
		Pipeline: libitr.Pipeline{
			{Name: api.PhaseStarted},
			{Name: api.PhasePreHook, All: HasPreHook},
			{Name: api.PhaseStorePowerState},
			{Name: api.PhasePowerOffSource},
			{Name: api.PhaseWaitForPowerOff},
			{Name: api.PhaseCreateGuestConversionPod, All: RequiresConversion},
			{Name: api.PhaseConvertGuest, All: RequiresConversion},
			{Name: api.PhaseCreateVM},
			{Name: api.PhaseWaitForGuestReboots, All: WindowsWaitForGuestReboot},
			{Name: api.PhasePostHook, All: HasPostHook},
			{Name: api.PhaseCompleted},
		},
	}
}

// resumeConversionItinerary skips disk copy AND power-off (source was already
// powered off during the original migration's cutover).
func (r *BaseMigrator) resumeConversionItinerary() *libitr.Itinerary {
	return &libitr.Itinerary{
		Name: "ResumeConversion",
		Pipeline: libitr.Pipeline{
			{Name: api.PhaseStarted},
			{Name: api.PhasePreHook, All: HasPreHook},
			{Name: api.PhaseCreateGuestConversionPod, All: RequiresConversion},
			{Name: api.PhaseConvertGuest, All: RequiresConversion},
			{Name: api.PhaseCreateVM},
			{Name: api.PhaseWaitForGuestReboots, All: WindowsWaitForGuestReboot},
			{Name: api.PhasePostHook, All: HasPostHook},
			{Name: api.PhaseCompleted},
		},
	}
}

// NewPredicate builds the shared itinerary predicate (hooks, conversion,
// CDI/v2v-for-transfer, inspection, reboot wait) for vm, so migrators with
// their own itinerary can reuse the shared flag evaluation.
func NewPredicate(context *plancontext.Context, vm *plan.VM) *BasePredicate {
	return &BasePredicate{vm: vm, context: context}
}

// BasePredicate decides which itinerary steps apply to a VM.
type BasePredicate struct {
	vm      *plan.VM
	context *plancontext.Context
	// Cached ShouldUseV2vForTransfer (one destination lookup per pipeline build).
	useV2vForTransfer *bool
	useV2vResolved    bool
	useV2vErr         error
}

// ensureUseV2vForTransfer caches Plan.ShouldUseV2vForTransfer once per predicate.
func (r *BasePredicate) ensureUseV2vForTransfer() (bool, error) {
	if r.useV2vResolved {
		if r.useV2vErr != nil {
			return false, r.useV2vErr
		}
		return *r.useV2vForTransfer, nil
	}
	result, vErr := r.context.Plan.ShouldUseV2vForTransfer(r.vm.Ref)
	r.useV2vResolved = true
	if vErr != nil {
		r.useV2vErr = vErr
		return false, vErr
	}
	r.useV2vForTransfer = &result
	return result, nil
}

// Evaluate returns whether a predicate flag is satisfied for this VM/plan.
func (r *BasePredicate) Evaluate(flag libitr.Flag) (allowed bool, err error) {
	switch flag {
	case HasPreHook:
		_, allowed = r.vm.FindHook(api.PhasePreHook)
	case HasPostHook:
		_, allowed = r.vm.FindHook(api.PhasePostHook)
	case RequiresConversion:
		allowed = r.context.Source.Provider.RequiresConversion() && !r.context.Plan.Spec.SkipGuestConversion
	case CDIDiskCopy:
		var useV2vForTransfer bool
		useV2vForTransfer, err = r.ensureUseV2vForTransfer()
		if err != nil {
			return
		}
		allowed = !useV2vForTransfer
	case VirtV2vDiskCopy:
		var useV2vForTransfer bool
		useV2vForTransfer, err = r.ensureUseV2vForTransfer()
		if err != nil {
			return
		}
		allowed = useV2vForTransfer
	case OpenstackImageMigration:
		allowed = r.context.Plan.IsSourceProviderOpenstack()
	case HasDeltaTracking:
		// Warm incremental copy: vSphere CBT or Hyper-V AVHDX checkpoints.
		allowed = r.context.Plan.IsSourceProviderVSphere() || r.context.Plan.IsSourceProviderHyperV()
	case RunInspection:
		allowed = r.context.Plan.ShouldRunPreflightInspection()
	case WindowsWaitForGuestReboot:
		if !settings.Settings.WindowsWaitForReboot {
			break
		}
		target := r.vm.TargetPowerState
		if target == "" {
			target = r.context.Plan.Spec.TargetPowerState
		}
		if target == plan.TargetPowerStateOff {
			break
		}
		win, _ := IsWindowsFromInventory(r.context.Source.Inventory, r.vm.Ref)
		if !win && !r.context.Plan.IsSourceProviderHyperV() {
			// Hyper-V guestOS may be unknown at pipeline build (KVP needs a
			// running VM). Runtime rechecks IsWindows and skips non-Windows.
			break
		}
		allowed = r.context.Source.Provider.RequiresConversion() && !r.context.Plan.Spec.SkipGuestConversion
	case WaitForFinalSnapshotConsolidation:
		// vSphere-only UI wait. Hyper-V cleanup is PhaseRemoveFinalSnapshot.
		allowed = settings.Settings.WaitForFinalSnapshotConsolidation && r.context.Plan.IsSourceProviderVSphere()
	case CopyAppliance:
		allowed = settings.Settings.EnabledForPlan(r.context.Plan)
	}

	return
}

func (r *BasePredicate) Count() int {
	return 0x200
}
