package vsphere

import (
	"context"
	"errors"
	"fmt"
	liburl "net/url"
	"strings"
	"time"

	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	planapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/plan/util"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libutil "github.com/kubev2v/forklift/pkg/lib/util"
	libvsphere "github.com/kubev2v/forklift/pkg/lib/vsphere"
	"github.com/kubev2v/forklift/pkg/settings"
	"github.com/kubev2v/forklift/pkg/storage/resolver"
	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/fault"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/vapi/rest"
	"github.com/vmware/govmomi/vapi/tags"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
	core "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	k8sclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	snapshotName           = "forklift-migration-precopy"
	snapshotDesc           = "Forklift Operator warm migration precopy"
	taskType               = "Task"
	createSnapshotTaskName = "vim.VirtualMachine.createSnapshot"
	removeSnapshotTaskName = "vim.vm.Snapshot.remove"
)

// snapshotQueryTimeout bounds the snapshot queries so a stalled
// vCenter cannot block the bounded final removal wait.
// A var so tests can force the deadline.
var snapshotQueryTimeout = time.Minute

var ErrTaskNotFound = errors.New("not found")
var ErrTaskNotFoundPropSet = errors.New("not found property set")
var ErrTaskValueNotFound = errors.New("no task value found for task")

// errNoSnapshotId means the precopy has no snapshot id and the removal
// cannot be confirmed. The bounded wait in the plan controller decides.
var errNoSnapshotId = errors.New("no snapshot id recorded for the precopy; snapshot removal cannot be confirmed")

// RemoveSnapshotErrored is returned when the removal task ended with an
// error. The snapshot tree decides if the wait can end.
type RemoveSnapshotErrored struct {
	// Removal task id.
	TaskId string
	// Task error message.
	Message string
}

func (e *RemoveSnapshotErrored) Error() string {
	return fmt.Sprintf("snapshot removal task %s ended in error: %s", e.TaskId, e.Message)
}

// errWarmSnapshotNotReady means vCenter does not yet expose this create's precopy.
// Soft-retry in CheckSnapshotReady. Other errors are propagated.
var errWarmSnapshotNotReady = errors.New("warm snapshot not ready on vCenter")

// vSphere VM Client
type Client struct {
	*plancontext.Context
	client      *govmomi.Client
	restClient  *rest.Client
	hostClients map[string]*govmomi.Client
}

// Create a VM snapshot and return its ID.
func (r *Client) CreateSnapshot(vmRef ref.Ref, hostsFunc util.HostsFunc) (snapshotId string, creationTaskId string, err error) {
	r.Log.V(1).Info("Creating snapshot", "vmRef", vmRef)
	vm, err := r.getVM(vmRef, hostsFunc)
	if err != nil {
		return
	}

	// Check if there's already a running CreateSnapshot task - prevents duplicates
	if existingTaskId := r.findRunningSnapshotTask(vmRef, vm, hostsFunc, createSnapshotTaskName); existingTaskId != "" {
		return "", existingTaskId, nil
	}

	task, err := vm.CreateSnapshot(context.TODO(), snapshotName, snapshotDesc, false, true)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}

	creationTaskId = task.Reference().Value
	return "", creationTaskId, nil
}

// Check if there's already a running CreateSnapshot task on the VM to prevent duplicates
func (r *Client) findRunningSnapshotTask(vmRef ref.Ref, vm *object.VirtualMachine, hosts util.HostsFunc, snapshotTaskName string) string {
	// Get the ESXi client
	client, err := r.getClientFromVmRef(context.TODO(), vmRef, hosts)
	if err != nil {
		return ""
	}

	// Create property collector
	pc := property.DefaultCollector(client)
	pc, err = pc.Create(context.TODO())
	if err != nil {
		return ""
	}
	//nolint:errcheck
	defer pc.Destroy(context.TODO())

	// Get VM recent tasks
	var vmObj mo.VirtualMachine
	err = pc.RetrieveOne(context.TODO(), vm.Reference(), []string{"recentTask"}, &vmObj)
	if err != nil {
		return ""
	}

	// Check for running CreateSnapshot tasks
	for _, taskRef := range vmObj.RecentTask {
		var task mo.Task
		err = pc.RetrieveOne(context.TODO(), taskRef, []string{"info"}, &task)
		if err != nil {
			continue
		}
		// Check if this is a running CreateSnapshot task
		if task.Info.Name == snapshotTaskName &&
			(task.Info.State == types.TaskInfoStateRunning || task.Info.State == types.TaskInfoStateQueued) {
			return taskRef.Value
		}
	}

	return ""
}

