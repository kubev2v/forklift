package plan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	k8serr "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/fields"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	appliancectrl "github.com/kubev2v/forklift/pkg/controller/copyappliance"
	"github.com/kubev2v/forklift/pkg/controller/plan/adapter"
	"github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/plan/migrator"
	planmigrbase "github.com/kubev2v/forklift/pkg/controller/plan/migrator/base"
	"github.com/kubev2v/forklift/pkg/controller/plan/scheduler"
	util "github.com/kubev2v/forklift/pkg/controller/plan/util"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"

	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/settings"
	"github.com/kubev2v/forklift/pkg/virt-v2v/errorreporting"
	batchv1 "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Requeue
const (
	NoReQ   = time.Duration(0)
	PollReQ = time.Second * 3
)

const (
	TransferCompleted  = "Transfer completed."
	PopulatorPodPrefix = "populate-"
	// TODO: ImageConversion and DiskTransferV2v step names remain here
	// until remaining cold/warm migration flow details can be
	// moved into base migrators.
	ImageConversion = "ImageConversion"
	DiskTransferV2v = "DiskTransferV2v"

	// annCookieRefreshedAt records when import credentials were last
	// refreshed for a DataVolume so short-lived download cookies are not
	// rotated on every reconcile while the importer is crash-looping.
	annCookieRefreshedAt = "forklift.konveyor.io/download-cookie-refreshed-at"
)

// Minimum time between download-cookie refreshes for the same DataVolume.
const cookieRefreshCooldown = time.Minute

// StepReasonSnapshotRemovalTimeout is the step Reason when the final
// snapshot removal wait times out. The step completes with a warning.
const StepReasonSnapshotRemovalTimeout = "SnapshotRemovalTimeout"

// Migration.
type Migration struct {
	*plancontext.Context
	// Builder
	builder adapter.Builder
	// Ensurer
	ensurer adapter.Ensurer
	// Ensurer for CopyAppliance CRs.
	copyApplianceEnsurer appliancectrl.Ensurer
	// kubevirt.
	kubevirt KubeVirt
	// Source client.
	provider adapter.Client
	// VirtualMachine CRs.
	vmMap VirtualMachineMap
	// VM scheduler
	scheduler scheduler.Scheduler
	// destination client.
	destinationClient adapter.DestinationClient
	// pvc converter
	converter *adapter.Converter
	// vm migrator
	migrator migrator.Migrator
}

// Type of migration.
func (r *Migration) Type() string {
	return r.Context.Source.Provider.Type().String()
}

// Run the migration.
func (r *Migration) Run() (reQ time.Duration, err error) {
	defer func() {
		if r.provider != nil {
			r.provider.Close()
		}
	}()
	reQ = PollReQ
	err = r.init()
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	err = r.begin()
	if err != nil {
		err = liberr.Wrap(err)
		return
	}

	// begin() may reject the migration early (setting Failed/Canceled
	// without Executing). Return now to prevent end() from overwriting
	// the specific error with a generic status.
	snapshot := r.Plan.Status.Migration.ActiveSnapshot()
	if !snapshot.HasCondition(api.ConditionExecuting) {
		if snapshot.HasAnyCondition(api.ConditionFailed, api.ConditionCanceled) {
			reQ = NoReQ
		}
		return
	}

	r.resolveCanceledRefs()

	for _, vm := range r.runningVMs() {
		err = r.execute(vm)
		if err != nil {
			return
		}
	}
	for {
		var hasNext bool
		var vm *plan.VMStatus
		vm, hasNext, err = r.scheduler.Next()
		if err != nil {
			if errors.As(err, &web.NotFoundError{}) {
				if !r.Source.Provider.Status.HasCondition(libcnd.Ready) {
					r.Log.Info(
						"VM not found in inventory but source provider is not ready, will retry.",
						"vm", vm.String())
					return
				}
				vm.SetCondition(libcnd.Condition{
					Type:     api.ConditionCanceled,
					Status:   libcnd.True,
					Category: api.CategoryAdvisory,
					Reason:   NotFound,
					Message:  "VM was not found in inventory.",
					Durable:  true,
				})
				err = nil
				continue
			}
			return
		}
		if hasNext {
			err = r.execute(vm)
			if err != nil {
				return
			}
		} else {
			r.markSchedulerQueuedVMs()
			break
		}
	}

	completed, err := r.end()
	if completed {
		reQ = NoReQ
	}

	return
}

// Get/Build resources.
func (r *Migration) init() (err error) {
	adapter, err := adapter.New(r.Source.Provider)
	if err != nil {
		return
	}

	r.provider, err = adapter.Client(r.Context)
	if err != nil {
		return
	}
	r.builder, err = adapter.Builder(r.Context)
	if err != nil {
		return
	}
	r.ensurer, err = adapter.Ensurer(r.Context)
	if err != nil {
		return
	}
	r.copyApplianceEnsurer = appliancectrl.Ensurer{Client: r.Client, Log: r.Log}
	r.destinationClient, err = adapter.DestinationClient(r.Context)
	if err != nil {
		return
	}
	r.kubevirt = KubeVirt{
		Context: r.Context,
		Builder: r.builder,
		Ensurer: r.ensurer,
	}
	r.scheduler, err = scheduler.New(r.Context)
	if err != nil {
		return
	}
	r.migrator, err = migrator.New(r.Context)
	if err != nil {
		return
	}

	return
}

// Begin the migration.
func (r *Migration) begin() (err error) {
	snapshot := r.Plan.Status.Migration.ActiveSnapshot()
	if snapshot.HasAnyCondition(api.ConditionExecuting, api.ConditionSucceeded, api.ConditionFailed, api.ConditionCanceled) {
		return
	}

	// Validate resume-conversion prerequisites
	if r.Migration.Spec.ResumeConversion {
		hasResumable := false
		for _, specVM := range r.Plan.Spec.VMs {
			if !util.HasSeparateCopyAndConversion(r.Plan, specVM.Ref) {
				snapshot.SetCondition(libcnd.Condition{
					Type:     api.ConditionFailed,
					Status:   True,
					Category: api.CategoryCritical,
					Message: fmt.Sprintf(
						"Resume conversion is not supported for VM %q: disk copy and conversion are not separate phases.",
						specVM.ID),
					Durable: true,
				})
				return
			}
			if status, found := r.Plan.Status.Migration.FindVM(specVM.Ref); found &&
				status.DisksCopied && status.HasCondition(api.ConditionFailed) {
				hasResumable = true
			}
		}
		if !hasResumable {
			snapshot.SetCondition(libcnd.Condition{
				Type:     api.ConditionFailed,
				Status:   True,
				Category: api.CategoryCritical,
				Message:  "Resume conversion requires VMs with completed disk copy (DisksCopied=true).",
				Durable:  true,
			})
			return
		}
		r.Log.Info("Resume-conversion mode: skipping disk copy, running conversion only.")
	}

	r.Plan.Status.Migration.MarkReset()
	r.Plan.Status.Migration.MarkStarted()
	snapshot.SetCondition(
		libcnd.Condition{
			Type:     api.ConditionExecuting,
			Status:   True,
			Category: api.CategoryAdvisory,
			Message:  "The plan is EXECUTING.",
			Durable:  true,
		})
	err = r.kubevirt.EnsureNamespace()
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	err = r.kubevirt.EnsureExtraV2vConfConfigMap()
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	err = r.kubevirt.EnsureCustomizationScriptsConfigMap()
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	//
	// Delete
	kept := []*plan.VMStatus{}
	for _, status := range r.Plan.Status.Migration.VMs {

		// resolve the VM ref
		_, err = r.Source.Inventory.VM(&status.Ref)
		if err != nil {
			err = liberr.Wrap(err)
			return
		}

		if _, found := r.Plan.Spec.FindVM(status.Ref); found {
			kept = append(kept, status)
		}
	}
	r.Plan.Status.Migration.VMs = kept
	//
	// Add/Update.
	list := []*plan.VMStatus{}
	for _, vm := range r.Plan.Spec.VMs {
		status := r.migrator.Status(vm)
		if status.Phase != api.PhaseCompleted || status.HasAnyCondition(api.ConditionCanceled, api.ConditionFailed) {
			// For resume-conversion, only reset VMs that actually have their disks copied.
			// VMs that failed before disk copy completed cannot be resumed — exclude them
			// from this migration's VM list so stale failures don't cause end() to
			// mark the overall migration as failed.
			if r.IsResumeConversion() && !status.DisksCopied {
				log.Info(
					"Skipping VM without completed disk copy in resume-conversion.",
					"vm",
					vm.String())
				continue
			}
			pipeline, pErr := r.migrator.Pipeline(vm)
			if pErr != nil {
				err = liberr.Wrap(pErr)
				return
			}
			r.migrator.Reset(status, pipeline)
			log.Info(
				"Pipeline reset.",
				"vm",
				vm.String())
		} else {
			log.Info(
				"Pipeline preserved.",
				"vm",
				vm.String())
		}
		list = append(list, status)
	}

	r.Plan.Status.Migration.VMs = list

	err = r.migrator.Begin()
	if err != nil {
		err = liberr.Wrap(err)
		return
	}

	r.Log.Info("Migration [STARTED]")

	return
}

// Archive the plan.
// Best effort to remove any retained migration resources.
func (r *Migration) Archive() {
	defer func() {
		if r.provider != nil {
			r.provider.Close()
		}
	}()
	if err := r.init(); err != nil {
		r.Log.Error(err, "Archive initialization failed.")
		return
	}

	switch r.Plan.Provider.Source.Type() {
	case api.Ova, api.HyperV:
		r.Log.Info("Deleting provider storage PVCs and PVs.", "provider", r.Plan.Provider.Source.Type())
		if err := r.deleteProviderStorage(); err != nil {
			r.Log.Error(err, "Failed to clean up the PVC and PV for the provider storage")
		}
		if err := r.deleteSMBCSISecrets(); err != nil {
			r.Log.Error(err, "Failed to clean up SMB CSI credential secrets")
		}
	case api.VSphere:
		r.Log.Info("Deleting validate-VDDK job(s).")
		if err := r.deleteValidateVddkJob(); err != nil {
			r.Log.Error(err, "Failed to clean up validate-VDDK job(s)")
		}
		r.Log.Info("Deleting VDDK config map.")
		if err := r.deleteConfigMap(); err != nil {
			r.Log.Error(err, "Failed to clean up vddk configmap")
		}
	}

	r.kubevirt.CleanupCopiedConfigMaps()

	for _, vm := range r.Plan.Status.Migration.VMs {
		dontFailOnError := func(err error) bool {
			if err != nil {
				r.Log.Error(liberr.Wrap(err),
					"Couldn't clean up VM while archiving plan.",
					"vm",
					vm.String())
			}
			return false
		}
		_ = r.cleanup(vm, dontFailOnError, true)
		if err := r.kubevirt.DeleteHookJobs(vm); err != nil {
			r.Log.Error(liberr.Wrap(err),
				"Couldn't delete hook jobs while archiving plan.",
				"vm",
				vm.String())
		}
		r.migrator.Complete(vm)
	}
}

func (r *Migration) SetPopulatorDataSourceLabels() {
	defer func() {
		if r.provider != nil {
			r.provider.Close()
		}
	}()
	err := r.init()
	if err != nil {
		r.Log.Error(err, "Setting Populator Data Source labels failed.")
		return
	}

	for _, vm := range r.Plan.Status.Migration.VMs {
		pvcs, err := r.kubevirt.getPVCs(vm.Ref)
		if err != nil {
			r.Log.Error(err,
				"Couldn't get VM's PVCs.",
				"vm",
				vm.String())
		}
		err = r.builder.SetPopulatorDataSourceLabels(vm.Ref, pvcs)
		if err != nil {
			r.Log.Error(err, "Couldn't set the labels.", "vm", vm.String())
		}
		migrationID := string(r.Plan.Status.Migration.ActiveSnapshot().Migration.UID)
		// populator pods
		r.setPopulatorPodsWithLabels(vm, migrationID)
	}
}

// Cancel the migration.
// Delete resources associated with VMs that have been marked canceled.
func (r *Migration) Cancel() error {
	defer func() {
		if r.provider != nil {
			r.provider.Close()
		}
	}()
	if err := r.init(); err != nil {
		return liberr.Wrap(err)
	}

	for _, vm := range r.Plan.Status.Migration.VMs {
		if vm.HasCondition(api.ConditionCanceled) && !vm.MarkedCompleted() {
			dontFailOnError := func(err error) bool {
				if err != nil {
					r.Log.Error(liberr.Wrap(err),
						"Couldn't clean up after canceled VM migration.",
						"vm",
						vm.String())
				}
				return false
			}
			// Stop the warm-copy pod before cleanup removes snapshots/PVCs.
			if err := r.kubevirt.DeleteHyperVWarmCopyPod(vm); err != nil {
				r.Log.Error(err, "Couldn't delete the warm copy pod.", "vm", vm.String())
			}
			_ = r.cleanup(vm, dontFailOnError, true)
			if vm.RestorePowerState == plan.VMPowerStateOn {
				if err := r.provider.PowerOn(vm.Ref); err != nil {
					r.Log.Error(err,
						"Couldn't restore the power state of the source VM.",
						"vm",
						vm.String())
				}
			}
			r.migrator.Complete(vm)
			vm.MarkCompleted()
			markStartedStepsCompleted(vm)
		}
	}

	return nil
}

