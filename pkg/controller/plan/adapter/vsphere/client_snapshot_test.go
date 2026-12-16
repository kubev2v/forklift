package vsphere

import (
	"context"
	"fmt"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	planapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/simulator"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
)

var snapshotClientLog = logging.WithName("vsphere-snapshot-client-test")

func TestSnapshotIDOnClientFallsBackToPrecopyName(t *testing.T) {
	ctx := context.Background()
	model := simulator.VPX()
	if err := model.Create(); err != nil {
		t.Fatalf("create simulator: %v", err)
	}
	t.Cleanup(model.Remove)
	server := model.Service.NewServer()
	t.Cleanup(server.Close)

	client, err := govmomi.NewClient(ctx, server.URL, true)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	vm, err := find.NewFinder(client.Client, false).VirtualMachine(ctx, "/DC0/vm/DC0_H0_VM0")
	if err != nil {
		t.Fatalf("find VM: %v", err)
	}

	task, err := vm.CreateSnapshot(ctx, snapshotName, snapshotDesc, false, true)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}
	if err = task.Wait(ctx); err != nil {
		t.Fatalf("wait CreateSnapshot: %v", err)
	}
	want, err := vm.FindSnapshot(ctx, snapshotName)
	if err != nil {
		t.Fatalf("FindSnapshot by name: %v", err)
	}

	// MTV-7746 / MTV-8015: Precopy may hold a MoRef from the other endpoint
	// (ESXi create id on vCenter, or vCenter id on the Host-CR transfer client).
	// SetCheckpoints and RemoveSnapshot both remap via snapshotIDOnClient.
	got, err := snapshotIDOnClient(vm, "3281-snapshot-55")
	if err != nil {
		t.Fatalf("snapshotIDOnClient: %v", err)
	}
	if got != want.Value {
		t.Fatalf("snapshotIDOnClient got %q, want %q", got, want.Value)
	}

	// MTV-8015: stored vCenter MoRef is unknown on the ESXi transfer client.
	got, err = snapshotIDOnClient(vm, "snapshot-69717")
	if err != nil {
		t.Fatalf("snapshotIDOnClient vCenter MoRef: %v", err)
	}
	if got != want.Value {
		t.Fatalf("vCenter MoRef remap got %q, want %q", got, want.Value)
	}

	// Direct MoRef still preferred when valid on this client.
	got, err = snapshotIDOnClient(vm, want.Value)
	if err != nil {
		t.Fatalf("snapshotIDOnClient direct: %v", err)
	}
	if got != want.Value {
		t.Fatalf("direct MoRef got %q, want %q", got, want.Value)
	}
}

func TestSnapshotIDOnClientErrorsWhenMissing(t *testing.T) {
	ctx := context.Background()
	model := simulator.VPX()
	if err := model.Create(); err != nil {
		t.Fatalf("create simulator: %v", err)
	}
	t.Cleanup(model.Remove)
	server := model.Service.NewServer()
	t.Cleanup(server.Close)

	client, err := govmomi.NewClient(ctx, server.URL, true)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	vm, err := find.NewFinder(client.Client, false).VirtualMachine(ctx, "/DC0/vm/DC0_H0_VM0")
	if err != nil {
		t.Fatalf("find VM: %v", err)
	}

	if _, err := snapshotIDOnClient(vm, "3281-snapshot-55"); err == nil {
		t.Fatal("expected error when no warm precopy snapshot exists")
	}
}

func TestSnapshotIDOnClientRejectsEmptyID(t *testing.T) {
	ctx := context.Background()
	model := simulator.VPX()
	if err := model.Create(); err != nil {
		t.Fatalf("create simulator: %v", err)
	}
	t.Cleanup(model.Remove)
	server := model.Service.NewServer()
	t.Cleanup(server.Close)

	client, err := govmomi.NewClient(ctx, server.URL, true)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	vm, err := find.NewFinder(client.Client, false).VirtualMachine(ctx, "/DC0/vm/DC0_H0_VM0")
	if err != nil {
		t.Fatalf("find VM: %v", err)
	}

	task, err := vm.CreateSnapshot(ctx, snapshotName, snapshotDesc, false, true)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}
	if err = task.Wait(ctx); err != nil {
		t.Fatalf("wait CreateSnapshot: %v", err)
	}

	// Empty id must not fall back to forklift-migration-precopy.
	if _, err := snapshotIDOnClient(vm, ""); err == nil {
		t.Fatal("expected error for empty snapshot id")
	}
	if _, err := snapshotIDOnClient(vm, "   "); err == nil {
		t.Fatal("expected error for whitespace snapshot id")
	}
}

func TestIsSnapshotAbsentError(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{fmt.Errorf("no snapshots for this VM"), true},
		{fmt.Errorf("snapshot %q not found", snapshotName), true},
		{fmt.Errorf("%q resolves to %d snapshots", snapshotName, 2), false},
		{fmt.Errorf("ServerFaultCode: Permission to perform this operation was denied"), false},
		{fmt.Errorf("VM not found"), false},
		{fmt.Errorf("snapshot %q not found", "other-snapshot"), false},
	}
	for _, tc := range cases {
		if got := isSnapshotAbsentError(tc.err); got != tc.want {
			t.Fatalf("isSnapshotAbsentError(%v)=%v, want %v", tc.err, got, tc.want)
		}
	}
}