// Remove a VM snapshot.
func (r *Client) RemoveSnapshot(vmRef ref.Ref, snapshot string, hosts util.HostsFunc) (taskId string, err error) {
	r.Log.V(1).Info("RemoveSnapshot",
		"vmRef", vmRef,
		"snapshot", snapshot)
	vm, err := r.getVM(vmRef, hosts)
	if err != nil {
		return
	}
	// Check if there's already a running remove snapshot task - prevents duplicates
	if existingTaskId := r.findRunningSnapshotTask(vmRef, vm, hosts, removeSnapshotTaskName); existingTaskId != "" {
		return existingTaskId, nil
	}
	// Skip when Precopy.Snapshot is unset. Name fallback would remove the wrong snapshot.
	if strings.TrimSpace(snapshot) == "" {
		return "", nil
	}
	// Stored id is a vCenter MoRef. Map it to one valid on this VM's client (often ESXi).
	removeId, err := snapshotIDOnClient(vm, snapshot)
	if err != nil {
		return "", liberr.Wrap(err)
	}
	r.Log.Info("Removing snapshot",
		"vmRef", vmRef,
		"snapshot", removeId,
		"children", false)

	task, err := vm.RemoveSnapshot(context.TODO(), removeId, false, ptr.To(true))
	if err != nil {
		return "", liberr.Wrap(err)
	}
	return task.Reference().Value, nil
}

// Set DataVolume checkpoints.
func (r *Client) SetCheckpoints(vmRef ref.Ref, precopies []planapi.Precopy, datavolumes []cdi.DataVolume, final bool, hosts util.HostsFunc) (err error) {
	n := len(precopies)
	var previous planapi.Precopy
	current := precopies[n-1]
	if n >= 2 {
		previous = precopies[n-2]
	}

	// Remap the stored vCenter MoRef to one the transfer client understands
	// (often ESXi when Host CRs are present). Deep inspection still uses Precopy.Snapshot.
	currentCheckpoint, err := r.checkpointIDForTransfer(vmRef, current.Snapshot, hosts)
	if err != nil {
		return err
	}

	r.Log.V(1).Info("SetCheckpoint",
		"vmRef", vmRef,
		"precopies", precopies,
		"datavolumes", datavolumes,
		"final", final,
		"current", current.Snapshot,
		"currentCheckpoint", currentCheckpoint,
		"previous", previous.Snapshot)

	changeIds := previous.DeltaMap()
	for i := range datavolumes {
		dv := &datavolumes[i]
		alreadyExists := false
		for _, checkpoint := range dv.Spec.Checkpoints {
			if checkpoint.Current == currentCheckpoint {
				r.Log.V(1).Info("Snapshot already exists in DataVolume checkpoints list", "vmRef", vmRef, "DataVolume", dv.Name, "checkpoints", dv.Spec.Checkpoints)
				alreadyExists = true
				break
			}
		}
		if !alreadyExists {
			dv.Spec.Checkpoints = append(dv.Spec.Checkpoints, cdi.DataVolumeCheckpoint{
				Current:  currentCheckpoint,
				Previous: changeIds[dv.Spec.Source.VDDK.BackingFile],
			})
		}
		dv.Spec.FinalCheckpoint = final
	}
	return
}

// Get the power state of the VM.
func (r *Client) PowerState(vmRef ref.Ref) (state planapi.VMPowerState, err error) {
	vm, err := r.getVM(vmRef, nullableHosts)
	if err != nil {
		return
	}
	powerState, err := vm.PowerState(context.TODO())
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	switch powerState {
	case types.VirtualMachinePowerStatePoweredOn:
		state = planapi.VMPowerStateOn
	case types.VirtualMachinePowerStatePoweredOff:
		state = planapi.VMPowerStateOff
	default:
		state = planapi.VMPowerStateUnknown
	}
	return
}

// Power on the VM.
func (r *Client) PowerOn(vmRef ref.Ref) (err error) {
	vm, err := r.getVM(vmRef, nullableHosts)
	if err != nil {
		return
	}
	powerState, err := vm.PowerState(context.TODO())
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	if powerState != types.VirtualMachinePowerStatePoweredOn {
		_, err = vm.PowerOn(context.TODO())
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
	}
	return
}

// Power off the VM. Requires guest tools to be installed.
func (r *Client) PowerOff(vmRef ref.Ref) (err error) {
	vm, err := r.getVM(vmRef, nullableHosts)
	if err != nil {
		return
	}
	powerState, err := vm.PowerState(context.TODO())
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	if powerState == types.VirtualMachinePowerStatePoweredOff {
		return nil
	}
	err = vm.ShutdownGuest(context.TODO())
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	return
}

// Determine whether the VM has been powered off.
func (r *Client) PoweredOff(vmRef ref.Ref) (poweredOff bool, err error) {
	vm, err := r.getVM(vmRef, nullableHosts)
	if err != nil {
		return
	}
	powerState, err := vm.PowerState(context.TODO())
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	poweredOff = powerState == types.VirtualMachinePowerStatePoweredOff
	return
}

// Close the connection to the vSphere API.
func (r *Client) Close() {
	if r.client != nil {
		_ = r.client.Logout(context.TODO())
		r.client.CloseIdleConnections()
		r.client = nil
	}
	if r.restClient != nil {
		_ = r.restClient.Logout(context.TODO())
		r.restClient = nil
	}
	for _, client := range r.hostClients {
		_ = client.Logout(context.TODO())
		client.CloseIdleConnections()
	}
	r.hostClients = nil
}