// NextPhase transitions the VM to the next migration phase.
// If this was the last phase in the current pipeline step, the pipeline step
// is marked complete.
func (r *Migration) NextPhase(vm *plan.VMStatus) {
	migrator.NextPhase(r.migrator, vm)
}

func markStartedStepsCompleted(vm *plan.VMStatus) {
	for _, step := range vm.Pipeline {
		if step.MarkedStarted() {
			step.MarkCompleted()
		}
	}
}

// Delete left over migration resources associated with a VM.
func (r *Migration) cleanup(vm *plan.VMStatus, failOnErr func(error) bool, forceDeleteGuestConversionPod bool) error {
	r.Log.Info("Starting cleanup of migration resources.", "vm", vm.String())

	// If the migration fails, DeleteVmOnFailMigration is enabled and the disks were NOT fully copied, clean up the VM.
	// When DeleteVmOnFailMigration is disabled, VM resources are preserved on failure.
	// During archive/cancel (forceDeleteGuestConversionPod=true), allow deletion even when
	// DisksCopied is set — there's no opportunity to resume from those contexts.
	if !vm.HasCondition(api.ConditionSucceeded) && (r.Plan.Spec.DeleteVmOnFailMigration || vm.DeleteVmOnFailMigration) &&
		r.Plan.Spec.Type != api.MigrationOnlyConversion && (!vm.DisksCopied || forceDeleteGuestConversionPod) {
		r.Log.Info("Deleting VM (failed migration with deleteVmOnFailMigration enabled).", "vm", vm.String())
		if err := r.kubevirt.DeleteVM(vm); failOnErr(err) {
			return err
		}
		r.Log.Info("Deleting populated PVCs.", "vm", vm.String())
		if err := r.kubevirt.DeletePopulatedPVCs(vm); failOnErr(err) {
			return err
		}
		r.Log.Info("Deleting DataVolumes.", "vm", vm.String())
		if err := r.kubevirt.DeleteDataVolumes(vm); failOnErr(err) {
			return err
		}
	}

	r.Log.Info("Deleting copy appliance.", "vm", vm.String())
	if err := r.deleteCopyAppliance(vm); failOnErr(err) {
		return err
	}
	r.Log.Info("Deleting importer pods.", "vm", vm.String())
	if err := r.deleteImporterPods(vm); failOnErr(err) {
		return err
	}
	r.Log.Info("Deleting PVC consumer pod.", "vm", vm.String())
	if err := r.kubevirt.DeletePVCConsumerPod(vm); failOnErr(err) {
		return err
	}
	if r.Plan.Spec.DeleteGuestConversionPod || forceDeleteGuestConversionPod {
		r.Log.Info("Deleting guest conversion pod.", "vm", vm.String())
		if err := r.kubevirt.DeleteGuestConversionPod(vm); failOnErr(err) {
			return err
		}
	}
	if settings.Settings.UseConversionCR {
		r.Log.Info("Deleting deep inspection conversion CR.", "vm", vm.String())
		if diConv, diErr := r.kubevirt.GetDeepInspectionConversion(vm); diErr != nil {
			if failOnErr(diErr) {
				return diErr
			}
		} else if diConv != nil {
			if err := r.kubevirt.DeleteConversion(diConv); failOnErr(err) {
				return err
			}
		}
		r.Log.Info("Deleting deep inspection pods.", "vm", vm.String())
		if err := r.kubevirt.DeleteDeepInspectionPods(vm); failOnErr(err) {
			return err
		}
		if r.Plan.Spec.DeleteGuestConversionPod || forceDeleteGuestConversionPod {
			r.Log.Info("Deleting guest conversion CR.", "vm", vm.String())
			if gConv, gErr := r.kubevirt.GetGuestConversion(vm); gErr != nil {
				if failOnErr(gErr) {
					return gErr
				}
			} else if gConv != nil {
				if err := r.kubevirt.DeleteConversion(gConv); failOnErr(err) {
					return err
				}
			}
		}
	}
	r.Log.Info("Deleting preflight inspection pod.", "vm", vm.String())
	if err := r.kubevirt.DeletePreflightInspectionPod(vm); failOnErr(err) {
		return err
	}
	r.Log.Info("Deleting secrets.", "vm", vm.String())
	if err := r.kubevirt.DeleteSecret(vm); failOnErr(err) {
		return err
	}
	r.Log.Info("Deleting config maps.", "vm", vm.String())
	if err := r.kubevirt.DeleteConfigMap(vm); failOnErr(err) {
		return err
	}
	if err := r.kubevirt.DeleteWaitForRebootPod(vm); failOnErr(err) {
		return err
	}
	if r.Plan.Provider.Destination.IsHost() {
		r.Log.Info("Deleting populator data source.", "vm", vm.String())
		if err := r.destinationClient.DeletePopulatorDataSource(vm); failOnErr(err) {
			return err
		}
	}
	r.Log.Info("Deleting populator pods.", "vm", vm.String())
	if err := r.kubevirt.DeletePopulatorPods(vm); failOnErr(err) {
		return err
	}
	r.Log.Info("Deleting migration jobs.", "vm", vm.String())
	if err := r.kubevirt.DeleteJobs(vm); failOnErr(err) {
		return err
	}

	if !r.IsResumeConversion() {
		r.removeLastWarmSnapshot(vm)
	}

	r.Log.Info("Cleanup of migration resources completed.", "vm", vm.String())
	return nil
}

// ensureStaleObjectDeleted checks whether a stale object is terminating and
// either waits (returns done=false) or force-deletes it after the timeout.
// If the object has no DeletionTimestamp, it issues a normal delete via deleteFn.
// When forceDeleteDirect is true and the timeout has elapsed, a zero-grace-period
// client delete is issued (used for pods). Otherwise deleteFn is called on timeout
// as well (used for Conversion CRs where DeleteConversion performs full teardown).
// Always returns done=false after issuing a delete — the caller should requeue
// and will observe done=true on the next reconciliation when no objects remain.
func (r *Migration) ensureStaleObjectDeleted(obj client.Object, vm *plan.VMStatus, kind string, deleteFn func() error, forceDeleteDirect bool) (done bool, err error) {
	if obj.GetDeletionTimestamp() != nil {
		timeout := time.Duration(settings.Settings.StaleConversionTimeout) * time.Second
		if time.Since(obj.GetDeletionTimestamp().Time) < timeout {
			r.Log.Info("Stale object still terminating, will requeue.",
				"kind", kind, "name", obj.GetName(), "namespace", obj.GetNamespace(), "vm", vm.String())
			return false, nil
		}
		r.Log.Info("Stale object stuck terminating, force-deleting.",
			"kind", kind, "name", obj.GetName(), "namespace", obj.GetNamespace(), "vm", vm.String(),
			"terminatingSince", obj.GetDeletionTimestamp().Time)
		var delErr error
		if forceDeleteDirect {
			grace := int64(0)
			delErr = r.Destination.Delete(context.TODO(), obj, &client.DeleteOptions{GracePeriodSeconds: &grace})
		} else {
			delErr = deleteFn()
		}
		if delErr != nil {
			if k8serr.IsNotFound(delErr) {
				return false, nil
			}
			return false, delErr
		}
		return false, nil
	}
	if delErr := deleteFn(); delErr != nil {
		return false, delErr
	}
	return false, nil
}

// deleteStaleConversionWorkloads requests deletion of guest-conversion pods
// and CRs left over from a prior failed migration. Returns done=true when
// no stale objects remain (safe to proceed), or done=false when objects are
// still terminating (caller should requeue and retry). If an object has been
// terminating longer than staleTerminationTimeout, it is force-deleted.
func (r *Migration) deleteStaleConversionWorkloads(vm *plan.VMStatus) (done bool, err error) {
	r.Log.Info("Checking for stale conversion workloads.", "vm", vm.String())

	stalePod, err := r.kubevirt.GetConversionPod(vm.Ref, VirtV2vConversionPod, true)
	if err != nil {
		return false, err
	}
	if stalePod != nil {
		return r.ensureStaleObjectDeleted(stalePod, vm, "pod", func() error {
			return r.kubevirt.DeleteObject(stalePod, vm, "Deleted stale conversion pod.", "pod")
		}, true)
	}

	if settings.Settings.UseConversionCR {
		gConv, gErr := r.kubevirt.GetGuestConversion(vm)
		if gErr != nil {
			return false, gErr
		}
		if gConv != nil {
			return r.ensureStaleObjectDeleted(gConv, vm, "conversion", func() error {
				return r.kubevirt.DeleteConversion(gConv)
			}, false)
		}
	}

	return true, nil
}

func (r *Migration) removeLastWarmSnapshot(vm *plan.VMStatus) {
	if vm.Warm == nil {
		return
	}
	n := len(vm.Warm.Precopies)
	if n < 1 {
		return
	}
	for _, step := range vm.Pipeline {
		// The final wait gave up on removal. The timeout warning told the
		// operator to remove the snapshot manually. Do not remove it again.
		if step.Name == planmigrbase.WaitForSnapshotConsolidation && step.Reason == StepReasonSnapshotRemovalTimeout {
			r.Log.Info("Skipping warm snapshot cleanup, the final removal wait timed out.",
				"vm", vm.String())
			return
		}
	}
	snapshot := vm.Warm.Precopies[n-1].Snapshot
	r.Log.Info("Removing warm migration snapshot.", "vm", vm.String(), "snapshot", snapshot)
	if _, err := r.provider.RemoveSnapshot(vm.Ref, snapshot, r.kubevirt.loadHosts); err != nil {
		r.Log.Error(
			err,
			"Failed to clean up warm migration snapshots.",
			"vm", vm)
	}
}

func (r *Migration) deleteImporterPods(vm *plan.VMStatus) (err error) {
	if r.vmMap == nil {
		r.vmMap, err = r.kubevirt.VirtualMachineMap()
		if err != nil {
			return
		}
	}
	pvcs, err := r.kubevirt.getPVCs(vm.Ref)
	if err != nil {
		return
	}
	for _, pvc := range pvcs {
		err = r.kubevirt.DeleteImporterPods(pvc)
		if err != nil {
			return
		}
	}
	return
}

// deleteProviderStorage deletes PVCs and PVs used for provider storage (OVA NFS or HyperV SMB).
// This does NOT delete VM disk PVCs - only the provider server storage resources.
func (r *Migration) deleteProviderStorage() (err error) {
	providerType := r.Plan.Provider.Source.Type()

	// Delete PVCs based on provider type
	var getPVCsFunc func(client.Client, string, string) (*core.PersistentVolumeClaimList, bool, error)
	switch providerType {
	case api.Ova:
		getPVCsFunc = GetOvaPvcListNfs
	case api.HyperV:
		getPVCsFunc = GetHyperVPvcListSmb
	default:
		// No provider storage to clean up
		return
	}

	// Delete provider storage PVCs
	err = r.deleteProviderPVCs(getPVCsFunc, string(providerType))
	if err != nil {
		return
	}

	// Delete PVs (both OVA and HyperV use explicit static PVs)
	// OVA uses NFS, HyperV uses SMB CSI driver with static PVs
	var getPVsFunc func(client.Client, string) (*core.PersistentVolumeList, bool, error)
	switch providerType {
	case api.Ova:
		getPVsFunc = GetOvaPvListNfs
	case api.HyperV:
		getPVsFunc = GetHyperVPvListSmb
	default:
		return
	}

	return r.deleteProviderPVs(getPVsFunc, string(providerType))
}

// deleteSMBCSISecrets deletes the SMB CSI credential secrets that were copied
// to the destination cluster for HyperV SMB CSI PVs.
func (r *Migration) deleteSMBCSISecrets() error {
	if r.Plan.Provider.Source.Type() != api.HyperV {
		return nil
	}
	matchLabels := map[string]string{
		"plan":   string(r.Plan.UID),
		"hyperv": "smb-csi-secret",
	}
	list := &core.SecretList{}
	if err := r.Destination.List(context.TODO(), list,
		&client.ListOptions{
			LabelSelector: labels.SelectorFromSet(matchLabels),
			Namespace:     r.Plan.Spec.TargetNamespace,
		},
	); err != nil {
		return liberr.Wrap(err)
	}
	for i := range list.Items {
		s := &list.Items[i]
		if err := r.Destination.Delete(context.TODO(), s); err != nil && !k8serr.IsNotFound(err) {
			return liberr.Wrap(err)
		}
		r.Log.V(1).Info("SMB CSI secret deleted.", "secret", path.Join(s.Namespace, s.Name))
	}
	return nil
}

