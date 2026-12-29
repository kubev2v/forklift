package vsphere

import (
	"context"
	"errors"
	"strings"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	planapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/types"
	"k8s.io/utils/ptr"
)

// newCheckRemoveEnv starts a vCenter simulator and returns a client whose
// inventory VM is bound to the simulated DC0_H0_VM0.
func newCheckRemoveEnv(t *testing.T) (client *Client, simModel *simulator.Model, vm *object.VirtualMachine) {
	t.Helper()
	ctx := context.Background()
	simModel = simulator.VPX()
	if err := simModel.Create(); err != nil {
		t.Fatalf("create simulator: %v", err)
	}
	t.Cleanup(simModel.Remove)
	server := simModel.Service.NewServer()
	t.Cleanup(server.Close)

	govmomiClient, err := govmomi.NewClient(ctx, server.URL, true)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	vm, err = find.NewFinder(govmomiClient.Client, false).VirtualMachine(ctx, "/DC0/vm/DC0_H0_VM0")
	if err != nil {
		t.Fatalf("find VM: %v", err)
	}

	invVM := model.VM{}
	invVM.ID = "vm-1"
	invVM.Name = "DC0_H0_VM0"
	invVM.UUID = vm.UUID(ctx)
	invVM.Host = "host-1"

	plan := &api.Plan{}
	plan.Spec.Warm = true
	plan.Provider.Source = &api.Provider{}
	plan.Provider.Destination = &api.Provider{}

	client = &Client{
		Context: &plancontext.Context{
			Plan: plan,
			Source: plancontext.Source{
				Provider: &api.Provider{},
				Inventory: &mockInventory{
					vm:   invVM,
					host: &model.Host{Resource: model.Resource{ID: "host-1"}},
				},
			},
			Log: logging.WithName("vsphere-check-remove-test"),
		},
		client: govmomiClient,
	}
	return
}

func createPrecopySnapshot(t *testing.T, vm *object.VirtualMachine) (snapId string) {
	t.Helper()
	ctx := context.Background()
	task, err := vm.CreateSnapshot(ctx, snapshotName, snapshotDesc, false, true)
	if err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	if err := task.Wait(ctx); err != nil {
		t.Fatalf("wait create snapshot: %v", err)
	}
	snap, err := vm.FindSnapshot(ctx, snapshotName)
	if err != nil {
		t.Fatalf("find snapshot: %v", err)
	}
	return snap.Value
}

func removePrecopySnapshot(t *testing.T, vm *object.VirtualMachine, snapId string) (taskId string) {
	t.Helper()
	ctx := context.Background()
	task, err := vm.RemoveSnapshot(ctx, snapId, false, ptr.To(true))
	if err != nil {
		t.Fatalf("remove snapshot: %v", err)
	}
	if err := task.Wait(ctx); err != nil {
		t.Fatalf("wait remove snapshot: %v", err)
	}
	return task.Reference().Value
}

// plantErroredTask puts a Task in error state into the simulator.
func plantErroredTask(t *testing.T, simModel *simulator.Model, vm *object.VirtualMachine, id, message string) {
	t.Helper()
	vmRef := vm.Reference()
	failed := &simulator.Task{}
	failed.Self = types.ManagedObjectReference{Type: "Task", Value: id}
	failed.Info.Name = "RemoveSnapshot_Task"
	failed.Info.Entity = &vmRef
	failed.Info.State = types.TaskInfoStateError
	failed.Info.Error = &types.LocalizedMethodFault{LocalizedMessage: message}
	simModel.Map().Put(failed)
}

func inventoryVM(client *Client) *model.VM {
	return &client.Source.Inventory.(*mockInventory).vm
}

func TestCheckSnapshotRemoveTaskSuccess(t *testing.T) {
	client, _, vm := newCheckRemoveEnv(t)
	snapId := createPrecopySnapshot(t, vm)
	taskId := removePrecopySnapshot(t, vm, snapId)

	// A bogus UUID and a reported inventory snapshot make both the direct
	// query and the fallback fail. Only the task path can answer.
	inv := inventoryVM(client)
	inv.UUID = "bogus-uuid"
	inv.Snapshot.ID = "still-there"

	precopy := planapi.Precopy{Snapshot: snapId, RemoveTaskId: taskId}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inv.ID}, precopy, nullableHosts)
	if err != nil {
		t.Fatalf("CheckSnapshotRemove: %v", err)
	}
	if !ready {
		t.Fatal("expected ready after the removal task succeeded")
	}
}

func TestCheckSnapshotRemoveTaskErrorSnapshotPresent(t *testing.T) {
	client, simModel, vm := newCheckRemoveEnv(t)
	snapId := createPrecopySnapshot(t, vm)
	plantErroredTask(t, simModel, vm, "task-errored", "consolidate failed")

	precopy := planapi.Precopy{Snapshot: snapId, RemoveTaskId: "task-errored"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inventoryVM(client).ID}, precopy, nullableHosts)
	if ready {
		t.Fatal("expected not ready while the snapshot is present")
	}
	var typed *RemoveSnapshotErrored
	if !errors.As(err, &typed) {
		t.Fatalf("expected RemoveSnapshotErrored, got %v", err)
	}
	if typed.TaskId != "task-errored" || !strings.Contains(typed.Message, "consolidate failed") {
		t.Fatalf("unexpected typed error: %+v", typed)
	}
}

