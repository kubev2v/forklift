package populator_test

import (
	"context"
	"errors"
	"testing"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/populator"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/populator/mocks"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware"
	vmware_mocks "github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware/mocks"
	"github.com/vmware/govmomi/cli/esx"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/types"
	"go.uber.org/mock/gomock"
)

func TestPopulateCleansUpMappedDevice(t *testing.T) {
	for _, tc := range []struct {
		name          string
		rescanFails   bool
		cancelRescan  bool
		cleanupErrors bool
	}{
		{name: "device never found", rescanFails: true, cleanupErrors: true},
		{name: "rescan canceled", rescanFails: true, cancelRescan: true},
		{name: "clone start fails"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctrl := gomock.NewController(t)
			client := vmware_mocks.NewMockClient(ctrl)
			storage := mocks.NewMockStorageApi(ctrl)
			locker := mocks.NewMockHostlocker(ctrl)
			host := object.NewHostSystem(nil, types.ManagedObjectReference{Type: "HostSystem", Value: "host-123"})
			pv := populator.PersistentVolume{Name: "target-pv"}
			lun := populator.LUN{Name: "target-lun", NAA: "naa.1234"}
			mapping := populator.MappingContext{"hostGroupIds": []string{"CL1-C,32", "CL2-C,32"}}
			adapters := []vmware.HostAdapter{{Name: "vmhba1", Id: "fc.1234"}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			operationErr := errors.New("device not found")
			if tc.cancelRescan {
				operationErr = context.Canceled
			} else if !tc.rescanFails {
				operationErr = errors.New("clone start failed")
			}
			var cleanupErr error
			if tc.cleanupErrors {
				cleanupErr = errors.New("cleanup failed")
			}

			gomock.InOrder(
				client.EXPECT().GetEsxById(gomock.Any(), "host-123").Return(host, nil),
				client.EXPECT().RunEsxCommand(gomock.Any(), host, []string{"vmkfstools", "version"}).Return(nil, errors.New("version unavailable")),
				client.EXPECT().GetDatastoreActiveAdapters(gomock.Any(), host, "datastore", false).Return(adapters, nil),
				storage.EXPECT().EnsureClonnerIgroup("xcopy-hostsystem-host-123", []string{"fc.1234"}).Return(mapping, nil),
				storage.EXPECT().ResolvePVToLUN(pv).Return(lun, nil),
				storage.EXPECT().CurrentMappedGroups(lun, mapping).Return([]string{"CL1-C,59", "CL2-C,59"}, nil),
				storage.EXPECT().MapTarget(lun, mapping).Return(lun, nil),
			)
			locker.EXPECT().WithLock(gomock.Any(), "hostsystem-host-123", gomock.Any()).DoAndReturn(
				func(lockCtx context.Context, _ string, work func(context.Context) error) error {
					if tc.cancelRescan {
						cancel()
					}
					return work(lockCtx)
				})
			list := []string{"storage", "core", "device", "list", "-d", lun.NAA}
			if tc.rescanFails && !tc.cancelRescan {
				client.EXPECT().RunEsxCommand(gomock.Any(), host, list).Return(nil, operationErr).Times(6)
				client.EXPECT().RunEsxCommand(gomock.Any(), host, []string{"storage", "core", "adapter", "rescan", "-t", "add", "-a", "1"}).Return(nil, nil).Times(5)
			} else if !tc.rescanFails {
				gomock.InOrder(
					client.EXPECT().RunEsxCommand(gomock.Any(), host, list).Return([]esx.Values{{"Status": {"on"}}}, nil),
					client.EXPECT().RunEsxCommand(gomock.Any(), host, []string{"vmkfstools", "clone", "-s", "/vmfs/volumes/datastore/vm/disk.vmdk", "-t", "/vmfs/devices/disks/" + lun.NAA}).Return(nil, operationErr),
				)
			}

			cleanup := []*gomock.Call{
				client.EXPECT().RunEsxCommand(gomock.Any(), host, []string{"storage", "core", "device", "set", "--state", "off", "-d", lun.NAA}).DoAndReturn(
					func(cleanupCtx context.Context, _ *object.HostSystem, _ []string) ([]esx.Values, error) {
						if cleanupCtx.Err() != nil {
							t.Error("Cleanup must run even when the migration context is canceled")
						}
						return nil, cleanupErr
					}),
			}
			if cleanupErr == nil {
				cleanup = append(cleanup, client.EXPECT().RunEsxCommand(gomock.Any(), host, list).Return([]esx.Values{{"Status": {"off"}}}, nil))
			}
			cleanup = append(cleanup,
				client.EXPECT().RunEsxCommand(gomock.Any(), host, []string{"storage", "core", "device", "detached", "remove", "-d", lun.NAA}).Return(nil, cleanupErr),
				storage.EXPECT().UnmapTarget(lun, mapping).DoAndReturn(func(_ populator.LUN, m populator.MappingContext) error {
					if m["UnmapAllSdc"] != true {
						t.Error("Expected full cleanup after mapping succeeds")
					}
					return cleanupErr
				}),
				storage.EXPECT().Map("CL1-C,59", lun, mapping).Return(lun, cleanupErr),
				storage.EXPECT().Map("CL2-C,59", lun, mapping).Return(lun, nil),
				client.EXPECT().RunEsxCommand(gomock.Any(), host, []string{"storage", "core", "adapter", "rescan", "-t", "delete", "-A", "vmhba1"}).Return(nil, nil),
			)
			for i := 1; i < len(cleanup); i++ {
				cleanup[i].After(cleanup[i-1])
			}

			p := &populator.RemoteEsxcliPopulator{VSphereClient: client, StorageApi: storage}
			quit := make(chan error, 1)
			err := p.Populate(ctx, "vm-1", "host-123", "[datastore] vm/disk.vmdk", pv, locker, nil, nil, quit)
			if !errors.Is(err, operationErr) {
				t.Errorf("Expected original operation error %v, got %v", operationErr, err)
			}
			if reported := <-quit; !errors.Is(reported, operationErr) {
				t.Errorf("Expected original operation error on quit channel, got %v", reported)
			}
		})
	}
}