// deleteProviderPVs is a helper function that gets and deletes PVs for a provider type.
func (r *Migration) deleteProviderPVs(getPVs func(client.Client, string) (*core.PersistentVolumeList, bool, error), pvType string) error {
	pvList, _, err := getPVs(r.Destination.Client, string(r.Plan.UID))
	if err != nil {
		r.Log.Error(err, "Failed to get "+pvType+" PVs")
		return err
	}

	for _, pv := range pvList.Items {
		err := r.Destination.Delete(context.TODO(), &pv)
		if err != nil {
			r.Log.Error(err, "Failed to delete "+pvType+" PV", "pv", pv.Name)
			return err
		}
	}
	return nil
}

// deleteProviderPVCs is a helper function that gets and deletes PVCs for a provider type.
func (r *Migration) deleteProviderPVCs(getPVCs func(client.Client, string, string) (*core.PersistentVolumeClaimList, bool, error), pvcType string) error {
	pvcList, _, err := getPVCs(r.Destination.Client, string(r.Plan.UID), r.Plan.Spec.TargetNamespace)
	if err != nil {
		r.Log.Error(err, "Failed to get "+pvcType+" PVCs")
		return err
	}

	for _, pvc := range pvcList.Items {
		err := r.Destination.Delete(context.TODO(), &pvc)
		if err != nil {
			r.Log.Error(err, "Failed to delete "+pvcType+" PVC", "pvc", pvc.Name)
			return err
		}
	}
	return nil
}

func (r *Migration) deleteConfigMap() (err error) {
	selector := labels.SelectorFromSet(map[string]string{
		kPlan: string(r.Plan.UID),
		kUse:  VddkConf,
	})
	list := &core.ConfigMapList{}
	err = r.Destination.List(
		context.TODO(),
		list,
		&client.ListOptions{
			LabelSelector: selector,
			Namespace:     r.Plan.Spec.TargetNamespace,
		},
	)
	if err != nil {
		return
	}
	for _, configmap := range list.Items {
		background := meta.DeletePropagationBackground
		opts := &client.DeleteOptions{PropagationPolicy: &background}
		err = r.Destination.Delete(context.TODO(), &configmap, opts)
		if err != nil {
			r.Log.Error(err, "Failed to delete vddk-config", "configmap", configmap)
		} else {
			r.Log.Info("ConfigMap vddk-config deleted", "configmap", configmap.Name)
		}
	}
	return
}

func (r *Migration) deleteValidateVddkJob() (err error) {
	selector := labels.SelectorFromSet(map[string]string{"plan": string(r.Plan.UID)})
	jobs := &batchv1.JobList{}
	err = r.Destination.List(
		context.TODO(),
		jobs,
		&client.ListOptions{
			LabelSelector: selector,
			Namespace:     r.Plan.Spec.TargetNamespace,
		},
	)
	if err != nil {
		return
	}
	for _, job := range jobs.Items {
		background := meta.DeletePropagationBackground
		opts := &client.DeleteOptions{PropagationPolicy: &background}
		err = r.Destination.Delete(context.TODO(), &job, opts)
		if err != nil {
			r.Log.Error(err, "Failed to delete validate-vddk job", "job", job)
		}
	}
	return
}

// Best effort attempt to resolve canceled refs.
func (r *Migration) resolveCanceledRefs() {
	for i := range r.Migration.Spec.Cancel {
		// resolve the VM ref in place
		ref := &r.Migration.Spec.Cancel[i]
		_, _ = r.Source.Inventory.VM(ref)
	}
}

func (r *Migration) runningVMs() (vms []*plan.VMStatus) {
	vms = make([]*plan.VMStatus, 0)
	for i := range r.Plan.Status.Migration.VMs {
		vm := r.Plan.Status.Migration.VMs[i]
		if vm.Running() {
			vms = append(vms, vm)
		}
	}
	return
}