// Finalize is called in a goroutine after all VMs in the plan have completed.
// If tagging is enabled, it attaches a vSphere tag to every successfully migrated source VM.
// All errors are logged only; they must not affect the already-completed migration.
func (c *Client) Finalize(vms []*planapi.VMStatus, planName string) {
	defer func() {
		if r := recover(); r != nil {
			c.Log.Info("Recovered from panic in Finalize", "err", r)
		}
	}()

	// Skip for standalone ESXi — tagging requires vCenter.
	if c.Source.Provider.Spec.Settings[v1beta1.SDK] == v1beta1.ESXI {
		c.Log.V(1).Info("Skipping post-migration tagging for standalone ESXi provider")
		return
	}

	// Early filter — before opening any connection, check if there's work to do.
	var succeeded []*planapi.VMStatus
	for _, vm := range vms {
		if vm.HasCondition(v1beta1.ConditionSucceeded) {
			succeeded = append(succeeded, vm)
		}
	}

	if len(succeeded) == 0 {
		c.Log.V(1).Info("No VMs succeeded — skipping post-migration tagging")
		return
	}

	if !settings.Settings.PostMigrationTaggingEnabled {
		c.Log.V(1).Info("Post-migration tagging is disabled")
		return
	}

	// Verify REST client is available.
	if c.restClient == nil {
		c.Log.Error(nil, "REST client not initialized — cannot perform post-migration tagging")
		return
	}

	c.finalizeTagMigrated(context.TODO(), succeeded)
}

// finalizeTagMigrated idempotently ensures the configured category and tag exist,
// then attaches the tag to all succeeded VMs in a batch API call.
// Assumes vms contains only succeeded VMs (filtered by Finalize).
func (c *Client) finalizeTagMigrated(ctx context.Context, vms []*planapi.VMStatus) {
	if len(vms) == 0 {
		return
	}

	tagManager := tags.NewManager(c.restClient)
	tagID, err := c.ensureTag(ctx, tagManager)
	if err != nil {
		c.Log.Error(err, "Failed to ensure post-migration tag exists")
		return
	}

	// Build the list of VM morefs.
	var refs []types.ManagedObjectReference
	for _, vm := range vms {
		refs = append(refs, types.ManagedObjectReference{
			Type:  "VirtualMachine",
			Value: vm.ID,
		})
	}

	// Batch-attach the tag. This is idempotent: if a VM is already tagged, it's a no-op.
	// AttachTagToMultipleObjects was added in vSphere 6.5.
	err = tagManager.AttachTagToMultipleObjects(ctx, tagID, refsToMoReferences(refs))
	if err != nil {
		c.Log.Error(err, "Failed to batch-attach post-migration tag", "count", len(refs))
		return
	}

	c.Log.Info("Attached post-migration tag to migrated VMs",
		"category", settings.Settings.PostMigrationTagCategory,
		"tag", settings.Settings.PostMigrationTagName,
		"count", len(refs))
}

// ensureTag guarantees the configured category and tag exist in vSphere and
// returns the tag URN. Creates category/tag if absent.
// Safe to call concurrently — handles create races via list-after-create-failure.
func (c *Client) ensureTag(ctx context.Context, tagManager *tags.Manager) (string, error) {
	categoryName := settings.Settings.PostMigrationTagCategory
	tagName := settings.Settings.PostMigrationTagName

	categoryID, err := c.resolveOrCreateTagCategory(ctx, tagManager, categoryName)
	if err != nil {
		return "", err
	}

	return c.resolveOrCreateTag(ctx, tagManager, categoryID, tagName)
}

// resolveOrCreateTagCategory ensures the tag category exists and returns its ID.
// Safe to call concurrently — handles create races via get-after-create-failure.
func (c *Client) resolveOrCreateTagCategory(ctx context.Context, tagManager *tags.Manager, categoryName string) (string, error) {
	cat, err := tagManager.GetCategory(ctx, categoryName)
	if err != nil {
		if !rest.IsStatusError(err, 404) {
			return "", liberr.Wrap(err, "category", categoryName)
		}
		// Category doesn't exist — create it.
		categoryID, err := tagManager.CreateCategory(ctx, &tags.Category{
			Name:            categoryName,
			Cardinality:     "MULTIPLE",
			AssociableTypes: []string{"VirtualMachine"},
		})
		if err != nil {
			// Create can fail with 400 if another caller created it concurrently.
			cat, getErr := tagManager.GetCategory(ctx, categoryName)
			if getErr != nil {
				return "", liberr.Wrap(err, "category", categoryName)
			}
			return cat.ID, nil
		}
		return categoryID, nil
	}
	return cat.ID, nil
}

