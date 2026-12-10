package copyappliance

import (
	"context"
	"time"

	"github.com/vmware/govmomi/vim25/types"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/controller/base"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libitr "github.com/kubev2v/forklift/pkg/lib/itinerary"
)

// ExportRunner drives disk release and re-export on an already-deployed appliance.
type ExportRunner struct {
	context *ApplianceContext
}

// wantExport reports whether Spec.AttachDisks should be attached and exporting.
func wantExport(appliance *api.CopyAppliance) bool {
	return len(appliance.Spec.AttachDisks) > 0
}

// PendingExportRequest reports whether a terminal appliance must re-enter the
// export pipeline. DeployCompleted means disks are attached; Released means
// they are not. Spec.AttachDisks is the desired attachment set, so only a
// mismatch is pending. Warm precopy always Release→Export.
func PendingExportRequest(appliance *api.CopyAppliance) bool {
	switch appliance.Status.Phase {
	case api.PhaseDeployCompleted:
		return !wantExport(appliance)
	case api.PhaseReleased:
		return wantExport(appliance)
	default:
		return false
	}
}

// begin seeds the export pipeline from Spec.AttachDisks.
func (r *ExportRunner) begin() (err error) {
	r.context.Appliance.Status.TaskRef = ""
	itinerary := r.itinerary()
	step, err := itinerary.First()
	if err != nil {
		r.context.Appliance.Status.Phase = r.failedPhase()
		return
	}
	r.context.Appliance.Status.Phase = step.Name
	return
}

// Run runs the current export phase once and reports how long to wait before
// the next pass. A finished step sets Status.Phase to its successor; the next
// reconcile picks it up.
func (r *ExportRunner) Run(ctx context.Context) (reQ time.Duration, err error) {
	// Ended() swallows the error and controller-runtime applies no backoff of
	// its own, so a failed pass would otherwise retry against vCenter forever
	// at the error cadence.
	defer func() {
		if err != nil {
			reQ = base.LongReQ
		}
	}()
	// Seed only from a stable phase. WaitForExports is shared with deploy and
	// is not an export phase, so seeding there would restart attach every pass.
	if PendingExportRequest(r.context.Appliance) {
		err = r.begin()
		if err != nil {
			return
		}
	}
	err = r.context.CheckInstance()
	if err != nil {
		return
	}
	reQ, err = r.execute(ctx)
	if err != nil {
		r.context.Appliance.Status.Phase = r.failedPhase()
		r.context.Log.Error(err, "Export phase failed.", "phase", r.context.Appliance.Status.Phase)
	}
	return
}

func (r *ExportRunner) itinerary() *libitr.Itinerary {
	if wantExport(r.context.Appliance) {
		return &libitr.Itinerary{
			Name: "Export",
			Pipeline: libitr.Pipeline{
				{Name: api.PhaseAttachDisks},
				{Name: api.PhaseWaitForAttachDisks},
				{Name: api.PhasePowerOn},
				{Name: api.PhaseWaitForPowerOn},
				{Name: api.PhaseWaitForExports},
				{Name: api.PhaseDeployCompleted},
			},
		}
	}
	return &libitr.Itinerary{
		Name: "Release",
		Pipeline: libitr.Pipeline{
			{Name: api.PhaseShutdownGuest},
			{Name: api.PhaseWaitForShutdown},
			{Name: api.PhaseReleaseDisks},
			{Name: api.PhaseWaitForReleaseDisks},
			{Name: api.PhaseReleased},
		},
	}
}

func (r *ExportRunner) failedPhase() string {
	return api.PhaseDeployFailed
}

func (r *ExportRunner) NextPhase() {
	nextPhase(r.context.Appliance, r.itinerary())
}

// execute performs one export or release step and returns the requeue delay.
func (r *ExportRunner) execute(ctx context.Context) (reQ time.Duration, err error) {
	a := r.context.Appliance
	vm := r.context.VM(a.Status.MoRef)
	switch a.Status.Phase {
	case api.PhaseShutdownGuest:
		state, err := vm.PowerState(ctx)
		if err != nil {
			return 0, liberr.Wrap(err)
		}
		if state != types.VirtualMachinePowerStatePoweredOff {
			err = vm.ShutdownGuest(ctx)
			if err != nil {
				return 0, liberr.Wrap(err)
			}
		}
		r.NextPhase()
	case api.PhaseWaitForShutdown:
		state, err := vm.PowerState(ctx)
		if err != nil {
			return 0, liberr.Wrap(err)
		}
		if state != types.VirtualMachinePowerStatePoweredOff {
			return base.SlowReQ, nil
		}
		r.NextPhase()
	case api.PhaseReleaseDisks:
		task, err := r.context.DetachAttachedDisks(ctx, vm)
		if err != nil {
			return 0, err
		}
		r.context.SetTask(task)
		r.NextPhase()
	case api.PhaseWaitForReleaseDisks:
		done, _, err := r.context.WaitForTask(ctx)
		if err != nil || !done {
			return base.SlowReQ, err
		}
		a.Status.Exports = nil
		r.NextPhase()
		r.setReady(disksReleased)
	case api.PhaseAttachDisks:
		task, err := r.context.AttachDisks(ctx, vm)
		if err != nil {
			return 0, err
		}
		r.context.SetTask(task)
		r.NextPhase()
	case api.PhaseWaitForAttachDisks:
		done, _, err := r.context.WaitForTask(ctx)
		if err != nil || !done {
			return base.SlowReQ, err
		}
		r.NextPhase()
	case api.PhasePowerOn:
		state, err := vm.PowerState(ctx)
		if err != nil {
			return 0, liberr.Wrap(err)
		}
		if state != types.VirtualMachinePowerStatePoweredOn {
			task, err := vm.PowerOn(ctx)
			if err != nil {
				return 0, liberr.Wrap(err)
			}
			r.context.SetTask(task)
		}
		r.NextPhase()
	case api.PhaseWaitForPowerOn:
		done, _, err := r.context.WaitForTask(ctx)
		if err != nil || !done {
			return base.SlowReQ, err
		}
		addresses, err := r.context.GuestAddresses(ctx, vm)
		if err != nil || len(addresses) == 0 {
			return base.LongReQ, err
		}
		previous, _ := a.Address()
		a.Status.Addresses = addresses
		if addresses[0].IP != previous {
			// The NBD server certificate must include the new guest IP.
			a.Status.Phase = api.PhaseSetupAppliance
			return 0, nil
		}
		r.NextPhase()
	case api.PhaseWaitForExports:
		done, waitErr := r.context.WaitForExports(ctx)
		if waitErr != nil {
			err = waitErr
			return
		}
		if done {
			r.NextPhase()
			// Ready must be set on this pass: the reconciler idles on
			// DeployCompleted, so the case below would never run.
			r.setReady(disksExported)
			return
		}
		// Waiting on the guest to enumerate its disks and start an exporter
		// for each, which is tens of seconds. Polling that at the task cadence
		// buys nothing but vCenter logins.
		reQ = base.LongReQ
	case api.PhaseReleased:
		r.setReady(disksReleased)
	case api.PhaseDeployCompleted:
		r.setReady(disksExported)
	default:
		err = liberr.New("unexpected phase for export", "phase", a.Status.Phase)
	}
	return
}

const (
	disksReleased = "Copy appliance disks have been released."
	disksExported = "Copy appliance disk export has succeeded."
)

func (r *ExportRunner) setReady(message string) {
	r.context.Appliance.Status.SetCondition(libcnd.Condition{
		Type:     libcnd.Ready,
		Status:   libcnd.True,
		Category: libcnd.Required,
		Message:  message,
	})
}