// Steps a VM through the migration itinerary
// and updates its status.
func (r *Migration) execute(vm *plan.VMStatus) (err error) {
	vm.DeleteCondition(api.ConditionPending)
	// check whether the VM has been canceled by the user
	if r.Migration.Spec.Canceled(vm.Ref) {
		vm.SetCondition(
			libcnd.Condition{
				Type:     api.ConditionCanceled,
				Status:   True,
				Category: api.CategoryAdvisory,
				Reason:   UserRequested,
				Message:  "The migration has been canceled.",
				Durable:  true,
			})
		vm.Phase = api.PhaseCompleted
		r.Log.Info(
			"Migration [CANCELED]",
			"vm",
			vm.String())
		return
	}

	r.Log.Info(
		"Migration [RUN]",
		"vm",
		vm.String(),
		"phase",
		vm.Phase)
	r.Log.V(2).Info(
		"Migrating VM (definition).",
		"vm",
		vm)

	// delegate to a provider-specific implementation of a phase
	// if one exists, otherwise run through the default implementation.
	ok, err := r.migrator.ExecutePhase(vm)
	if ok {
		r.Log.Info("Delegated phase implementation to migrator.", "vm", vm.String(), "phase", vm.Phase)
		if err != nil {
			r.Log.Error(err, "Delegated execution error.", "vm", vm.String(), "phase", vm.Phase)
			return
		}
	} else {
		switch vm.Phase {
		case api.PhaseStarted:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			vm.MarkStarted()
			step.MarkStarted()
			step.Phase = api.StepRunning
			// Resume-conversion passes forceCleanup=false to preserve copied PVCs/DVs,
			// but we must still remove stale conversion pods/CRs from the prior
			// failed migration so the new workload can mount the reused disks.
			forceCleanup := !r.IsResumeConversion()
			err = r.cleanup(vm, func(err error) bool { return err != nil }, forceCleanup)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			if r.IsResumeConversion() {
				var staleGone bool
				staleGone, err = r.deleteStaleConversionWorkloads(vm)
				if err != nil {
					step.AddError(err.Error())
					err = nil
					break
				}
				if !staleGone {
					r.Log.Info("Stale conversion workloads still terminating, requeuing.",
						"vm", vm.String())
					return
				}
				if err = r.kubevirt.ValidateResumePVCs(vm.Ref); err != nil {
					step.AddError(fmt.Sprintf("Resume-conversion PVC validation failed: %v", err))
					err = nil
					break
				}
			}

			// Check if user provided explicit a target virtual machine name
			if vm.TargetName != "" {
				vm.NewName = vm.TargetName

				// Check if the new VM name meets DNS1123 protocol requirements
				if errs := k8svalidation.IsDNS1123Subdomain(vm.NewName); len(errs) > 0 {
					err = fmt.Errorf("VM name '%s' does not meet DNS1123 protocol requirements", vm.NewName)
					r.Log.Error(err, "Failed to update the VM name to targetName.")
					return
				}

				// Verify target VM name uniqueness in the destination namespace.
				// Return error if name exists since we do not want to mutate explicit name assignments.
				// Template plans create a VMTemplate, not a VM, so a same-named VM does not conflict.
				if r.Plan.Spec.Type != api.MigrationTemplate {
					nameExist, errName := r.kubevirt.checkIfVmNameExistsInNamespace(vm.NewName, r.Plan.Spec.TargetNamespace)
					if errName != nil {
						err = liberr.Wrap(errName)
						return
					}
					if nameExist {
						err = fmt.Errorf("VM name '%s' already exists in the target namespace '%s'", vm.NewName, r.Plan.Spec.TargetNamespace)
						r.Log.Error(err, "Failed to update the VM name to targetName.")
						return
					}
				}
			} else {
				// Check if the VM name meets DNS1123 protocol requirements
				if errs := k8svalidation.IsDNS1123Subdomain(vm.Name); len(errs) > 0 {
					vm.NewName, err = r.kubevirt.changeVmNameDNS1123(vm.Name, r.Plan.Spec.TargetNamespace)
					if err != nil {
						r.Log.Error(err, "Failed to update the VM name to meet DNS1123 protocol requirements.")
						return
					}
				}
			}

			// Validate CustomizationScripts ConfigMap if specified
			if r.Plan.Spec.CustomizationScripts != nil {
				configMapName := r.Plan.Spec.CustomizationScripts.Name
				configMapNamespace := r.Plan.Spec.CustomizationScripts.Namespace
				if configMapNamespace == "" {
					configMapNamespace = r.Plan.Namespace
				}

				configMap := &core.ConfigMap{}
				err = r.Get(
					context.TODO(),
					client.ObjectKey{
						Namespace: configMapNamespace,
						Name:      configMapName,
					},
					configMap,
				)
				if err != nil {
					if k8serr.IsNotFound(err) {
						errMsg := fmt.Errorf("CustomizationScripts ConfigMap '%s' not found in namespace '%s'",
							configMapName, configMapNamespace)
						r.Log.Error(errMsg, "Failed to find customization scripts ConfigMap")
						step.AddError(errMsg.Error())
						err = nil
						break
					}
					step.AddError(err.Error())
					err = nil
					break
				}
			}

			r.NextPhase(vm)
		case api.PhasePreHook, api.PhasePostHook:
			runner := HookRunner{Context: r.Context}
			err = runner.Run(vm)
			if err != nil {
				return
			}
			if step, found := vm.FindStep(r.migrator.Step(vm)); found {
				step.Phase = api.StepRunning
				if step.MarkedCompleted() && step.Error == nil {
					r.NextPhase(vm)
				}
			} else {
				vm.Phase = api.PhaseCompleted
			}
		case api.PhaseCreateCopyAppliance:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			step.MarkStarted()
			step.Phase = api.StepRunning
			err = r.ensureCopyAppliance(vm)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			r.NextPhase(vm)
		case api.PhaseWaitForCopyAppliance, api.PhaseWaitForRefreshedCopyAppliance,
			api.PhaseWaitForRefreshedCopyApplianceBeforeFinalize:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			step.MarkStarted()
			step.Phase = api.StepRunning
			var applianceReady bool
			applianceReady, err = r.waitForCopyAppliance(vm)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			if !applianceReady {
				return
			}
			err = r.kubevirt.EnsureNbdConnections(vm)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			if vm.Phase == api.PhaseWaitForCopyAppliance {
				step.MarkCompleted()
			}
			r.NextPhase(vm)
		case api.PhaseReleaseCopyAppliance, api.PhaseReleaseCopyApplianceBeforeCutover,
			api.PhaseReleaseCopyApplianceBeforeFinalSnap:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			err = r.releaseCopyApplianceDisks(vm)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			r.NextPhase(vm)
		case api.PhaseWaitForCopyApplianceReleased, api.PhaseWaitForCopyApplianceReleasedBeforeCutover,
			api.PhaseWaitForCopyApplianceReleasedBeforeFinalSnap:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			var released bool
			released, err = r.waitForCopyApplianceReleased(vm)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			if !released {
				return
			}
			r.NextPhase(vm)
		case api.PhaseRefreshCopyAppliance, api.PhaseRefreshCopyApplianceBeforeFinalize:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			err = r.refreshCopyApplianceDisks(vm)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			r.NextPhase(vm)
		case api.PhaseTeardownCopyAppliance:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			step.MarkStarted()
			step.Phase = api.StepRunning
			var teardownDone bool
			teardownDone, err = r.teardownCopyAppliance(vm)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			if !teardownDone {
				return
			}
			step.MarkCompleted()
			r.NextPhase(vm)
		case api.PhaseCreateDataVolumes:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}

			var ready bool
			ready, err = r.provider.PreTransferActions(vm.Ref)
			if err != nil {
				if !errors.As(err, &web.ProviderNotReadyError{}) {
					step.AddError(err.Error())
					err = nil
					break
				} else {
					return
				}
			}

			if !ready {
				r.Log.Info("PreTransferActions hook isn't ready yet")
				return
			}

			csiPVCs, csiErr := r.kubevirt.CsiImportPVCs(vm)
			if csiErr != nil {
				if !errors.As(csiErr, &web.ProviderNotReadyError{}) {
					r.Log.Error(csiErr, "error building CSI import PVCs", "vm", vm.Name)
					step.AddError(csiErr.Error())
					err = nil
					break
				} else {
					err = csiErr
					return
				}
			}
			var resolvedCsiPVCs []*core.PersistentVolumeClaim
			if len(csiPVCs) > 0 {
				if csiErr = r.ensurer.PersistentVolumeClaims(vm, csiPVCs); csiErr != nil {
					if !errors.As(csiErr, &web.ProviderNotReadyError{}) {
						step.AddError(csiErr.Error())
						err = nil
						break
					} else {
						err = csiErr
						return
					}
				}
				var migrationPVCs []*core.PersistentVolumeClaim
				if migrationPVCs, csiErr = r.kubevirt.getPVCs(vm.Ref); csiErr != nil {
					if !errors.As(csiErr, &web.ProviderNotReadyError{}) {
						step.AddError(csiErr.Error())
						err = nil
						break
					} else {
						err = csiErr
						return
					}
				}
				resolvedCsiPVCs = resolveCsiPVCs(csiPVCs, migrationPVCs)
			}

			var populatorPVCs []*core.PersistentVolumeClaim
			if r.builder.SupportsVolumePopulators() {
				if populatorPVCs, err = r.kubevirt.PopulatorVolumes(vm.Ref); err != nil {
					if !errors.As(err, &web.ProviderNotReadyError{}) {
						r.Log.Error(err, "error creating volumes", "vm", vm.Name)
						step.AddError(err.Error())
						err = nil
						break
					} else {
						return
					}
				}
			}

			bindPVCs := append(populatorPVCs, resolvedCsiPVCs...)
			if len(bindPVCs) > 0 {
				err = r.kubevirt.EnsurePVCInitPod(vm, bindPVCs)
				if err != nil {
					if !errors.As(err, &web.ProviderNotReadyError{}) {
						step.AddError(err.Error())
						err = nil
						break
					} else {
						return
					}
				}
			}
			// Create DataVolumes unless this is a cold migration using storage offload
			if r.Plan.IsWarm() || !r.builder.SupportsVolumePopulators() {
				var dataVolumes []cdi.DataVolume
				dataVolumes, err = r.kubevirt.DataVolumes(vm)
				if err != nil {
					if !errors.As(err, &web.ProviderNotReadyError{}) {
						r.Log.Error(err, "error creating volumes", "vm", vm.Name)
						step.AddError(err.Error())
						err = nil
						break
					} else {
						return
					}
				}
				if vm.Warm != nil {
					err = r.provider.SetCheckpoints(vm.Ref, vm.Warm.Precopies, dataVolumes, false, r.kubevirt.loadHosts)
					if err != nil {
						step.AddError(err.Error())
						err = nil
						break
					}
				}
				err = r.kubevirt.EnsureDataVolumes(vm, dataVolumes)
				if err != nil {
					if !errors.As(err, &web.ProviderNotReadyError{}) {
						step.AddError(err.Error())
						err = nil
						break
					} else {
						return
					}
				}
			}

			// Wait for the DataVolume to adopt the PVC before proceeding
			if r.builder.SupportsVolumePopulators() && r.Plan.IsWarm() {
				var pvcs []*core.PersistentVolumeClaim
				pvcs, err = r.kubevirt.getPVCs(vm.Ref)
				if err != nil {
					r.Log.Error(err, "error getting PVCs on VM", "vm", vm.Name)
					return
				}
				for _, pvc := range pvcs {
					owners := pvc.GetOwnerReferences()
					if len(owners) < 1 {
						r.Log.Info("no owners listed on PVC yet", "pvc", pvc.Name)
						return
					}
					for _, owner := range owners {
						if owner.Kind != "DataVolume" {
							continue
						}
						dataVolume := &cdi.DataVolume{}
						err = r.Destination.Get(
							context.TODO(),
							types.NamespacedName{Namespace: pvc.Namespace, Name: owner.Name},
							dataVolume)
						if err != nil {
							r.Log.Error(err, "error getting matching DataVolume for PVC", "pvc", pvc.Name)
							return
						}
						if dataVolume.Annotations == nil {
							dataVolume.Annotations = make(map[string]string)
						}

						// Super hack alert: once the DataVolume has adopted the PVC,
						// set the 'allowClaimAdoption' annotation to false. This gets
						// CDI to allow the DataVolume to go to the Paused state, which
						// allows forklift to reuse all the existing warm migration
						// logic to continue after a storage offload initial copy.
						dataVolume.Annotations[base.AnnAllowClaimAdoption] = "false"
						err = r.Destination.Update(context.TODO(), dataVolume)
						if err != nil {
							r.Log.Error(err, "error updating DataVolume, retrying", "dv", dataVolume.Name)
							return
						}
					}
				}
			}

			shiftPVCs, shiftErr := r.kubevirt.NetAppShiftPVCs(vm)
			if shiftErr != nil {
				if !errors.As(shiftErr, &web.ProviderNotReadyError{}) {
					r.Log.Error(shiftErr, "error building Shift PVCs", "vm", vm.Name)
					step.AddError(shiftErr.Error())
					err = nil
					break
				} else {
					err = shiftErr
					return
				}
			}
			if len(shiftPVCs) > 0 {
				if shiftErr = r.ensurer.PersistentVolumeClaims(vm, shiftPVCs); shiftErr != nil {
					if !errors.As(shiftErr, &web.ProviderNotReadyError{}) {
						step.AddError(shiftErr.Error())
						err = nil
						break
					} else {
						err = shiftErr
						return
					}
				}
			}

			r.NextPhase(vm)
		case api.PhaseCreateVM:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			step.MarkStarted()
			step.Phase = api.StepRunning
			err = r.kubevirt.EnsureVM(vm)
			if err != nil {
				if !errors.As(err, &web.ProviderNotReadyError{}) {
					step.AddError(err.Error())
					err = nil
					break
				} else {
					return
				}
			}
			// set ownership to populator Crs
			if r.Plan.Provider.Destination.IsHost() {
				err = r.destinationClient.SetPopulatorCrOwnership()
				if err != nil {
					err = liberr.Wrap(err)
					return
				}
			}
			// Removing unnecessary DataVolumes
			err = r.kubevirt.DeleteDataVolumes(vm)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			err = r.kubevirt.DeletePVCConsumerPod(vm)
			if err != nil {
				err = liberr.Wrap(err)
				return
			}
			err = r.deleteImporterPods(vm)
			if err != nil {
				err = liberr.Wrap(err)
				return
			}
			r.NextPhase(vm)
		case api.PhaseWaitForGuestReboots:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			step.MarkStarted()
			step.Phase = api.StepRunning

			targetPS := vm.TargetPowerState
			if targetPS == "" {
				targetPS = r.Plan.Spec.TargetPowerState
			}
			if !settings.Settings.WindowsWaitForReboot ||
				targetPS == plan.TargetPowerStateOff {
				r.NextPhase(vm)
				break
			}
			win, wErr := planmigrbase.IsWindowsFromInventory(r.Source.Inventory, vm.Ref)
			if wErr != nil {
				r.Log.Info("Windows inventory lookup failed; skipping wait-for-reboot.", "vm", vm.String(), "error", wErr)
				r.NextPhase(vm)
				break
			}
			if !win {
				r.NextPhase(vm)
				break
			}

			if ierr := r.kubevirt.EnsureWaitForRebootPod(vm); ierr != nil {
				step.AddError(ierr.Error())
				err = nil
				break
			}

			pod, ierr := r.kubevirt.GetWaitForRebootPod(vm)
			if ierr != nil {
				step.AddError(ierr.Error())
				err = nil
				break
			}
			if pod == nil {
				return
			}

			switch pod.Status.Phase {
			case core.PodSucceeded:
				_ = r.kubevirt.DeleteWaitForRebootPod(vm)
				r.NextPhase(vm)
			case core.PodFailed:
				logFields := []interface{}{
					"vm", vm.String(),
					"podNamespace", pod.Namespace,
					"podName", pod.Name,
					"podMessage", pod.Status.Message,
					"podReason", pod.Status.Reason,
				}
				if len(pod.Status.ContainerStatuses) > 0 {
					cs := pod.Status.ContainerStatuses[0]
					if cs.State.Terminated != nil {
						logFields = append(logFields,
							"exitCode", cs.State.Terminated.ExitCode,
							"terminationReason", cs.State.Terminated.Reason,
							"terminationMessage", cs.State.Terminated.Message,
						)
					}
				}
				r.Log.Info("Windows wait-for-reboot pod failed; retaining pod for debugging.", logFields...)
				condMsg := "Windows guest reboot wait did not complete successfully; migration continues. Pod retained for debugging."
				if len(pod.Status.ContainerStatuses) > 0 && pod.Status.ContainerStatuses[0].State.Terminated != nil {
					t := pod.Status.ContainerStatuses[0].State.Terminated
					if t.Message != "" {
						condMsg = fmt.Sprintf("%s Reason: %s", condMsg, t.Message)
					}
				}
				vm.SetCondition(libcnd.Condition{
					Type:     "WaitForGuestReboots",
					Status:   libcnd.True,
					Category: api.CategoryWarn,
					Message:  condMsg,
					Durable:  true,
				})
				r.NextPhase(vm)
			default:
				// Pending or Running — wait for next reconcile.
			}
		case api.PhaseAllocateDisks, api.PhaseCopyDisks:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			step.MarkStarted()
			step.Phase = api.StepRunning

			// HyperV warm: launch a copy pod to transfer disk data from SMB.
			if vm.Phase == api.PhaseCopyDisks &&
				r.Source.Provider.Type() == api.HyperV && r.Plan.IsWarm() {
				ready, podErr := r.kubevirt.EnsureHyperVWarmCopyPod(vm, step)
				if podErr != nil {
					// Transient API/list/create errors — retry next reconcile.
					return podErr
				}
				if !ready {
					// Pod still running, or step.HasError after PodFailed.
					break
				}
				// Pod completed, clean up and mark step done.
				_ = r.kubevirt.DeleteHyperVWarmCopyPod(vm)
				for _, task := range step.Tasks {
					r.setTaskCompleted(task)
				}
				step.ReflectTasks()
			} else {
				warmJumpStartDone := r.builder.SupportsVolumePopulators() && r.Plan.IsWarm() && vm.Warm.Successes > 0
				if r.builder.SupportsVolumePopulators() && !warmJumpStartDone {
					err = r.updatePopulatorCopyProgress(vm, step)
				} else {
					err = r.updateCopyProgress(vm, step)
				}
			}
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			if step.MarkedCompleted() && !step.HasError() {
				if r.Plan.IsWarm() {
					now := meta.Now()
					next := meta.NewTime(now.Add(time.Duration(Settings.PrecopyInterval) * time.Minute))
					n := len(vm.Warm.Precopies)
					vm.Warm.Precopies[n-1].End = &now
					vm.Warm.NextPrecopyAt = &next
					vm.Warm.Successes++
				}
				r.NextPhase(vm)
			}
		case api.PhaseConvertOpenstackSnapshot:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}

			if r.converter == nil {
				labels := map[string]string{
					"plan":      string(r.Plan.GetUID()),
					"migration": string(r.Migration.UID),
					"vmID":      vm.ID,
					"app":       "forklift",
				}
				r.converter = adapter.NewConverter(&r.Destination, r.Log.WithName("converter"), labels, getVirtV2vImage(r.Plan), resolveServiceAccount(r.Plan))
				r.converter.FilterFn = func(pvc *core.PersistentVolumeClaim) bool {
					val, ok := pvc.Annotations[base.AnnRequiresConversion]
					return ok && val == "true"
				}
			}

			step.MarkStarted()
			step.Phase = api.StepRunning
			pvcs, err := r.kubevirt.getPVCs(vm.Ref)
			if err != nil {
				r.Log.Error(err,
					"Couldn't get VM's PVCs.",
					"vm",
					vm.String())
				break
			}

			srcFormatFn := func(pvc *core.PersistentVolumeClaim) string {
				return pvc.Annotations[base.AnnSourceFormat]
			}

			ready, err := r.converter.ConvertPVCs(pvcs, srcFormatFn, "raw")
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}

			if !ready {
				r.Log.Info("Conversion isn't ready yet")
				return nil
			}

			if step.MarkedCompleted() && !step.HasError() {
				r.NextPhase(vm)
			}
		case api.PhaseCopyingPaused:
			cutover := r.Migration.Spec.CutoverFor(vm.Ref)
			if cutover != nil && !cutover.After(time.Now()) {
				vm.Phase = api.PhaseStorePowerState
			} else if vm.Warm.NextPrecopyAt != nil && !vm.Warm.NextPrecopyAt.After(time.Now()) {
				r.NextPhase(vm)
			}
		case api.PhaseRemovePreviousSnapshot, api.PhaseRemovePenultimateSnapshot, api.PhaseRemoveFinalSnapshot:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			n := len(vm.Warm.Precopies)
			var taskId string
			taskId, err = r.provider.RemoveSnapshot(vm.Ref, vm.Warm.Precopies[n-1].Snapshot, r.kubevirt.loadHosts)
			vm.Warm.Precopies[len(vm.Warm.Precopies)-1].RemoveTaskId = taskId
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			r.NextPhase(vm)
		case api.PhaseWaitForPreviousSnapshotRemoval, api.PhaseWaitForPenultimateSnapshotRemoval, api.PhaseWaitForFinalSnapshotRemoval:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			precopy := vm.Warm.Precopies[len(vm.Warm.Precopies)-1]
			ready, checkErr := r.provider.CheckSnapshotRemove(vm.Ref, precopy, r.kubevirt.loadHosts)
			if vm.Phase != api.PhaseWaitForFinalSnapshotRemoval {
				// Fail only when the snapshot is still present.
				// A task error with the snapshot gone is a warning.
				if ready {
					if checkErr != nil {
						step.AddWarning(checkErr.Error())
					}
					r.NextPhase(vm)
					break
				}
				if checkErr != nil {
					step.AddError(checkErr.Error())
					break
				}
				break
			}
			if checkErr != nil {
				// The migration is already complete. Record the error as a
				// warning only.
				step.AddWarning(checkErr.Error())
			}
			if ready {
				r.NextPhase(vm)
				break
			}
			// The step Started time is the clock. It lives in the plan status so
			// requeues and restarts do not reset it. The timeout bounds healthy
			// waits and unconfirmable checks alike.
			step.MarkStarted()
			elapsed := time.Since(step.Started.Time)
			if elapsed >= time.Duration(Settings.SnapshotRemovalTimeout)*time.Minute {
				// The migrated VM is already running. Do not block the plan on
				// source cleanup.
				step.AddWarning(fmt.Sprintf(
					"Final snapshot removal not confirmed within %d minutes (elapsed %s). Snapshot: %q, removal task: %q. Inspect the source VM's snapshot tree and runtime.consolidationNeeded, and remove the leftover snapshot manually if present.",
					Settings.SnapshotRemovalTimeout,
					elapsed.Round(time.Second),
					precopy.Snapshot,
					precopy.RemoveTaskId))
				step.Reason = StepReasonSnapshotRemovalTimeout
				r.Log.Info("Giving up on the final snapshot removal after the bounded wait.",
					"vm", vm.String(),
					"snapshot", precopy.Snapshot,
					"taskId", precopy.RemoveTaskId,
					"elapsed", elapsed.Round(time.Second))
				r.NextPhase(vm)
			}
		case api.PhaseCreateInitialSnapshot, api.PhaseCreateSnapshot, api.PhaseCreateFinalSnapshot:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			var snapshot, taskId string
			if snapshot, taskId, err = r.provider.CreateSnapshot(vm.Ref, r.kubevirt.loadHosts); err != nil {
				if errors.As(err, &web.ProviderNotReadyError{}) || errors.As(err, &web.ConflictError{}) {
					return
				}
				step.AddError(err.Error())
				err = nil
				break
			}
			now := meta.Now()
			precopy := plan.Precopy{Snapshot: snapshot, CreateTaskId: taskId, Start: &now}
			vm.Warm.Precopies = append(vm.Warm.Precopies, precopy)
			r.resetPrecopyTasks(vm, step)
			r.NextPhase(vm)
		case api.PhaseWaitForInitialSnapshot, api.PhaseWaitForSnapshot, api.PhaseWaitForFinalSnapshot:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			precopy := vm.Warm.Precopies[len(vm.Warm.Precopies)-1]
			ready, snapshotId, err := r.provider.CheckSnapshotReady(vm.Ref, precopy, r.kubevirt.loadHosts)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			if ready {
				if snapshotId != "" {
					vm.Warm.Precopies[len(vm.Warm.Precopies)-1].Snapshot = snapshotId
				}
				r.NextPhase(vm)
			}
		case api.PhaseStoreInitialSnapshotDeltas, api.PhaseStoreSnapshotDeltas:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}

			n := len(vm.Warm.Precopies)
			snapshot := vm.Warm.Precopies[n-1].Snapshot
			var deltas map[string]string
			deltas, err = r.provider.GetSnapshotDeltas(vm.Ref, snapshot, r.kubevirt.loadHosts)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			vm.Warm.Precopies[n-1].WithDeltas(deltas)
			if vm.Phase == api.PhaseStoreSnapshotDeltas && settings.Settings.EnabledForPlan(r.Plan) {
				err = r.kubevirt.EnsureNbdConnections(vm)
				if err != nil {
					step.AddError(err.Error())
					break
				}
			}
			r.NextPhase(vm)
		case api.PhaseAddCheckpoint, api.PhaseAddFinalCheckpoint:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}

			err = r.setDataVolumeCheckpoints(vm)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}

			switch vm.Phase {
			case api.PhaseAddCheckpoint:
				vm.Phase = api.PhaseCopyDisks
			case api.PhaseAddFinalCheckpoint:
				vm.Phase = api.PhaseFinalize
			}
		case api.PhaseStorePowerState:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			var state plan.VMPowerState
			state, err = r.provider.PowerState(vm.Ref)
			if err != nil {
				if !errors.As(err, &web.ProviderNotReadyError{}) {
					step.AddError(err.Error())
					err = nil
					break
				} else {
					return
				}
			}
			vm.RestorePowerState = state
			r.NextPhase(vm)
		case api.PhasePowerOffSource:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			err = r.provider.PowerOff(vm.Ref)
			if err != nil {
				if !errors.As(err, &web.ProviderNotReadyError{}) {
					step.AddError(err.Error())
					err = nil
					break
				} else {
					return
				}
			}
			r.NextPhase(vm)
		case api.PhaseWaitForPowerOff:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			var off bool
			off, err = r.provider.PoweredOff(vm.Ref)
			if err != nil {
				if !errors.As(err, &web.ProviderNotReadyError{}) {
					step.AddError(err.Error())
					err = nil
					break
				} else {
					return
				}
			}
			if off {
				r.NextPhase(vm)
			}
		case api.PhaseFinalize:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			// HyperV warm: run a final copy pod for the last delta.
			if r.Source.Provider.Type() == api.HyperV && r.Plan.IsWarm() {
				ready, podErr := r.kubevirt.EnsureHyperVWarmCopyPod(vm, step)
				if podErr != nil {
					return podErr
				}
				if !ready {
					// Pod still running, or step.HasError after PodFailed.
					break
				}
				_ = r.kubevirt.DeleteHyperVWarmCopyPod(vm)
				for _, task := range step.Tasks {
					r.setTaskCompleted(task)
				}
				step.ReflectTasks()
			} else {
				err = r.updateCopyProgress(vm, step)
				if err != nil {
					return
				}
			}
			if step.MarkedCompleted() {
				if !step.HasError() {
					r.NextPhase(vm)
				}
			}
		case api.PhaseCreateGuestConversionPod:

			if !vm.DisksCopied && !r.IsResumeConversion() &&
				util.HasSeparateCopyAndConversion(r.Plan, vm.Ref) {
				vm.DisksCopied = true
				r.Log.Info("All disks copied, marking VM as resumable on conversion failure.",
					"vm", vm.String())
			}
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			step.MarkStarted()
			step.Phase = api.StepRunning
			var ready bool
			if settings.Settings.UseConversionCR {
				convType, resolveErr := r.kubevirt.ResolveConversionType(vm)
				if resolveErr != nil {
					step.AddError(resolveErr.Error())
					break
				}
				if ready, err = r.kubevirt.EnsureConversion(vm, convType, r.Plan.Name, r.Plan.Namespace, string(r.Plan.UID), r.Migration, step); err != nil {
					step.AddError(err.Error())
					err = nil
					break
				}
			} else {
				if ready, err = r.kubevirt.EnsureGuestConversionPod(vm, step); err != nil {
					step.AddError(err.Error())
					err = nil
					break
				}
			}
			if !ready {
				r.Log.Info("virt-v2v pod isn't ready yet")
				return
			}
			r.NextPhase(vm)
		case api.PhaseConvertGuest, api.PhaseCopyDisksVirtV2V:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			step.MarkStarted()
			step.Phase = api.StepRunning

			err = r.updateConversionProgress(vm, step)
			if err != nil {
				return
			}

			if r.Source.Provider.RequiresConversion() {
				// fetch config from the conversion pod
				pod, err := r.kubevirt.GetGuestConversionPod(vm)
				if err != nil {
					return err
				}

				if pod != nil && pod.Status.Phase == core.PodRunning {
					err := r.kubevirt.UpdateVmByConvertedConfig(vm, pod, step)
					if err != nil {
						return liberr.Wrap(err)
					}
				}
			}

			if step.MarkedCompleted() && !step.HasError() {
				r.NextPhase(vm)
			}
		case api.PhasePreflightInspection:
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
				break
			}
			step.MarkStarted()
			step.Phase = api.StepRunning

			if settings.Settings.UseConversionCR {
				var cr *api.Conversion
				cr, err = r.kubevirt.GetDeepInspectionConversion(vm)
				if err != nil {
					step.AddError(err.Error())
					err = nil
					break
				}

				if cr == nil {
					if r.Plan.Provider.Source.Type() == api.HyperV {
						_, err = r.kubevirt.CreateDeepInspectionConversionHyperV(
							vm, r.Plan.Name, string(r.Plan.UID))
					} else {
						snapshotMoref := vm.Warm.Precopies[0].Snapshot
						_, err = r.kubevirt.CreateDeepInspectionConversion(
							vm, snapshotMoref, r.Plan.Name, string(r.Plan.UID))
					}
					if err != nil {
						step.AddError(err.Error())
						err = nil
					}
					return
				}

				switch cr.Status.Phase {
				case api.PhaseSucceeded:
					// Propagate concerns and advance, failing on blockers.
					if blockers := r.propagateInspectionConcerns(vm, cr.Status.InspectionResult); len(blockers) > 0 {
						step.Error = &plan.Error{
							Reasons: append([]string{"VM deep inspection found critical concerns"}, blockers...),
							Phase:   step.Phase,
						}
						break
					}
					r.NextPhase(vm)

				case api.PhaseFailed:
					r.Log.Info("Deep inspection CR failed.",
						"conversion", cr.Name,
						"vm", vm.String())
					step.AddError("Deep inspection failed.")

				case api.PhaseCanceled:
					r.Log.Info("Deep inspection CR was canceled, deleting.",
						"conversion", cr.Name,
						"vm", vm.String())
					if err = r.kubevirt.DeleteConversion(cr); err != nil {
						step.AddError(err.Error())
						err = nil
						break
					}

					return

				default:
					// Pending/Running, still in progress.
					r.Log.Info("Deep inspection CR is still in progress.",
						"conversion", cr.Name,
						"phase", cr.Status.Phase,
						"vm", vm.String())
					return
				}
				break
			}

			var ready bool
			if ready, err = r.kubevirt.EnsureGuestInspectionPod(vm, step); err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}
			if !ready {
				r.Log.Info("virt-v2v inspection pod isn't ready yet")
				return
			}

			var pod *core.Pod
			pod, err = r.kubevirt.GetConversionPod(vm.Ref, VirtV2vInspectionPod, true)
			if err != nil {
				step.AddError(err.Error())
				err = nil
				break
			}

			if pod == nil {
				r.Log.Info("Couldn't find the virt-v2v inspection pod")
				return
			}

			if pod.Status.Phase == core.PodSucceeded {
				r.NextPhase(vm)
			}

			if pod.Status.Phase == core.PodFailed {
				step.Error = &plan.Error{
					Reasons: []string{"VM guest inspection failed"},
					Phase:   step.Phase,
				}
			}
		case api.PhaseCompleted:
			vm.MarkCompleted()
			r.Log.Info(
				"Migration [COMPLETED]",
				"vm",
				vm.String())
		default:
			r.Log.Info(
				"Phase unknown.",
				"vm",
				vm)
			vm.AddError(
				fmt.Sprintf(
					"Phase [%s] unknown",
					vm.Phase))
			vm.Phase = api.PhaseCompleted
		}
	}
	vm.ReflectPipeline()
	if vm.Phase == api.PhaseCompleted && vm.Error == nil {
		err = r.provider.DetachDisks(vm.Ref)
		if err != nil {
			step, found := vm.FindStep(r.migrator.Step(vm))
			if !found {
				vm.AddError(fmt.Sprintf("Step '%s' not found", r.migrator.Step(vm)))
			}
			step.AddError(err.Error())
			r.Log.Error(err,
				"Could not detach LUN disk(s) from the source VM.",
				"vm",
				vm.String())
			err = nil
			return
		}
		if ierr := r.kubevirt.DeleteWaitForRebootPod(vm); ierr != nil {
			r.Log.Error(ierr, "Could not remove Windows wait-for-reboot pod for finished VM.", "vm", vm.String())
		}
		vm.SetCondition(
			libcnd.Condition{
				Type:     api.ConditionSucceeded,
				Status:   True,
				Category: api.CategoryAdvisory,
				Message:  "The VM migration has SUCCEEDED.",
				Durable:  true,
			})
		_ = r.cleanup(vm, func(err error) bool {
			if err != nil {
				r.Log.Error(err, "Cleanup after successful VM migration.", "vm", vm.String())
			}
			return false
		}, false)

	} else if vm.Error != nil {
		vm.Phase = api.PhaseCompleted

		// Failed warm migration can't follow its planned itinerary to snapshot removal phase
		// so we remove the snapshot here to prevent an orphaned snapshot.
		firstFailure := !vm.HasCondition(api.ConditionFailed)
		if r.Plan.IsWarm() && firstFailure && !r.IsResumeConversion() {
			r.removeLastWarmSnapshot(vm)
		}

		vm.SetCondition(
			libcnd.Condition{
				Type:     api.ConditionFailed,
				Status:   True,
				Category: api.CategoryAdvisory,
				Message:  "The VM migration has FAILED.",
				Durable:  true,
			})
		if firstFailure {
			if delErr := r.deleteCopyAppliance(vm); delErr != nil {
				r.Log.Error(delErr, "Deleting copy appliance after failed migration.", "vm", vm.String())
			}
		}
	}

	return
}