// resolveOrCreateTag ensures the tag exists in the category and returns its ID.
// Safe to call concurrently — handles create races via list-after-create-failure.
func (c *Client) resolveOrCreateTag(ctx context.Context, tagManager *tags.Manager, categoryID, tagName string) (string, error) {
	// Only create after successful list confirms absence.
	existingTags, err := tagManager.GetTagsForCategory(ctx, categoryID)
	if err != nil {
		// List failure is fatal — cannot determine if tag exists.
		return "", liberr.Wrap(err, "category", categoryID)
	}
	for _, t := range existingTags {
		if t.Name == tagName {
			return t.ID, nil
		}
	}

	// Tag confirmed absent — create it.
	tagID, err := tagManager.CreateTag(ctx, &tags.Tag{
		Name:       tagName,
		CategoryID: categoryID,
	})
	if err != nil {
		// Create can fail with 400 if another caller created it concurrently.
		existingTags, getErr := tagManager.GetTagsForCategory(ctx, categoryID)
		if getErr != nil {
			return "", liberr.Wrap(err, "tag", tagName)
		}
		for _, t := range existingTags {
			if t.Name == tagName {
				return t.ID, nil
			}
		}
		return "", liberr.Wrap(err, "tag", tagName)
	}

	return tagID, nil
}

// refsToMoReferences converts []ManagedObjectReference to []mo.Reference.
// ManagedObjectReference implements mo.Reference via its Reference() method.
func refsToMoReferences(refs []types.ManagedObjectReference) []mo.Reference {
	result := make([]mo.Reference, len(refs))
	for i := range refs {
		result[i] = refs[i]
	}
	return result
}

func (r *Client) PreTransferActions(vmRef ref.Ref) (ready bool, err error) {
	ready = true
	return
}

// Get a mapping of disks and change IDs for a given snapshot.
func (r *Client) GetSnapshotDeltas(vmRef ref.Ref, snapshotId string, hosts util.HostsFunc) (changeIdMapping map[string]string, err error) {
	// Read deltas via the provider URL client so a stored vCenter MoRef resolves.
	// snapshotIDOnClient also covers in-flight plans that still hold an ESXi MoRef.
	vm, err := r.getProviderVM(context.TODO(), vmRef)
	if err != nil {
		return
	}
	resolvedId, resolveErr := snapshotIDOnClient(vm, snapshotId)
	if resolveErr != nil {
		err = liberr.Wrap(resolveErr, "vm", vm.Reference().Value, "snapshot", snapshotId)
		return
	}
	snapshotId = resolvedId

	var snapshot mo.VirtualMachineSnapshot
	err = vm.Properties(
		context.TODO(),
		types.ManagedObjectReference{Type: "VirtualMachineSnapshot", Value: snapshotId},
		[]string{"config.hardware.device"},
		&snapshot)
	if err != nil {
		err = liberr.Wrap(err, "vm", vm.Reference().Value, "snapshot", snapshotId)
		return
	}

	changeIdMapping = make(map[string]string)
	for _, device := range snapshot.Config.Hardware.Device {
		vDevice := device.GetVirtualDevice()
		switch dev := vDevice.Backing.(type) {
		case *types.VirtualDiskFlatVer2BackingInfo:
			changeIdMapping[trimBackingFileName(dev.FileName)] = dev.ChangeId
		case *types.VirtualDiskSparseVer2BackingInfo:
			changeIdMapping[trimBackingFileName(dev.FileName)] = dev.ChangeId
		case *types.VirtualDiskRawDiskMappingVer1BackingInfo:
			changeIdMapping[trimBackingFileName(dev.FileName)] = dev.ChangeId
		case *types.VirtualDiskRawDiskVer2BackingInfo:
			changeIdMapping[trimBackingFileName(dev.DescriptorFileName)] = dev.ChangeId
		}
	}

	r.Log.V(1).Info("GetSnapshotDeltas",
		"vmRef", vmRef,
		"snapshot", snapshotId,
		"deltas", changeIdMapping)

	return
}

