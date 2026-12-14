package vsphere

import (
	"context"
	"fmt"
	"testing"

	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/simulator"
)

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

	// Stored id is a foreign (ESXi-style) MoRef that does not exist on this client.
	got, err := snapshotIDOnClient(vm, "3281-snapshot-55")
	if err != nil {
		t.Fatalf("snapshotIDOnClient: %v", err)
	}
	if got != want.Value {
		t.Fatalf("snapshotIDOnClient got %q, want %q", got, want.Value)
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