// Matches by AnnDiskSource, not name — CSI import PVC names may be unset until creation.
func resolveCsiPVCs(csiSpecs []core.PersistentVolumeClaim, migrationPVCs []*core.PersistentVolumeClaim) []*core.PersistentVolumeClaim {
	wanted := make(map[string]bool, len(csiSpecs))
	for i := range csiSpecs {
		if src := csiSpecs[i].Annotations[base.AnnDiskSource]; src != "" {
			wanted[src] = true
		}
	}
	var matched []*core.PersistentVolumeClaim
	for _, pvc := range migrationPVCs {
		if src := pvc.Annotations[base.AnnDiskSource]; src != "" && wanted[src] {
			matched = append(matched, pvc)
		}
	}
	return matched
}

const schedulerQueuedReasonFmt = "Waiting to start migration: in-flight limit reached (max %d)."

func (r *Migration) markSchedulerQueuedVMs() {
	limit := settings.Settings.MaxInFlight
	queued := 0

	for i := range r.Plan.Status.Migration.VMs {
		vm := r.Plan.Status.Migration.VMs[i]
		if vm.MarkedStarted() || vm.MarkedCompleted() || vm.HasCondition(api.ConditionCanceled) {
			continue
		}
		queued++
		vm.SetCondition(libcnd.Condition{
			Type:     api.ConditionPending,
			Status:   True,
			Category: api.CategoryAdvisory,
			Message:  fmt.Sprintf(schedulerQueuedReasonFmt, limit),
			Durable:  true,
		})
	}

	if queued == 0 {
		return
	}

	r.Plan.Status.SetCondition(libcnd.Condition{
		Type:     libcnd.Ready,
		Status:   True,
		Category: api.CategoryRequired,
		Message: fmt.Sprintf(
			"%d VM(s) waiting to start migration (in-flight limit: %d).",
			queued,
			limit),
	})
	r.Log.Info("VMs waiting for scheduler capacity.", "count", queued, "limit", limit)
}

