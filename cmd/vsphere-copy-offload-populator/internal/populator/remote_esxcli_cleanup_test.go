package populator_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/populator"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/populator/mocks"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware"
	vmware_mocks "github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware/mocks"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/types"
	"go.uber.org/mock/gomock"
)

func TestPopulateCleansUpAfterMappingError(t *testing.T) {
	for _, message := range []string{"failed to get valid NAA ID after 5 attempts", "failed to add path"} {
		t.Run(message, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			storage := mocks.NewMockStorageApi(ctrl)
			vsphere := vmware_mocks.NewMockClient(ctrl)
			host := object.NewHostSystem(nil, types.ManagedObjectReference{Type: "HostSystem", Value: "host-1"})
			pv := populator.PersistentVolume{Name: "target-pv"}
			lun := populator.LUN{Name: "target-lun", LDeviceID: "100", Protocol: "fc"}
			mappingContext := populator.MappingContext{"hostGroupIds": []string{"CL1-A,1"}}
			mappingErr := errors.New(message)
			gomock.InOrder(
				vsphere.EXPECT().GetEsxByVm(gomock.Any(), "vm-1").Return(host, nil),
				vsphere.EXPECT().GetDatastoreActiveAdapters(gomock.Any(), host, "datastore", false).Return([]vmware.HostAdapter{{Id: "fc.initiator"}}, nil),
				storage.EXPECT().EnsureClonnerIgroup(gomock.Any(), []string{"fc.initiator"}).Return(mappingContext, nil),
				storage.EXPECT().ResolvePVToLUN(pv).Return(lun, nil),
				storage.EXPECT().CurrentMappedGroups(lun, mappingContext).Return([]string{}, nil),
				storage.EXPECT().MapTarget(lun, mappingContext).Return(populator.LUN{}, mappingErr),
				storage.EXPECT().UnmapTarget(lun, gomock.Any()).DoAndReturn(func(_ populator.LUN, cleanupContext populator.MappingContext) error {
					if all, ok := cleanupContext["UnmapAllSdc"].(bool); !ok || all {
						t.Errorf("partial cleanup must set UnmapAllSdc=false, got %v", cleanupContext)
					}
					return nil
				}),
			)
			p := &populator.RemoteEsxcliPopulator{StorageApi: storage, VSphereClient: vsphere, UseSSHMethod: true}
			quit := make(chan error, 1)
			err := p.Populate(context.Background(), "vm-1", "", "[datastore] vm/disk.vmdk", pv, nil, nil, nil, quit)
			if !errors.Is(err, mappingErr) || !strings.Contains(err.Error(), lun.Name) {
				t.Fatalf("expected mapping error with resolved LUN, got %v", err)
			}
			if reported := <-quit; !errors.Is(reported, mappingErr) {
				t.Errorf("quit error = %v, want mapping error %v", reported, mappingErr)
			}
		})
	}
}