// Check if a snapshot is removed. Unless the removal task reports
// success the snapshot tree decides. Snapshots from other tools do
// not block the wait.
func (r *Client) CheckSnapshotRemove(vmRef ref.Ref, precopy planapi.Precopy, hosts util.HostsFunc) (bool, error) {
	r.Log.Info("Check Snapshot Remove", "vmRef", vmRef, "precopy", precopy)

	// Bound the remote calls so a stalled endpoint cannot block the
	// bounded final removal wait.
	ctx, cancel := context.WithTimeout(context.TODO(), snapshotQueryTimeout)
	defer cancel()

	var taskErr *RemoveSnapshotErrored
	if strings.TrimSpace(precopy.RemoveTaskId) == "" {
		// No removal task recorded. The snapshot tree decides.
		r.Log.Info("Snapshot removal task id not recorded, checking the snapshot tree", "vmRef", vmRef)
	} else {
		taskInfo, err := r.getTaskById(ctx, vmRef, precopy.RemoveTaskId, hosts)
		if err == nil {
			switch taskInfo.State {
			case types.TaskInfoStateSuccess:
				r.Log.Info("Snapshot removal task succeeded",
					"vmRef", vmRef, "taskId", precopy.RemoveTaskId)
				return true, nil
			case types.TaskInfoStateError:
				// The task failed. The tree decides if the wait can end.
				taskErr = &RemoveSnapshotErrored{
					TaskId:  precopy.RemoveTaskId,
					Message: taskInfo.Error.LocalizedMessage,
				}
				r.Log.Info("Snapshot removal task errored, checking the snapshot tree",
					"vmRef", vmRef, "taskId", precopy.RemoveTaskId, "taskError", taskErr.Message)
			default:
				// Queued or running. A healthy consolidation can take a long time.
				r.Log.Info("Snapshot removal task still running",
					"vmRef", vmRef, "taskId", precopy.RemoveTaskId, "taskState", taskInfo.State)
				return false, nil
			}
		} else {
			notFound := errors.Is(err, ErrTaskNotFound) ||
				errors.Is(err, ErrTaskNotFoundPropSet) ||
				errors.Is(err, ErrTaskValueNotFound) ||
				fault.Is(err, &types.ManagedObjectNotFound{}) ||
				fault.Is(err, &types.InvalidArgument{})
			if !notFound {
				// The query timed out. Retry instead of failing the wait.
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
					r.Log.Info("Snapshot removal check timed out, will retry",
						"vmRef", vmRef, "taskId", precopy.RemoveTaskId, "error", err)
					return false, nil
				}
				return false, liberr.Wrap(err)
			}
			// The task record is gone or cannot be resolved. The tree decides.
			r.Log.V(2).Info("Snapshot removal task not found, checking the snapshot tree",
				"vmRef", vmRef, "taskId", precopy.RemoveTaskId, "error", err)
		}
	}

	// Ask vCenter directly for the snapshot tree and the consolidation state.
	ready, queryErr := r.snapshotRemoved(ctx, vmRef, precopy.Snapshot)
	if queryErr == nil {
		if taskErr != nil {
			// Report the task error. Readiness comes from the tree.
			return ready, taskErr
		}
		return ready, nil
	}
	if errors.Is(queryErr, errNoSnapshotId) {
		// Cannot confirm. Do not fall back to the inventory check.
		if taskErr != nil {
			return false, taskErr
		}
		return false, queryErr
	}

	// Fall back to the cached inventory. An unconfirmed snapshot stays
	// retryable, the caller waits and tries again.
	r.Log.Info("Direct snapshot query failed, falling back to cached inventory",
		"vmRef", vmRef, "error", queryErr)
	vm := &model.VM{}
	if err := r.Source.Inventory.Find(vm, vmRef); err != nil {
		return false, liberr.Wrap(err)
	}
	r.Log.Info("Snapshot removal cached-inventory check",
		"vmRef", vmRef, "snapshot", vm.Snapshot.ID, "consolidationNeeded", vm.ConsolidationNeeded)
	ready = vm.Snapshot.ID == "" && !vm.ConsolidationNeeded
	if taskErr != nil {
		// Report the task error alongside the fallback verdict.
		return ready, taskErr
	}
	return ready, nil
}

// snapshotRemoved queries vCenter for the snapshot tree and consolidation
// state. Ready when the precopy snapshot is gone and no consolidation is
// pending. An empty snapshot id is an error.
func (r *Client) snapshotRemoved(ctx context.Context, vmRef ref.Ref, snapshotId string) (ready bool, err error) {
	if strings.TrimSpace(snapshotId) == "" {
		return false, errNoSnapshotId
	}
	vm, err := r.getProviderVM(ctx, vmRef)
	if err != nil {
		return false, err
	}
	var props mo.VirtualMachine
	err = vm.Properties(
		ctx,
		vm.Reference(),
		[]string{"snapshot", "runtime.consolidationNeeded"},
		&props)
	if err != nil {
		return false, liberr.Wrap(err, "vm", vmRef.String())
	}

	nodes := snapshotTreeNodes(props.Snapshot)
	consolidationNeeded := props.Runtime.ConsolidationNeeded != nil && *props.Runtime.ConsolidationNeeded
	r.Log.Info("Snapshot removal direct query",
		"vmRef", vmRef,
		"snapshot", snapshotId,
		"snapshotTree", nodes,
		"consolidationNeeded", consolidationNeeded)

	for _, node := range nodes {
		// Match the stored MoRef. Also match the precopy name so a plan
		// holding a host-local MoRef is still recognized.
		if node.id == snapshotId || node.name == snapshotName {
			// The precopy snapshot is still present.
			return false, nil
		}
	}
	// Only foreign snapshots remain.
	return !consolidationNeeded, nil
}

type snapshotTreeNode struct {
	id   string
	name string
}

// snapshotTreeNodes collects the MoRefs and names of all snapshots in the
// snapshot tree.
func snapshotTreeNodes(info *types.VirtualMachineSnapshotInfo) (nodes []snapshotTreeNode) {
	var walk func(tree []types.VirtualMachineSnapshotTree)
	walk = func(tree []types.VirtualMachineSnapshotTree) {
		for _, node := range tree {
			nodes = append(nodes, snapshotTreeNode{id: node.Snapshot.Value, name: node.Name})
			walk(node.ChildSnapshotList)
		}
	}
	if info != nil {
		walk(info.RootSnapshotList)
	}
	return
}