func (r *Migration) resetPrecopyTasks(vm *plan.VMStatus, step *plan.Step) {
	step.Completed = nil
	for _, task := range step.Tasks {
		task.Annotations["Precopy"] = fmt.Sprintf("%v", len(vm.Warm.Precopies))
		task.MarkReset()
		task.MarkStarted()
	}
}

// truncateUTF8 cuts s to at most max bytes on a rune boundary, then appends "...".
func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max] + "..."
}

// planFailedMessage builds the plan Failed condition message from failed VMs.
func planFailedMessage(vms []*plan.VMStatus) string {
	const (
		maxVMs       = 3
		maxReasonLen = 256
	)
	msg := "The plan execution has FAILED."
	var parts []string
	failed := 0
	for _, vm := range vms {
		if !vm.HasCondition(api.ConditionFailed) {
			continue
		}
		failed++
		if len(parts) >= maxVMs {
			continue
		}
		name := vm.Name
		if name == "" {
			name = vm.ID
		}
		if vm.Error != nil && len(vm.Error.Reasons) > 0 {
			// Last reason is the stopping cause. Call sites append context
			// first and the terminal message last (see updateCopyProgress).
			// Error.Phase is stamped only on the first AddError, so show it
			// only when there is a single reason. Otherwise it may describe
			// an earlier phase than the last reason.
			reason := truncateUTF8(vm.Error.Reasons[len(vm.Error.Reasons)-1], maxReasonLen)
			if vm.Error.Phase != "" && len(vm.Error.Reasons) == 1 {
				parts = append(parts, fmt.Sprintf("%s (%s): %s", name, vm.Error.Phase, reason))
			} else {
				parts = append(parts, fmt.Sprintf("%s: %s", name, reason))
			}
		} else {
			parts = append(parts, name)
		}
	}
	if len(parts) == 0 {
		return msg
	}
	detail := strings.Join(parts, "; ")
	if failed > maxVMs {
		detail = fmt.Sprintf("%s; +%d more", detail, failed-maxVMs)
	}
	return msg + " " + detail
}

// End the migration.
func (r *Migration) end() (completed bool, err error) {
	failed := 0
	succeeded := 0
	for _, vm := range r.Plan.Status.Migration.VMs {
		if !vm.MarkedCompleted() {
			return
		}
		if vm.HasCondition(api.ConditionFailed) {
			failed++
		}
		if vm.HasCondition(api.ConditionSucceeded) {
			succeeded++
		}
	}
	go r.provider.Finalize(r.Plan.Status.Migration.VMs, r.Migration.Name)
	r.Plan.Status.Migration.MarkCompleted()
	snapshot := r.Plan.Status.Migration.ActiveSnapshot()
	snapshot.DeleteCondition(Executing)

	if failed > 0 {
		// if any VMs failed, the migration failed.
		r.Log.Info("Migration [FAILED]")
		snapshot.SetCondition(
			libcnd.Condition{
				Type:     api.ConditionFailed,
				Status:   True,
				Category: api.CategoryAdvisory,
				Message:  planFailedMessage(r.Plan.Status.Migration.VMs),
				Durable:  true,
			})
	} else if succeeded > 0 {
		// if the migration didn't fail and at least one VM succeeded,
		// then the migration succeeded.
		r.kubevirt.CleanupCopiedConfigMaps()
		r.Log.Info("Migration [SUCCEEDED]")
		snapshot.SetCondition(
			libcnd.Condition{
				Type:     api.ConditionSucceeded,
				Status:   True,
				Category: api.CategoryAdvisory,
				Message:  "The plan execution has SUCCEEDED.",
				Durable:  true,
			})
	} else {
		// if there were no failures or successes, but
		// all the VMs are complete, then the migration must
		// have been canceled.
		r.Log.Info("Migration [CANCELED]")
		snapshot.SetCondition(
			libcnd.Condition{
				Type:     api.ConditionCanceled,
				Status:   True,
				Category: api.CategoryAdvisory,
				Message:  "The plan execution has been CANCELED.",
				Durable:  true,
			})
	}

	completed = true
	return
}

// Ensure the guest conversion pod is present.
func (r *Migration) setTaskCompleted(task *plan.Task) {
	task.Phase = api.StepCompleted
	task.Reason = TransferCompleted
	task.Progress.Completed = task.Progress.Total
	task.MarkCompleted()
}

// verifyDataVolumeCompletion checks if a DataVolume that reports Succeeded phase
// is actually ready for completion by verifying:
// - The main PVC is bound
// - The prime PVC (if it exists) is bound
// - The importer pod (if it exists) is not pending
//
// Forklift may treat PendingPopulation as Succeeded for cold conversion migrations;
// callers that promote that phase should skip this check because the conversion pod
// is the first consumer (e.g. WaitForFirstConsumer storage).
//
// Returns true if the DataVolume can be marked as completed, false otherwise.
// Also returns a reason string explaining why completion was blocked (if applicable).
func (r *Migration) verifyDataVolumeCompletion(dv *cdi.DataVolume, vm *plan.VMStatus) (canComplete bool, reason string) {
	if dv.Status.ClaimName == "" {
		r.Log.V(4).Info("DataVolume has no ClaimName, allowing completion",
			"vm", vm.String(), "dv", path.Join(dv.Namespace, dv.Name), "dvPhase", dv.Status.Phase)
		return true, ""
	}

	pvc, err := r.getDataVolumePVC(dv)
	if err != nil {
		r.Log.Error(err, "Could not get PVC for DataVolume to verify completion",
			"vm", vm.String(), "dv", path.Join(dv.Namespace, dv.Name),
			"dvPhase", dv.Status.Phase, "pvcName", dv.Status.ClaimName)
		return false, fmt.Sprintf("Could not get PVC: %v", err)
	}

	podPhaseAnnotation := pvc.Annotations[base.AnnPodPhase]
	if pvc.Status.Phase != core.ClaimBound {
		r.Log.Info("DataVolume reports Succeeded but main PVC is not bound",
			"vm", vm.String(), "dv", path.Join(dv.Namespace, dv.Name),
			"dvPhase", dv.Status.Phase, "pvcPhase", pvc.Status.Phase,
			"podPhaseAnnotation", podPhaseAnnotation)
		return false, fmt.Sprintf("Main PVC is not bound (phase: %s)", pvc.Status.Phase)
	}

	primePVC, hasPrime, err := r.getPrimePVC(pvc)
	if err != nil {
		r.Log.Error(err, "Could not get prime PVC for DataVolume to verify completion",
			"vm", vm.String(), "dv", path.Join(dv.Namespace, dv.Name), "dvPhase", dv.Status.Phase)
		return false, fmt.Sprintf("Could not get prime PVC: %v", err)
	}
	if !hasPrime {
		r.Log.V(4).Info("Prime PVC does not exist, skipping importer check",
			"vm", vm.String(), "dv", path.Join(dv.Namespace, dv.Name))
		return true, ""
	}

	// A prime PVC in teardown (DeletionTimestamp set) or Lost is a normal
	// step of the CDI populator bind: the target PVC is rebound to the
	// prime's volume, the prime is deleted, and the volume controller marks
	// it ClaimMisbound/Lost on the way out. Once the main PVC is Bound the
	// transfer is complete regardless of how far along the prime teardown
	// is; blocking on it hangs the migration whenever CDI's cleanup lags
	// (MTV-7981).
	if primePVC.DeletionTimestamp != nil || primePVC.Status.Phase == core.ClaimLost {
		r.Log.V(4).Info("Prime PVC is in teardown, allowing completion",
			"vm", vm.String(), "dv", path.Join(dv.Namespace, dv.Name),
			"dvPhase", dv.Status.Phase, "primePVCPhase", primePVC.Status.Phase,
			"deletionTimestamp", primePVC.DeletionTimestamp)
		return true, ""
	}

	if primePVC.Status.Phase != core.ClaimBound {
		r.Log.Info("DataVolume reports Succeeded but prime PVC is not bound",
			"vm", vm.String(), "dv", path.Join(dv.Namespace, dv.Name),
			"dvPhase", dv.Status.Phase, "primePVCPhase", primePVC.Status.Phase,
			"podPhaseAnnotation", podPhaseAnnotation)
		return false, fmt.Sprintf("Prime PVC is not bound (phase: %s)", primePVC.Status.Phase)
	}

	return r.verifyImporterReady(primePVC, dv, vm, podPhaseAnnotation)
}

func (r *Migration) getDataVolumePVC(dv *cdi.DataVolume) (*core.PersistentVolumeClaim, error) {
	pvc := &core.PersistentVolumeClaim{}
	err := r.Destination.Get(context.TODO(), types.NamespacedName{
		Namespace: r.Plan.Spec.TargetNamespace,
		Name:      dv.Status.ClaimName,
	}, pvc)
	if err != nil {
		return nil, err
	}
	return pvc, nil
}

func (r *Migration) getPrimePVC(pvc *core.PersistentVolumeClaim) (*core.PersistentVolumeClaim, bool, error) {
	primePVC := &core.PersistentVolumeClaim{}
	err := r.Destination.Get(context.TODO(), types.NamespacedName{
		Namespace: r.Plan.Spec.TargetNamespace,
		Name:      fmt.Sprintf("prime-%s", pvc.UID),
	}, primePVC)
	if k8serr.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return primePVC, true, nil
}

