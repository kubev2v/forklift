package populator

import (
	"context"
	"testing"
	"time"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

func TestAPICleanupCancelsRunningTask(t *testing.T) {
	model := simulator.ESX()
	if err := model.Create(); err != nil {
		t.Fatal(err)
	}
	defer model.Remove()
	server := model.Service.NewServer()
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	host, err := vmware.NewHostClient(ctx, server.URL.String(), "user", "pass", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close(ctx)

	entity := host.Host.Reference()
	task := &simulator.Task{Task: mo.Task{Info: types.TaskInfo{
		State:  types.TaskInfoStateRunning,
		Entity: &entity,
	}}}
	ref := model.Map().Put(task).Reference()

	if err := NewAPITaskExecutor(host, "disk-test").CleanupTask(ctx, nil, "", ref.Value); err != nil {
		t.Fatal(err)
	}
	if !task.Info.Cancelled {
		t.Fatalf("running copy task was not cancelled: %+v", task.Info)
	}
}