// Check if a snapshot is ready to transfer.
func (r *Client) CheckSnapshotReady(vmRef ref.Ref, precopy planapi.Precopy, hosts util.HostsFunc) (ready bool, snapshotId string, err error) {
	r.Log.Info("Check Snapshot Ready", "vmRef", vmRef, "precopy", precopy)
	taskInfo, err := r.getTaskById(context.TODO(), vmRef, precopy.CreateTaskId, hosts)
	if err != nil {
		return false, "", liberr.Wrap(err)
	}
	ready, err = r.checkTaskStatus(taskInfo)
	if err != nil {
		return false, "", liberr.Wrap(err)
	}
	if !ready {
		// Task is not finished retry
		return false, "", nil
	}
	if taskInfo.Result == nil {
		// Empty result so the task did not finish retry
		return false, "", nil
	}
	// ESXi create returns host-local MoRefs. Store the vCenter MoRef instead
	// so deep inspection / CDI can open the snapshot.
	snapshotId, err = r.providerSnapshotMoref(vmRef)
	if err != nil {
		if errors.Is(err, errWarmSnapshotNotReady) {
			r.Log.Info("Warm snapshot not yet visible on vCenter, will retry",
				"vmRef", vmRef,
				"error", err)
			return false, "", nil
		}
		return false, "", liberr.Wrap(err)
	}
	return true, snapshotId, nil
}

func (r *Client) checkTaskStatus(taskInfo *types.TaskInfo) (ready bool, err error) {
	switch taskInfo.State {
	case types.TaskInfoStateSuccess:
		return true, nil
	case types.TaskInfoStateError:
		return false, fmt.Errorf("error cheking task status: %s", taskInfo.Error.LocalizedMessage)
	default:
		return false, nil
	}
}

func (r *Client) getClientFromVmRef(ctx context.Context, vmRef ref.Ref, hosts util.HostsFunc) (client *vim25.Client, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		return nil, liberr.Wrap(err, "vm", vmRef.String())
	}
	return r.getClient(ctx, vm, hosts)
}

func (r *Client) getTaskById(ctx context.Context, vmRef ref.Ref, taskId string, hosts util.HostsFunc) (*types.TaskInfo, error) {
	r.Log.V(1).Info("Get task by id", "taskId", taskId, "vmRef", vmRef)

	// Get the ESXi client for the haTasks
	client, err := r.getClientFromVmRef(ctx, vmRef, hosts)
	if err != nil {
		return nil, err
	}
	// Create a collector to receive the tasks
	pc := property.DefaultCollector(client)
	pc, err = pc.Create(ctx)
	if err != nil {
		return nil, err
	}
	//nolint:errcheck
	defer pc.Destroy(ctx)

	// Retrieve the task from ESXi host
	taskRef := types.ManagedObjectReference{
		Type:  taskType,
		Value: taskId,
	}
	var content []types.ObjectContent
	err = pc.RetrieveOne(ctx, taskRef, []string{"info"}, &content)
	if err != nil {
		return nil, err
	}
	if len(content) == 0 {
		return nil, fmt.Errorf("task %s %w", taskId, ErrTaskNotFound)
	}
	if len(content[0].PropSet) == 0 {
		return nil, fmt.Errorf("task %s %w", taskId, ErrTaskNotFoundPropSet)
	}
	if content[0].PropSet[0].Val == nil {
		return nil, fmt.Errorf("%w %s", ErrTaskValueNotFound, taskId)
	}
	task := content[0].PropSet[0].Val.(types.TaskInfo)
	return &task, nil
}

func (r *Client) getClient(ctx context.Context, vm *model.VM, hosts util.HostsFunc) (client *vim25.Client, err error) {
	if useV2vForTransfer, vErr := r.Plan.ShouldUseV2vForTransfer(ref.Ref{ID: vm.ID}); vErr == nil && useV2vForTransfer {
		// when virt-v2v runs the migration, forklift-controller should interact only
		// with the component that serves the SDK endpoint of the provider
		client = r.client.Client
		return
	}

	if r.Source.Provider.Spec.Settings[v1beta1.SDK] == v1beta1.ESXI {
		// when migrating from ESXi host, we use the client of the SDK endpoint of the provider,
		// there's no need in a different client (the ESXi host is the only component involved in the migration)
		client = r.client.Client
		return
	}

	host := &model.Host{}
	if err = r.Source.Inventory.Get(host, vm.Host); err != nil {
		err = liberr.Wrap(err, "host", vm.Host)
		return
	}

	if cachedClient, found := r.hostClients[host.ID]; found {
		// return the cached client for the ESXi host
		client = cachedClient.Client
		return
	}

	if hostMap, hostsErr := hosts(); hostsErr == nil {
		if hostDef, found := hostMap[host.ID]; found {
			// create a new client for the ESXi host we are going to transfer the disk(s) from, and cache it
			client, err = r.getHostClient(ctx, hostDef, host)
		} else {
			// there is no network defined for the ESXi host, so we will transfer the disk(s) from vCenter and
			// thus there is no need in a client for the ESXi host but we use the client for vCenter instead
			client = r.client.Client
		}
	} else {
		err = liberr.Wrap(hostsErr)
	}
	return
}