func (r *Migration) verifyImporterReady(
	primePVC *core.PersistentVolumeClaim,
	dv *cdi.DataVolume,
	vm *plan.VMStatus,
	podPhaseAnnotation string,
) (bool, string) {
	importer, found, err := r.kubevirt.GetImporterPod(*primePVC)
	if err != nil {
		r.Log.Error(err, "Could not get CDI importer pod for DataVolume to verify completion",
			"vm", vm.String(), "dv", path.Join(dv.Namespace, dv.Name), "dvPhase", dv.Status.Phase)
		return false, fmt.Sprintf("Could not get importer pod: %v", err)
	}
	if !found || importer == nil {
		r.Log.V(4).Info("No importer pod found, allowing completion",
			"vm", vm.String(), "dv", path.Join(dv.Namespace, dv.Name))
		return true, ""
	}
	if importer.Status.Phase == core.PodPending {
		r.Log.Info("DataVolume reports Succeeded but importer pod is pending",
			"vm", vm.String(), "dv", path.Join(dv.Namespace, dv.Name),
			"dvPhase", dv.Status.Phase, "podPhase", importer.Status.Phase,
			"podPhaseAnnotation", podPhaseAnnotation,
			"pod", path.Join(importer.Namespace, importer.Name))
		return false, fmt.Sprintf("Importer pod is pending (pod: %s/%s)", importer.Namespace, importer.Name)
	}

	r.Log.V(3).Info("DataVolume completion verified successfully",
		"vm", vm.String(), "dv", path.Join(dv.Namespace, dv.Name),
		"dvPhase", dv.Status.Phase, "podPhase", importer.Status.Phase)
	return true, ""
}

// permanentDataVolumeBoundFailure returns an error message when the DataVolume Bound
func permanentDataVolumeBoundFailure(conditions *libcnd.Conditions) string {
	if conditions == nil {
		return ""
	}
	cnd := conditions.FindCondition("Bound")
	if cnd == nil || cnd.Status != False {
		return ""
	}
	switch cnd.Reason {
	case "ErrClaimNotValid", "ClaimLost":
		msg := cnd.Message
		if msg == "" {
			msg = cnd.Reason
		}
		return fmt.Sprintf("DataVolume Bound=False (%s): %s", cnd.Reason, msg)
	}
	return ""
}

// shouldMarkCopyStepCompleted reports whether the copy step's DV/PVC counters indicate
// completion. When DVs are present, only DV counts count, nil PVCs must not yield 0==0.
func shouldMarkCopyStepCompleted(completed, dvCount, pvcCount int) bool {
	if dvCount > 0 {
		return completed == dvCount
	}
	return pvcCount > 0 && completed == pvcCount
}

// Update the progress of the appropriate disk copy step. (DiskTransfer, Cutover)
func (r *Migration) updateCopyProgress(vm *plan.VMStatus, step *plan.Step) (err error) {
	var pendingReason string
	var pending int
	var completed int
	var running int
	var pvcs []*core.PersistentVolumeClaim
	dvs, err := r.kubevirt.getDVs(vm)
	if err != nil {
		return
	}
	if len(dvs) == 0 {
		pvcs, err = r.kubevirt.getPVCs(vm.Ref)
		if err != nil {
			return
		}
		for _, pvc := range pvcs {
			if _, ok := pvc.Annotations["lun"]; ok {
				// skip LUNs
				continue
			}
			var task *plan.Task
			name := r.builder.ResolvePersistentVolumeClaimIdentifier(pvc)
			found := false
			task, found = step.FindTask(name)
			if !found {
				continue
			}
			if pvc.Status.Phase == core.ClaimBound {
				completed++
				r.setTaskCompleted(task)
			}
		}
	} else {
		for _, dv := range dvs {
			var task *plan.Task
			name := r.builder.ResolveDataVolumeIdentifier(dv.DataVolume)
			found := false
			task, found = step.FindTask(name)
			if !found {
				continue
			}
			conditions := dv.Conditions()
			// Fail fast on permanent Bound failures (e.g. Block requested but SC is Filesystem-only).
			if msg := permanentDataVolumeBoundFailure(conditions); msg != "" {
				task.AddError(msg)
				task.MarkCompleted()
				continue
			}
			if dv.Status.Phase == cdi.PendingPopulation && r.Source.Provider.RequiresConversion() && !r.Plan.IsWarm() {
				// Cold conversion migrations: the conversion pod is the first consumer of
				// the PVCs, so PendingPopulation can be treated as Succeeded. Warm migrations
				// still require the importer to run — do not promote the phase here.
				completed++
				r.setTaskCompleted(task)
				continue
			}
			switch dv.Status.Phase {
			case cdi.Succeeded:
				canMarkCompleted, reason := r.verifyDataVolumeCompletion(dv.DataVolume, vm)
				if canMarkCompleted {
					completed++
					r.setTaskCompleted(task)
				} else {
					pending++
					task.Phase = api.StepPending
					if reason != "" {
						task.Reason = fmt.Sprintf("DataVolume shows %s but verification failed: %s", dv.Status.Phase, reason)
					} else {
						task.Reason = fmt.Sprintf("DataVolume shows %s but PVC is not bound or importer pod is pending", dv.Status.Phase)
					}
				}
			case cdi.Paused:
				pvc := &core.PersistentVolumeClaim{}
				err = r.Destination.Get(context.TODO(), types.NamespacedName{
					Namespace: r.Plan.Spec.TargetNamespace,
					Name:      dv.Status.ClaimName,
				}, pvc)
				if err != nil {
					log.Error(
						err,
						"Could not get PVC for DataVolume.",
						"vm",
						vm.String(),
						"dv",
						path.Join(dv.Namespace, dv.Name))
					continue
				}
				snapshot := dv.Spec.Checkpoints[len(dv.Spec.Checkpoints)-1].Current
				annotation := fmt.Sprintf("%s.%s", base.AnnCheckpointsCopied, snapshot)
				if _, copied := pvc.Annotations[annotation]; copied {
					completed++
					r.setTaskCompleted(task)
				} else {
					pending++
					task.Phase = api.StepPending
					task.Reason = "Waiting for checkpoint to be applied"
				}
			case cdi.Pending, cdi.ImportScheduled:
				pending++
				task.Phase = api.StepPending
				cnd := conditions.FindCondition("Bound")
				if cnd != nil && cnd.Status == True {
					cnd = conditions.FindCondition("Running")
				}
				if cnd != nil {
					pendingReason = fmt.Sprintf("%s; %s", cnd.Reason, cnd.Message)
				}
				task.Reason = pendingReason
			case cdi.ImportInProgress:
				running++
				task.Phase = api.StepRunning
				task.MarkStarted()
				cnd := conditions.FindCondition("Running")
				if cnd != nil {
					task.Reason = fmt.Sprintf("%s; %s", cnd.Reason, cnd.Message)
				}
				pct := dv.PercentComplete()
				transferred := pct * float64(task.Progress.Total)
				task.Progress.Completed = int64(transferred)

				// The importer pod is recreated by CDI if it is removed for some
				// reason while the import is in progress, so we can assume that if
				// we can't find it or retrieve it for some reason that this will
				// be a transient issue, and we should be able to find it on subsequent
				// reconciles.
				var importer *core.Pod
				var found bool
				var kErr error

				if dv.Status.ClaimName == "" {
					found = false
				} else {
					pvc := &core.PersistentVolumeClaim{}
					err = r.Destination.Get(context.TODO(), types.NamespacedName{
						Namespace: r.Plan.Spec.TargetNamespace,
						Name:      dv.Status.ClaimName,
					}, pvc)
					if err != nil {
						log.Error(
							err,
							"Could not get PVC for DataVolume.",
							"vm",
							vm.String(),
							"dv",
							path.Join(dv.Namespace, dv.Name))
						continue
					}
					err = r.Destination.Get(context.TODO(), types.NamespacedName{
						Namespace: r.Plan.Spec.TargetNamespace,
						Name:      fmt.Sprintf("prime-%s", pvc.UID),
					}, pvc)
					if err != nil {
						if k8serr.IsNotFound(err) {
							log.Info("Could not find prime PVC")
							// Ignore error
							err = nil
						} else {
							log.Error(
								err,
								"Could not get prime PVC for DataVolume.",
								"vm",
								vm.String(),
								"dv",
								path.Join(dv.Namespace, dv.Name))
							continue
						}
					}
					importer, found, kErr = r.kubevirt.GetImporterPod(*pvc)
				}

				if kErr != nil {
					log.Error(
						kErr,
						"Could not get CDI importer pod for DataVolume.",
						"vm",
						vm.String(),
						"dv",
						path.Join(dv.Namespace, dv.Name))
					continue
				}

				if !found {
					log.Info(
						"Did not find CDI importer pod for DataVolume.",
						"vm",
						vm.String(),
						"dv",
						path.Join(dv.Namespace, dv.Name))
					continue
				}

				if r.Plan.IsWarm() && len(importer.Status.ContainerStatuses) > 0 {
					vm.Warm.Failures = int(importer.Status.ContainerStatuses[0].RestartCount)
				}
				r.maybeRefreshDownloadCredentials(vm, dv.DataVolume, importer, func() (bool, error) {
					return r.builder.RefreshImportCredentials(dv.DataVolume)
				})
				if restartLimitExceeded(importer) {
					task.MarkedCompleted()
					msg, _ := terminationMessage(importer)
					// Append historical importer events first, then the
					// termination message last. planFailedMessage uses the
					// last reason as the stopping cause.
					if r.Plan.Status.Migration.Started != nil {
						events, evtErr := r.failedImporterEvents(dv.Status.ClaimName)
						if evtErr != nil {
							log.Error(
								evtErr,
								"Could not get importer pod events from DataVolume, failed disk transfer will only show the final error message.",
								"vm",
								vm.String(),
								"dv",
								path.Join(dv.Namespace, dv.Name))
						} else {
							for _, event := range events.Items {
								if event.LastTimestamp.After(r.Plan.Status.Migration.Started.Time) {
									task.AddError(event.Message)
								}
							}
						}
					}
					task.AddError(msg)
				}
			case cdi.PendingPopulation:
				pending++
				task.Phase = api.StepPending
				task.Reason = "Waiting for DataVolume population to complete"
			default:
				// Handle unknown/empty phases - treat as pending
				log.Info(
					"DataVolume has unknown or empty phase, treating as pending.",
					"vm",
					vm.String(),
					"dv",
					path.Join(dv.Namespace, dv.Name),
					"phase",
					dv.Status.Phase)
				pending++
				task.Phase = api.StepPending
				task.Reason = fmt.Sprintf("DataVolume phase is unknown or empty: %s", dv.Status.Phase)
			}
		}
	}

	step.ReflectTasks()
	if pending > 0 {
		step.Phase = api.StepPending
		step.Reason = pendingReason
	} else if running > 0 {
		step.Phase = api.StepRunning
		step.Reason = ""
	} else if shouldMarkCopyStepCompleted(completed, len(dvs), len(pvcs)) {
		step.Phase = api.StepCompleted
		step.Reason = ""
	}
	return
}

// Wait for guest conversion to complete, and update the ImageConversion pipeline step.
func (r *Migration) updateConversionProgress(vm *plan.VMStatus, step *plan.Step) error {
	pod, err := r.kubevirt.GetGuestConversionPod(vm)
	switch {
	case err != nil:
		return liberr.Wrap(err)
	case pod == nil:
		if settings.Settings.UseConversionCR {
			conv, convErr := r.kubevirt.GetGuestConversion(vm)
			if convErr != nil {
				r.Log.Error(convErr, "Failed to get guest Conversion CR", "vm", vm.String())
				return nil
			}
			if conv == nil {
				return nil
			}
			switch conv.Status.Phase {
			case api.PhaseSucceeded:
				step.MarkCompleted()
				step.Progress.Completed = step.Progress.Total
				return nil
			case api.PhaseFailed:
				step.MarkCompleted()
				if conv.Status.Message != "" {
					step.AddError(conv.Status.Message)
				} else {
					step.AddError("Guest conversion failed.")
				}
				return nil
			case api.PhaseCanceled:
				step.MarkCompleted()
				if conv.Status.Message != "" {
					step.AddError(conv.Status.Message)
				} else {
					step.AddError("Guest conversion was canceled.")
				}
				return nil
			case api.PhaseRunning, api.PhasePending:
				return nil
			default:
				return nil
			}
		}
		step.MarkCompleted()
		step.AddError("Guest conversion pod not found")
		return nil
	}

	switch pod.Status.Phase {
	case core.PodSucceeded:
		step.MarkCompleted()
		step.Progress.Completed = step.Progress.Total
		for _, task := range step.Tasks {
			task.Progress.Completed = task.Progress.Total
		}
	case core.PodFailed:
		step.MarkCompleted()
		if failure, ok := errorreporting.ExtractFromPod(pod); ok {
			step.AddError(errorreporting.Format(failure))
		} else {
			step.AddError("Guest conversion failed. See pod logs for details.")
		}
	default:
		if pod.Status.PodIP == "" {
			// we get the progress from the pod and we cannot connect to the pod without PodIP
			break
		}

		useV2vForTransfer, err := r.Plan.ShouldUseV2vForTransfer(vm.Ref)
		switch {
		case err != nil:
			return liberr.Wrap(err)
		case useV2vForTransfer:
			if err := r.updateConversionProgressV2vMonitor(pod, step); err != nil {
				// Just log it. Missing progress is not fatal.
				log.Error(err, "Failed to update conversion progress")
			}
		}
	}

	return nil
}