func TestCheckSnapshotRemoveTaskErrorSnapshotGone(t *testing.T) {
	client, simModel, vm := newCheckRemoveEnv(t)
	plantErroredTask(t, simModel, vm, "task-errored", "consolidate failed")

	precopy := planapi.Precopy{Snapshot: "snapshot-gone", RemoveTaskId: "task-errored"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inventoryVM(client).ID}, precopy, nullableHosts)
	if !ready {
		t.Fatal("expected ready once the snapshot tree is empty")
	}
	var typed *RemoveSnapshotErrored
	if !errors.As(err, &typed) {
		t.Fatalf("expected RemoveSnapshotErrored alongside ready, got %v", err)
	}
}

func TestCheckSnapshotRemoveTaskNotFoundTreeEmpty(t *testing.T) {
	client, _, _ := newCheckRemoveEnv(t)

	precopy := planapi.Precopy{Snapshot: "snapshot-gone", RemoveTaskId: "task-unknown"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inventoryVM(client).ID}, precopy, nullableHosts)
	if err != nil {
		t.Fatalf("CheckSnapshotRemove: %v", err)
	}
	if !ready {
		t.Fatal("expected ready with an empty tree")
	}
}

func TestCheckSnapshotRemoveTaskNotFoundSnapshotPresent(t *testing.T) {
	client, _, vm := newCheckRemoveEnv(t)
	snapId := createPrecopySnapshot(t, vm)

	precopy := planapi.Precopy{Snapshot: snapId, RemoveTaskId: "task-unknown"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inventoryVM(client).ID}, precopy, nullableHosts)
	if err != nil {
		t.Fatalf("CheckSnapshotRemove: %v", err)
	}
	if ready {
		t.Fatal("expected not ready while the snapshot is present")
	}
}

func TestCheckSnapshotRemoveForeignSnapshotDoesNotBlock(t *testing.T) {
	client, _, vm := newCheckRemoveEnv(t)
	ctx := context.Background()
	task, err := vm.CreateSnapshot(ctx, "backup-1", "backup tool snapshot", false, true)
	if err != nil {
		t.Fatalf("create foreign snapshot: %v", err)
	}
	if err := task.Wait(ctx); err != nil {
		t.Fatalf("wait foreign snapshot: %v", err)
	}

	precopy := planapi.Precopy{Snapshot: "snapshot-gone", RemoveTaskId: "task-unknown"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inventoryVM(client).ID}, precopy, nullableHosts)
	if err != nil {
		t.Fatalf("CheckSnapshotRemove: %v", err)
	}
	if !ready {
		t.Fatal("expected ready with only foreign snapshots present")
	}
}

func TestCheckSnapshotRemoveConsolidationNeededBlocks(t *testing.T) {
	client, simModel, vm := newCheckRemoveEnv(t)
	ctx := context.Background()
	task, err := vm.CreateSnapshot(ctx, "backup-1", "backup tool snapshot", false, true)
	if err != nil {
		t.Fatalf("create foreign snapshot: %v", err)
	}
	if err := task.Wait(ctx); err != nil {
		t.Fatalf("wait foreign snapshot: %v", err)
	}
	simulated, ok := simModel.Map().Get(vm.Reference()).(*simulator.VirtualMachine)
	if !ok {
		t.Fatalf("the simulator does not know VM %q", vm.Reference().Value)
	}
	simulated.Runtime.ConsolidationNeeded = ptr.To(true)

	precopy := planapi.Precopy{Snapshot: "snapshot-gone", RemoveTaskId: "task-unknown"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inventoryVM(client).ID}, precopy, nullableHosts)
	if err != nil {
		t.Fatalf("CheckSnapshotRemove: %v", err)
	}
	if ready {
		t.Fatal("expected not ready while consolidation is pending")
	}
}

func TestCheckSnapshotRemoveEmptyIdsUnconfirmable(t *testing.T) {
	client, _, _ := newCheckRemoveEnv(t)

	// Empty task id and empty snapshot id. The tree is empty and the
	// inventory reports no snapshot, but the check must not report ready.
	precopy := planapi.Precopy{}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inventoryVM(client).ID}, precopy, nullableHosts)
	if ready {
		t.Fatal("expected not ready without a snapshot id")
	}
	if err == nil || !strings.Contains(err.Error(), "cannot be confirmed") {
		t.Fatalf("expected an unconfirmable error, got %v", err)
	}
}

func TestCheckSnapshotRemoveNoTaskIdDirectQuery(t *testing.T) {
	client, _, _ := newCheckRemoveEnv(t)

	precopy := planapi.Precopy{Snapshot: "snapshot-gone"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inventoryVM(client).ID}, precopy, nullableHosts)
	if err != nil {
		t.Fatalf("CheckSnapshotRemove: %v", err)
	}
	if !ready {
		t.Fatal("expected ready with an empty tree and no task id")
	}
}