func (r *Client) getHostClient(ctx context.Context, hostDef *v1beta1.Host, host *model.Host) (client *vim25.Client, err error) {
	ref := hostDef.Spec.Secret
	secret := &core.Secret{}
	err = r.Get(
		ctx,
		k8sclient.ObjectKey{
			Namespace: ref.Namespace,
			Name:      ref.Name,
		},
		secret)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	// Same fallback as the host controller and builder: the host secret's
	// own values, with missing keys filled from the source provider secret
	// for ESXi endpoint providers (vCenter credentials cannot authenticate
	// to ESXi). The stored secret is left unchanged.
	connectionSecret := secret
	if r.Source.Provider.Spec.Settings[v1beta1.SDK] == v1beta1.ESXI {
		connectionSecret = libutil.SecretWithFallback(secret, r.Source.Secret, "user", "password", "insecureSkipVerify")
	}
	// Ready can be stale (a cached status), so the binding is
	// re-verified against the current state before the credentials are used.
	if bErr := model.CheckHostBinding(hostDef, r.Source.Provider, secret, host); bErr != nil {
		err = liberr.Wrap(bErr, "the Host binding is not valid; refusing to use the Host credentials")
		return
	}

	rawURL := "https://" + formatHostAddress(hostDef.Spec.IpAddress) + "/sdk"
	hostClient, err := libvsphere.ConnectProvider(
		ctx,
		rawURL,
		string(connectionSecret.Data["user"]),
		string(connectionSecret.Data["password"]),
		host.Thumbprint,
		connectionSecret)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}

	if r.hostClients == nil {
		r.hostClients = make(map[string]*govmomi.Client)
	}
	r.hostClients[host.ID] = hostClient
	client = hostClient.Client
	return
}

// Get the VM by ref.
func (r *Client) getVM(vmRef ref.Ref, hosts util.HostsFunc) (vsphereVm *object.VirtualMachine, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}

	client, err := r.getClient(context.TODO(), vm, hosts)
	if err != nil {
		return
	}
	return r.virtualMachine(context.TODO(), vm, client)
}

// getProviderVM returns the VM on the provider URL client (vCenter, or ESXi if that is the provider).
func (r *Client) getProviderVM(ctx context.Context, vmRef ref.Ref) (*object.VirtualMachine, error) {
	vm := &model.VM{}
	if err := r.Source.Inventory.Find(vm, vmRef); err != nil {
		return nil, liberr.Wrap(err, "vm", vmRef.String())
	}
	return r.virtualMachine(ctx, vm, r.client.Client)
}

// providerSnapshotMoref returns the warm precopy MoRef from the provider URL client (vCenter).
// Previous precopy is removed before the next create, so name lookup is enough.
func (r *Client) providerSnapshotMoref(vmRef ref.Ref) (string, error) {
	vm, err := r.getProviderVM(context.TODO(), vmRef)
	if err != nil {
		return "", err
	}
	ref, err := vm.FindSnapshot(context.TODO(), snapshotName)
	if err != nil {
		if isSnapshotAbsentError(err) {
			return "", fmt.Errorf("%w: %v", errWarmSnapshotNotReady, err)
		}
		return "", liberr.Wrap(err)
	}
	return ref.Value, nil
}

// isSnapshotAbsentError is true only for govmomi FindSnapshot absence messages
// for our precopy snapshot name. Other "not found" errors must propagate.
func isSnapshotAbsentError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return msg == "no snapshots for this VM" ||
		msg == fmt.Sprintf("snapshot %q not found", snapshotName)
}

// checkpointIDForTransfer remaps a stored precopy MoRef to one valid on the
// transfer client (ESXi when a Host CR exists). Empty input is returned as-is.
func (r *Client) checkpointIDForTransfer(vmRef ref.Ref, snapshot string, hosts util.HostsFunc) (string, error) {
	if strings.TrimSpace(snapshot) == "" {
		return snapshot, nil
	}
	vm, err := r.getVM(vmRef, hosts)
	if err != nil {
		return "", liberr.Wrap(err)
	}
	id, err := snapshotIDOnClient(vm, snapshot)
	if err != nil {
		return "", liberr.Wrap(err, "vmRef", vmRef.String(), "snapshot", snapshot)
	}
	return id, nil
}

// snapshotIDOnClient resolves snapshotId on vm's client. If the stored vCenter MoRef
// is unknown there (ESXi), looks up forklift-migration-precopy by name instead.
// Empty id returns an error so callers do not silently pick up an unrelated precopy.
func snapshotIDOnClient(vm *object.VirtualMachine, snapshotId string) (string, error) {
	if strings.TrimSpace(snapshotId) == "" {
		return "", fmt.Errorf("empty snapshot id")
	}
	if _, err := vm.FindSnapshot(context.TODO(), snapshotId); err == nil {
		return snapshotId, nil
	}
	ref, err := vm.FindSnapshot(context.TODO(), snapshotName)
	if err != nil {
		return "", err
	}
	return ref.Value, nil
}