func (r *Migration) updateConversionProgressV2vMonitor(pod *core.Pod, step *plan.Step) (err error) {
	diskRegex := regexp.MustCompile(`v2v_disk_transfers\{disk_id="(\d+)"\} (\d{1,3}\.?\d*)`)
	url := fmt.Sprintf("http://%s:2112/metrics", pod.Status.PodIP)
	resp, err := http.Get(url)
	switch {
	case err == nil:
		defer func() { _ = resp.Body.Close() }()
	case strings.Contains(err.Error(), "connection refused"):
		return nil
	default:
		return
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return
	}
	matches := diskRegex.FindAllStringSubmatch(string(body), -1)
	if matches == nil {
		return
	}
	someProgress := false
	for _, match := range matches {
		diskNumber, _ := strconv.ParseUint(string(match[1]), 10, 0)
		progress, _ := strconv.ParseFloat(string(match[2]), 64)
		r.Log.Info("Progress update", "disk", diskNumber, "progress", progress, "tasks", step.Tasks)
		if progress > 100 {
			r.Log.Info("Progress seems out of range", "progress", progress)
			progress = 100
		}

		someProgress = someProgress || progress > 0
		if diskNumber > uint64(len(step.Tasks)) {
			r.Log.Info("Ignoring progress update", "disk", diskNumber, "disks count", len(step.Tasks), "step", step.Name)
			continue
		}
		task := step.Tasks[diskNumber-1]
		if step.Name == DiskTransferV2v {
			// Update copy progress if we're in CopyDisksVirtV2V step.
			task.Progress.Completed = int64(float64(task.Progress.Total) * progress / 100)
		}
	}
	step.ReflectTasks()
	if step.Name == ImageConversion && someProgress && r.Source.Provider.Type() == api.VSphere {
		// Disk copying has already started. Transition from
		// ConvertGuest to CopyDisksVirtV2V .
		step.MarkCompleted()
		step.Progress.Completed = step.Progress.Total
		return
	}
	return
}

func (r *Migration) setDataVolumeCheckpoints(vm *plan.VMStatus) (err error) {
	disks, err := r.kubevirt.getDVs(vm)
	if err != nil {
		return
	}
	dvs := make([]cdi.DataVolume, 0)
	for _, disk := range disks {
		dvs = append(dvs, *disk.DataVolume)
	}
	err = r.provider.SetCheckpoints(vm.Ref, vm.Warm.Precopies, dvs, vm.Phase == api.PhaseAddFinalCheckpoint, r.kubevirt.loadHosts)
	if err != nil {
		return
	}
	for i := range dvs {
		err = r.Destination.Update(context.TODO(), &dvs[i])
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}

	return
}

func (r *Migration) updatePopulatorCopyProgress(vm *plan.VMStatus, step *plan.Step) (err error) {
	pvcs, err := r.kubevirt.getPVCs(vm.Ref)
	if err != nil {
		return
	}

	taskSeen := make(map[string]bool)

	for _, pvc := range pvcs {
		if _, ok := pvc.Annotations["lun"]; ok {
			// skip LUNs
			continue
		}
		var task *plan.Task
		var taskName string
		taskName, err = r.builder.GetPopulatorTaskName(pvc)
		if err != nil {
			return
		}

		found := false
		if task, found = step.FindTask(taskName); !found {
			continue
		}

		taskSeen[taskName] = true

		if offloadInfo, offloadErr := r.builder.PopulatorOffloadInfo(pvc); offloadErr != nil {
			r.Log.Info("Failed to get populator offload info", "pvc", pvc.Name, "error", offloadErr)
		} else if len(offloadInfo) > 0 {
			if task.Annotations == nil {
				task.Annotations = make(map[string]string)
			}
			for k, v := range offloadInfo {
				task.Annotations[k] = v
			}
		}

		if pvc.Status.Phase == core.ClaimBound {
			task.Phase = api.StepCompleted
			task.Reason = TransferCompleted
			task.Progress.Completed = task.Progress.Total
			task.MarkCompleted()
			continue
		}

		var transferredBytes int64
		transferredBytes, err = r.builder.PopulatorTransferredBytes(pvc)
		if err != nil {
			return
		}

		percent := float64(transferredBytes/0x100000) / float64(task.Progress.Total)
		newProgress := int64(percent * float64(task.Progress.Total))
		if newProgress == task.Progress.Completed {
			pvcId := string(pvc.UID)
			refreshed := false
			if pod := r.populatorPodForPVC(pvcId, vm.ID); pod != nil {
				refreshed = r.maybeRefreshDownloadCredentials(vm, pvc, pod, func() (bool, error) {
					return r.builder.RefreshPopulatorCredentials(pvc)
				})
			}
			// Skip fail when we just refreshed — the Failed pod may still be
			// terminating while the populator controller starts a replacement.
			// Also skip during cookieRefreshCooldown, or the next reconcile will
			// treat cooldown (refresh returns false) as a hard failure.
			if !refreshed && r.isPopulatorPodFailed(pvcId, vm.ID) && !r.cookieRefreshPending(pvc) {
				return fmt.Errorf("populator pod failed for PVC %s. Please check the pod logs", pvcId)
			}
		}
		task.Progress.Completed = newProgress
	}

	for _, task := range step.Tasks {
		if task.MarkedCompleted() || task.HasError() {
			continue
		}
		if !taskSeen[task.Name] {
			task.AddError("PVC is missing; disk transfer cannot continue")
		}
	}

	step.ReflectTasks()
	return
}

func (r *Migration) populatorPodForPVC(givenPvcId string, vmID string) *core.Pod {
	populatorPods, err := r.kubevirt.getPopulatorPods(vmID)
	if err != nil {
		r.Log.Error(err, "couldn't get the populator pods")
		return nil
	}
	for i := range populatorPods {
		pod := &populatorPods[i]
		if !strings.HasPrefix(pod.Name, PopulatorPodPrefix) {
			continue
		}
		if pod.Name[len(PopulatorPodPrefix):] == givenPvcId {
			return pod
		}
	}
	return nil
}

// Checks if the populator pod failed when the progress didn't change.
// Terminating Failed pods are ignored — credential refresh deletes the pod
// and a replacement may not exist yet.
func (r *Migration) isPopulatorPodFailed(givenPvcId string, vmID string) bool {
	pod := r.populatorPodForPVC(givenPvcId, vmID)
	return pod != nil &&
		pod.Status.Phase == core.PodFailed &&
		pod.DeletionTimestamp == nil
}

// cookieRefreshPending is true within cookieRefreshCooldown after a successful
// credential refresh stamped on obj (DataVolume or PVC).
func (r *Migration) cookieRefreshPending(obj client.Object) bool {
	objMeta, err := apimeta.Accessor(obj)
	if err != nil {
		return false
	}
	anns := objMeta.GetAnnotations()
	if anns == nil {
		return false
	}
	last, err := time.Parse(time.RFC3339, anns[annCookieRefreshedAt])
	if err != nil {
		return false
	}
	return time.Since(last) < cookieRefreshCooldown
}

func (r *Migration) setPopulatorPodsWithLabels(vm *plan.VMStatus, migrationID string) {
	podList, err := r.kubevirt.GetPodsWithLabels(map[string]string{})
	if err != nil {
		return
	}
	for _, pod := range podList.Items {
		if strings.HasPrefix(pod.Name, PopulatorPodPrefix) {
			// it's populator pod
			if _, ok := pod.Labels["migration"]; !ok {
				// un-labeled pod, we need to set it
				err = r.kubevirt.setPopulatorPodLabels(pod, migrationID)
				if err != nil {
					r.Log.Error(err, "couldn't update the Populator pod labels.", "vm", vm.String(), "migration", migrationID, "pod", pod.Name)
					continue
				}
			}
		}
	}
}

// propagateInspectionConcerns maps concerns from an InspectionResult onto the VM
// status as conditions and returns the messages of any blocker concerns (Critical or Error).
func (r *Migration) propagateInspectionConcerns(vm *plan.VMStatus, result *api.InspectionResult) (blockerMessages []string) {
	if result == nil {
		return
	}
	for _, c := range result.Concerns {
		vm.SetCondition(libcnd.Condition{
			Type:     InspectionHasConcerns,
			Status:   libcnd.True,
			Category: c.Category,
			Reason:   c.ID,
			Message:  c.Message,
		})
		if c.Category == libcnd.Critical || c.Category == libcnd.Error {
			blockerMessages = append(blockerMessages, c.Message)
		}
	}
	return
}

// Get an importer pod's failure events from its PVC. Sometimes the very first
// error is different from subsequent ones, so it is useful to try to get them
// all for debugging.
func (r *Migration) failedImporterEvents(pvcName string) (*core.EventList, error) {
	events := &core.EventList{}
	err := r.Destination.List(context.TODO(), events, &client.ListOptions{
		Namespace: r.Plan.Spec.TargetNamespace,
		FieldSelector: fields.AndSelectors(
			fields.OneTermEqualSelector("involvedObject.kind", "PersistentVolumeClaim"),
			fields.OneTermEqualSelector("involvedObject.name", pvcName),
			fields.OneTermEqualSelector("reason", "ErrImportFailed"),
			fields.OneTermEqualSelector("type", "Warning"),
		),
	})
	return events, err
}

// Retrieve the termination message from a pod's first container.
func terminationMessage(pod *core.Pod) (msg string, ok bool) {
	if len(pod.Status.ContainerStatuses) > 0 &&
		pod.Status.ContainerStatuses[0].LastTerminationState.Terminated != nil &&
		pod.Status.ContainerStatuses[0].LastTerminationState.Terminated.ExitCode > 0 {
		msg = pod.Status.ContainerStatuses[0].LastTerminationState.Terminated.Message
		ok = true
	}
	return
}

// maybeRefreshDownloadCredentials rotates short-lived download credentials
// (e.g. Nutanix Prism Central cookies) when an importer/populator pod fails
// with an auth error, stamps a cooldown annotation on obj, and deletes the pod
// so the controller recreates it with the updated secret.
func (r *Migration) maybeRefreshDownloadCredentials(
	vm *plan.VMStatus,
	obj client.Object,
	pod *core.Pod,
	refresh func() (bool, error),
) bool {
	if !isImportAuthFailure(pod) {
		return false
	}
	if r.cookieRefreshPending(obj) {
		return false
	}

	refreshed, err := refresh()
	if err != nil {
		log.Error(err, "Failed to refresh download credentials.", "vm", vm.String())
		return false
	}
	if !refreshed {
		return false
	}

	key := client.ObjectKeyFromObject(obj)
	fresh := obj.DeepCopyObject().(client.Object)
	if err = r.Destination.Get(context.TODO(), key, fresh); err != nil {
		log.Error(err, "Failed to get object after credential refresh.", "object", key)
		return false
	}
	freshMeta, err := apimeta.Accessor(fresh)
	if err != nil {
		return false
	}
	anns := freshMeta.GetAnnotations()
	if anns == nil {
		anns = map[string]string{}
	}
	anns[annCookieRefreshedAt] = time.Now().UTC().Format(time.RFC3339)
	freshMeta.SetAnnotations(anns)
	if err = r.Destination.Update(context.TODO(), fresh); err != nil {
		log.Error(err, "Failed to annotate after credential refresh.", "object", key)
		return false
	}
	if err = r.Destination.Delete(context.TODO(), pod); err != nil && !k8serr.IsNotFound(err) {
		log.Error(err, "Failed to restart after credential refresh.",
			"pod", path.Join(pod.Namespace, pod.Name),
			"object", key)
		return false
	}
	log.Info("Restarted after credential refresh.",
		"pod", path.Join(pod.Namespace, pod.Name),
		"object", key,
		"vm", vm.String())
	return true
}

func isImportAuthFailure(pod *core.Pod) bool {
	msg, ok := importFailureMessage(pod)
	if !ok {
		return false
	}
	return strings.Contains(msg, "got 401") ||
		strings.Contains(msg, "401 Unauthorized") ||
		strings.Contains(msg, "status code 401") ||
		strings.Contains(msg, "status=401")
}

func importFailureMessage(pod *core.Pod) (msg string, ok bool) {
	if msg, ok = terminationMessage(pod); ok {
		return
	}
	if len(pod.Status.ContainerStatuses) == 0 {
		return
	}
	terminated := pod.Status.ContainerStatuses[0].State.Terminated
	if terminated != nil && terminated.ExitCode > 0 {
		return terminated.Message, true
	}
	return
}

// Return whether the pod has failed and restarted too many times.
func restartLimitExceeded(pod *core.Pod) (exceeded bool) {
	if len(pod.Status.ContainerStatuses) == 0 {
		return
	}
	cs := pod.Status.ContainerStatuses[0]
	exceeded = int(cs.RestartCount) > settings.Settings.ImporterRetry
	return
}