// TestSetCheckpointsRemapsCurrent exercises the MTV-8015 remap on the DV
// checkpoint path: a foreign MoRef becomes the transfer-client id, Previous is
// kept from deltas, and a failed resolve leaves the DV unchanged.
func TestSetCheckpointsRemapsCurrent(t *testing.T) {
	ctx := context.Background()
	sim := simulator.VPX()
	if err := sim.Create(); err != nil {
		t.Fatalf("create simulator: %v", err)
	}
	t.Cleanup(sim.Remove)
	server := sim.Service.NewServer()
	t.Cleanup(server.Close)

	govmomiClient, err := govmomi.NewClient(ctx, server.URL, true)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	simVM, err := find.NewFinder(govmomiClient.Client, false).VirtualMachine(ctx, "/DC0/vm/DC0_H0_VM0")
	if err != nil {
		t.Fatalf("find VM: %v", err)
	}
	uuid := simVM.UUID(ctx)
	if uuid == "" {
		t.Fatal("empty VM UUID")
	}

	task, err := simVM.CreateSnapshot(ctx, snapshotName, snapshotDesc, false, true)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}
	if err = task.Wait(ctx); err != nil {
		t.Fatalf("wait CreateSnapshot: %v", err)
	}
	wantRef, err := simVM.FindSnapshot(ctx, snapshotName)
	if err != nil {
		t.Fatalf("FindSnapshot by name: %v", err)
	}

	plan := &api.Plan{}
	plan.Spec.Warm = true
	plan.Provider.Source = &api.Provider{}
	plan.Provider.Destination = &api.Provider{}

	invVM := model.VM{}
	invVM.ID = "vm-1"
	invVM.Name = "DC0_H0_VM0"
	invVM.UUID = uuid
	invVM.Host = "host-1"

	client := &Client{
		Context: &plancontext.Context{
			Plan: plan,
			Source: plancontext.Source{
				Provider: &api.Provider{},
				Inventory: &mockInventory{
					vm:   invVM,
					host: &model.Host{Resource: model.Resource{ID: "host-1"}},
				},
			},
			Log: snapshotClientLog,
		},
		client: govmomiClient,
	}

	backing := "[ds] disk.vmdk"
	dvs := []cdi.DataVolume{{
		Spec: cdi.DataVolumeSpec{
			Source: &cdi.DataVolumeSource{
				VDDK: &cdi.DataVolumeSourceVDDK{BackingFile: backing},
			},
		},
	}}
	precopies := []planapi.Precopy{
		{
			Snapshot: "snapshot-69717",
			Deltas:   []planapi.DiskDelta{{Disk: backing, DeltaID: "change-1"}},
		},
		{Snapshot: "snapshot-69717"},
	}

	if err = client.SetCheckpoints(ref.Ref{ID: invVM.ID}, precopies, dvs, false, nullableHosts); err != nil {
		t.Fatalf("SetCheckpoints: %v", err)
	}
	if len(dvs[0].Spec.Checkpoints) != 1 {
		t.Fatalf("checkpoints len=%d, want 1", len(dvs[0].Spec.Checkpoints))
	}
	cp := dvs[0].Spec.Checkpoints[0]
	if cp.Current != wantRef.Value {
		t.Fatalf("Current=%q, want remapped %q", cp.Current, wantRef.Value)
	}
	if cp.Previous != "change-1" {
		t.Fatalf("Previous=%q, want change-1", cp.Previous)
	}

	// Second call with the same remapped Current must not append again.
	if err = client.SetCheckpoints(ref.Ref{ID: invVM.ID}, precopies, dvs, false, nullableHosts); err != nil {
		t.Fatalf("SetCheckpoints dedup: %v", err)
	}
	if len(dvs[0].Spec.Checkpoints) != 1 {
		t.Fatalf("after dedup checkpoints len=%d, want 1", len(dvs[0].Spec.Checkpoints))
	}

	// Resolve failure must not mutate checkpoints.
	dvsFail := []cdi.DataVolume{{
		Spec: cdi.DataVolumeSpec{
			Source: &cdi.DataVolumeSource{
				VDDK: &cdi.DataVolumeSourceVDDK{BackingFile: backing},
			},
			Checkpoints: []cdi.DataVolumeCheckpoint{{Current: "keep-me", Previous: ""}},
		},
	}}
	simVM2, err := find.NewFinder(govmomiClient.Client, false).VirtualMachine(ctx, "/DC0/vm/DC0_H0_VM1")
	if err != nil {
		t.Fatalf("find VM without snapshot: %v", err)
	}
	uuid2 := simVM2.UUID(ctx)
	if uuid2 == "" {
		t.Fatal("empty VM2 UUID")
	}
	invVM2 := invVM
	invVM2.ID = "vm-2"
	invVM2.UUID = uuid2
	client.Source.Inventory = &mockInventory{
		vm:   invVM2,
		host: &model.Host{Resource: model.Resource{ID: "host-1"}},
	}
	err = client.SetCheckpoints(ref.Ref{ID: invVM2.ID}, []planapi.Precopy{{Snapshot: "snapshot-69717"}}, dvsFail, false, nullableHosts)
	if err == nil {
		t.Fatal("expected SetCheckpoints error when precopy is missing on the transfer client")
	}
	if len(dvsFail[0].Spec.Checkpoints) != 1 || dvsFail[0].Spec.Checkpoints[0].Current != "keep-me" {
		t.Fatalf("failed resolve mutated checkpoints: %+v", dvsFail[0].Spec.Checkpoints)
	}
}