func TestCheckSnapshotRemoveDeadlineIsRetryable(t *testing.T) {
	client, _, _ := newCheckRemoveEnv(t)

	// Force the deadline. The result must be retryable, not an error.
	previous := snapshotQueryTimeout
	snapshotQueryTimeout = 0
	t.Cleanup(func() { snapshotQueryTimeout = previous })

	precopy := planapi.Precopy{Snapshot: "snapshot-gone", RemoveTaskId: "task-unknown"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inventoryVM(client).ID}, precopy, nullableHosts)
	if ready {
		t.Fatal("expected not ready on a timed-out check")
	}
	if err != nil {
		t.Fatalf("expected a retryable (false, nil) result, got %v", err)
	}
}

func TestCheckSnapshotRemoveDirectQueryFailsInventoryPresent(t *testing.T) {
	client, _, _ := newCheckRemoveEnv(t)

	// A bogus UUID breaks the direct query. The inventory fallback still
	// reports a snapshot, so the result stays not ready and retryable.
	inv := inventoryVM(client)
	inv.UUID = "bogus-uuid"
	inv.Snapshot.ID = "snap-x"

	precopy := planapi.Precopy{Snapshot: "snapshot-gone", RemoveTaskId: "task-unknown"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inv.ID}, precopy, nullableHosts)
	if ready {
		t.Fatal("expected not ready when the inventory reports a snapshot")
	}
	if err != nil {
		t.Fatalf("expected a retryable result without error, got %v", err)
	}
}

func TestCheckSnapshotRemoveDirectQueryFailsWithTaskError(t *testing.T) {
	client, simModel, vm := newCheckRemoveEnv(t)
	plantErroredTask(t, simModel, vm, "task-errored", "consolidate failed")

	// The task error is reported alongside the fallback verdict.
	inv := inventoryVM(client)
	inv.UUID = "bogus-uuid"
	inv.Snapshot.ID = "snap-x"

	precopy := planapi.Precopy{Snapshot: "snapshot-gone", RemoveTaskId: "task-errored"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inv.ID}, precopy, nullableHosts)
	if ready {
		t.Fatal("expected not ready when the inventory reports a snapshot")
	}
	var typed *RemoveSnapshotErrored
	if !errors.As(err, &typed) {
		t.Fatalf("expected RemoveSnapshotErrored, got %v", err)
	}

	// Inventory reports no snapshot. The wait can end with the warning.
	inv.Snapshot.ID = ""
	ready, err = client.CheckSnapshotRemove(ref.Ref{ID: inv.ID}, precopy, nullableHosts)
	if !ready {
		t.Fatal("expected ready when the inventory reports no snapshot")
	}
	if !errors.As(err, &typed) {
		t.Fatalf("expected RemoveSnapshotErrored alongside ready, got %v", err)
	}
}

func TestCheckSnapshotRemoveConsolidationNeededEmptyTree(t *testing.T) {
	client, simModel, vm := newCheckRemoveEnv(t)
	simulated, ok := simModel.Map().Get(vm.Reference()).(*simulator.VirtualMachine)
	if !ok {
		t.Fatalf("the simulator does not know VM %q", vm.Reference().Value)
	}
	simulated.Runtime.ConsolidationNeeded = ptr.To(true)

	precopy := planapi.Precopy{Snapshot: "snapshot-gone", RemoveTaskId: "task-unknown"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inventoryVM(client).ID}, precopy, nullableHosts)
	if err != nil {
		t.Fatalf("CheckSnapshotRemove: %v", err)
	}
	if ready {
		t.Fatal("expected not ready while consolidation is pending on an empty tree")
	}
}

func TestCheckSnapshotRemoveLegacyIdMatchedByName(t *testing.T) {
	client, _, vm := newCheckRemoveEnv(t)
	createPrecopySnapshot(t, vm)

	// A plan holding a host-local MoRef must still recognize its snapshot.
	precopy := planapi.Precopy{Snapshot: "esxi-local-snapshot-id", RemoveTaskId: "task-unknown"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inventoryVM(client).ID}, precopy, nullableHosts)
	if err != nil {
		t.Fatalf("CheckSnapshotRemove: %v", err)
	}
	if ready {
		t.Fatal("expected not ready while the precopy snapshot is present under its name")
	}
}

func TestCheckSnapshotRemoveFallbackConsolidationNeeded(t *testing.T) {
	client, _, _ := newCheckRemoveEnv(t)

	// A bogus UUID breaks the direct query. The inventory reports no
	// snapshot but pending consolidation, so the fallback must not ready.
	inv := inventoryVM(client)
	inv.UUID = "bogus-uuid"
	inv.ConsolidationNeeded = true

	precopy := planapi.Precopy{Snapshot: "snapshot-gone", RemoveTaskId: "task-unknown"}
	ready, err := client.CheckSnapshotRemove(ref.Ref{ID: inv.ID}, precopy, nullableHosts)
	if err != nil {
		t.Fatalf("CheckSnapshotRemove: %v", err)
	}
	if ready {
		t.Fatal("expected not ready while the inventory reports pending consolidation")
	}
}