func (r *Client) virtualMachine(ctx context.Context, vm *model.VM, client *vim25.Client) (vsphereVm *object.VirtualMachine, err error) {
	searchIndex := object.NewSearchIndex(client)
	uuid := vm.InstanceUUID
	useInstanceUUID := uuid != ""
	if !useInstanceUUID {
		uuid = vm.UUID
	}
	vsphereRef, err := searchIndex.FindByUuid(ctx, nil, uuid, true, ptr.To(useInstanceUUID))
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	if vsphereRef == nil {
		err = liberr.New(
			fmt.Sprintf(
				"VM %s/%s source lookup failed",
				vm.ID, vm.Name))
		return
	}
	vsphereVm = object.NewVirtualMachine(client, vsphereRef.Reference())
	return
}

func nullableHosts() (hosts map[string]*v1beta1.Host, err error) {
	return
}

// Connect to the vSphere API.
func (r *Client) connect() error {
	r.Close()
	client, err := libvsphere.ConnectProvider(
		context.TODO(),
		r.Source.Provider.Spec.URL,
		r.user(),
		r.password(),
		r.thumbprint(),
		r.Source.Secret)
	if err != nil {
		return liberr.Wrap(err)
	}
	r.client = client

	// Initialize REST client for VAPI operations (tagging, etc.)
	r.restClient = rest.NewClient(client.Client)
	err = r.restClient.Login(context.TODO(), liburl.UserPassword(r.user(), r.password()))
	if err != nil {
		return liberr.Wrap(err)
	}

	return nil
}

func (r *Client) user() string {
	if user, found := r.Source.Secret.Data["user"]; found {
		return string(user)
	}
	return ""
}

func (r *Client) password() string {
	if password, found := r.Source.Secret.Data["password"]; found {
		return string(password)
	}
	return ""
}

func (r *Client) thumbprint() string {
	return r.Source.Provider.Status.Fingerprint
}

func (r *Client) DetachDisks(vmRef ref.Ref) (err error) {
	// no-op
	return
}

// getDiskBacking returns vSphere disk backing info (VVol/RDM/VMDK) for a named disk file.
// Uses RetrieveOne on the VM moref directly — no datacenter search needed since the controller
// always has managed object reference IDs from inventory.
func (r *Client) getDiskBacking(ctx context.Context, vmId, diskFile string) (*resolver.DiskBacking, error) {
	if r.client == nil {
		if err := r.connect(); err != nil {
			return nil, liberr.Wrap(err)
		}
	}

	var vmMo mo.VirtualMachine
	err := property.DefaultCollector(r.client.Client).RetrieveOne(
		ctx,
		types.ManagedObjectReference{Type: "VirtualMachine", Value: vmId},
		[]string{"config.hardware.device"},
		&vmMo,
	)
	if err != nil {
		return nil, liberr.Wrap(err)
	}

	return resolver.DiskBackingFromDevices(vmMo.Config.Hardware.Device, diskFile)
}

func (r *Client) getNAAFromDatastore(ctx context.Context, datastoreRef ref.Ref) (string, error) {
	ds := &model.Datastore{}
	err := r.Source.Inventory.Find(ds, datastoreRef)
	if err != nil {
		return "", liberr.Wrap(err, "datastore", datastoreRef.String())
	}

	if r.client == nil {
		if err := r.connect(); err != nil {
			return "", liberr.Wrap(err, "failed to connect to vSphere")
		}
	}

	properties := []string{"info"}
	var dsMo mo.Datastore
	err = property.DefaultCollector(r.client.Client).RetrieveOne(
		ctx,
		types.ManagedObjectReference{
			Type:  "Datastore",
			Value: datastoreRef.ID,
		},
		properties,
		&dsMo,
	)
	if err != nil {
		return "", liberr.Wrap(err, "failed to retrieve datastore properties")
	}

	dsinfo := dsMo.Info
	vmfsInfo, ok := dsinfo.(*types.VmfsDatastoreInfo)
	if !ok {
		return "", liberr.New(
			fmt.Sprintf("datastore '%s' is not a VMFS datastore (Type: %T)", ds.Name, dsMo.Info.GetDatastoreInfo()),
		)
	}

	if len(vmfsInfo.Vmfs.Extent) == 0 {
		return "", liberr.New(
			fmt.Sprintf("VMFS datastore '%s' has no associated extents/devices", ds.Name),
		)
	}

	// The DiskName field contains the NAA ID (e.g., "naa.600508b1001c1234567890abcdef1234")
	naaID := vmfsInfo.Vmfs.Extent[0].DiskName

	r.Log.Info("Retrieved NAA ID for datastore",
		"datastore", ds.Name,
		"naaID", naaID,
		"vmfsVersion", vmfsInfo.Vmfs.Version,
		"vmfsUUID", vmfsInfo.Vmfs.Uuid,
		"extentCount", len(vmfsInfo.Vmfs.Extent))

	return naaID, nil
}
