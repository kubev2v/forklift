package populator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
)

type hookTripper struct {
	next soap.RoundTripper
	hook func(ctx context.Context, res soap.HasFault) (bool, error)
}

func (h hookTripper) RoundTrip(ctx context.Context, req, res soap.HasFault) error {
	if handled, err := h.hook(ctx, res); handled {
		return err
	}
	return h.next.RoundTrip(ctx, req, res)
}

func TestAPICleanupDescriptor(t *testing.T) {
	ignoreCancel := func(_ context.Context, res soap.HasFault) (bool, error) {
		body, ok := res.(*methods.CancelTaskBody)
		if ok {
			body.Res = &types.CancelTaskResponse{}
		}
		return ok, nil
	}
	rejectCancel := func(_ context.Context, res soap.HasFault) (bool, error) {
		if _, ok := res.(*methods.CancelTaskBody); ok {
			return true, errors.New("cancel rejected")
		}
		return false, nil
	}
	// Stands for a host that stops answering the property collector teardown.
	hangTeardown := func(ctx context.Context, res soap.HasFault) (bool, error) {
		switch res.(type) {
		case *methods.DestroyPropertyCollectorBody, *methods.DestroyPropertyFilterBody:
			<-ctx.Done()
			return true, ctx.Err()
		}
		return false, nil
	}

	for name, tc := range map[string]struct {
		hook    func(context.Context, soap.HasFault) (bool, error)
		removed bool
	}{
		"cancel rejected":             {rejectCancel, false},
		"cancel accepted but ignored": {ignoreCancel, false},
		"teardown never answered":     {hangTeardown, true},
	} {
		t.Run(name, func(t *testing.T) {
			model := simulator.ESX()
			if err := model.Create(); err != nil {
				t.Fatal(err)
			}
			defer model.Remove()
			server := model.Service.NewServer()
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 14*time.Second)
			defer cancel()
			host, err := vmware.NewHostClient(ctx, server.URL.String(), "user", "pass", false, nil)
			if err != nil {
				t.Fatal(err)
			}

			descriptor := "[LocalDS_0] disk-test.vmdk"
			vdm := object.NewVirtualDiskManager(host.Client.Client)
			create, err := vdm.CreateVirtualDisk(ctx, descriptor, host.Datacenter, &types.FileBackedVirtualDiskSpec{
				VirtualDiskSpec: types.VirtualDiskSpec{DiskType: "thin", AdapterType: "lsiLogic"},
				CapacityKb:      1024,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := create.Wait(ctx); err != nil {
				t.Fatal(err)
			}

			entity := host.Host.Reference()
			task := &simulator.Task{Task: mo.Task{Info: types.TaskInfo{
				State:  types.TaskInfoStateRunning,
				Entity: &entity,
			}}}
			ref := model.Map().Put(task).Reference()

			next := host.Client.Client.RoundTripper
			host.Client.Client.RoundTripper = hookTripper{next: next, hook: tc.hook}
			executor := &APITaskExecutor{hostClient: host, descriptorPath: descriptor}

			done := make(chan error, 1)
			go func() { done <- executor.CleanupTask(ctx, nil, "", ref.Value) }()
			select {
			case err = <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("cleanup outlived its deadline")
			}
			host.Client.Client.RoundTripper = next

			checkCtx, checkCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer checkCancel()
			defer host.Close(checkCtx)
			query, qErr := vdm.QueryVirtualDiskUuid(checkCtx, descriptor, host.Datacenter)
			exists := qErr == nil && query != ""
			if tc.removed {
				if err != nil || exists {
					t.Fatalf("expected the descriptor to be removed, exists=%v err=%v", exists, err)
				}
				return
			}
			if err == nil || !exists {
				t.Fatalf("expected the descriptor to be kept with an error, exists=%v err=%v", exists, err)
			}
		})
	}
}
