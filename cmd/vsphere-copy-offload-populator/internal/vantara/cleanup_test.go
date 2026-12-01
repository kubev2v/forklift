package vantara

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/logger"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/populator"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/populator/mocks"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware"
	vmware_mocks "github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware/mocks"
	"github.com/vmware/govmomi/cli/esx"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/types"
	"go.uber.org/mock/gomock"
)

// pathTrackingClient models array state across mapping and shared-populator cleanup.
type pathTrackingClient struct {
	mockVantaraClient
	nextLUN int
}

func (m *pathTrackingClient) AddPath(ldevID, portID, number string) error {
	if err := m.mockVantaraClient.AddPath(ldevID, portID, number); err != nil {
		return err
	}
	if _, err := getLunIdFromPorts(m.getLdevResp.Ports, portID, number); err == nil {
		return fmt.Errorf("duplicate path for %s,%s", portID, number)
	}
	n, err := strconv.Atoi(number)
	if err != nil {
		return err
	}
	m.nextLUN++
	m.getLdevResp.Ports = append(m.getLdevResp.Ports, PortMapping{PortId: portID, HostGroupNumber: float64(n), Lun: float64(m.nextLUN)})
	return nil
}

func (m *pathTrackingClient) DeletePath(ldevID, portID, number, lunID string) error {
	if err := m.mockVantaraClient.DeletePath(ldevID, portID, number, lunID); err != nil {
		return err
	}
	for i, port := range m.getLdevResp.Ports {
		if port.PortId == portID && strconv.Itoa(int(port.HostGroupNumber)) == number && strconv.Itoa(int(port.Lun)) == lunID {
			m.getLdevResp.Ports = slices.Delete(m.getLdevResp.Ports, i, i+1)
			return nil
		}
	}
	return fmt.Errorf("path %s,%s,%s not found", portID, number, lunID)
}

func TestVantaraSharedPopulatorCleanup(t *testing.T) {
	for _, preexistingOffloadPath := range []bool{false, true} {
		t.Run(fmt.Sprintf("preexisting offload path=%t", preexistingOffloadPath), func(t *testing.T) {
			t.Parallel()
			ctrl := gomock.NewController(t)
			client := vmware_mocks.NewMockClient(ctrl)
			locker := mocks.NewMockHostlocker(ctrl)
			host := object.NewHostSystem(nil, types.ManagedObjectReference{Type: "HostSystem", Value: "host-123"})
			ports := []PortMapping{
				{PortId: "CL1-C", HostGroupNumber: 59, Lun: 0},
				{PortId: "CL2-C", HostGroupNumber: 59, Lun: 1},
			}
			if preexistingOffloadPath {
				ports = append(ports, PortMapping{PortId: "CL1-C", HostGroupNumber: 32, Lun: 2})
			}
			array := &pathTrackingClient{
				mockVantaraClient: mockVantaraClient{getLdevResp: &LdevResponse{NaaId: "60060E8012345678", Ports: ports}},
				nextLUN:           2,
			}
			cloner := &VantaraCloner{
				client:          array,
				envHostGroupIds: []string{"CL1-C,32", "CL2-C,32"},
				log:             logger.New("vantara"),
			}
			lun := populator.LUN{LDeviceID: "100"}
			original, err := cloner.CurrentMappedGroups(lun, nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			client.EXPECT().GetEsxById(gomock.Any(), "host-123").Return(host, nil)
			client.EXPECT().RunEsxCommand(gomock.Any(), host, []string{"vmkfstools", "version"}).Return(nil, errors.New("unavailable"))
			client.EXPECT().GetDatastoreActiveAdapters(gomock.Any(), host, "datastore", false).Return([]vmware.HostAdapter{{Name: "vmhba1", Id: "fc.1234"}}, nil)
			locker.EXPECT().WithLock(gomock.Any(), "hostsystem-host-123", gomock.Any()).DoAndReturn(
				func(lockCtx context.Context, _ string, work func(context.Context) error) error {
					cancel()
					return work(lockCtx)
				})
			naa := "naa.60060E8012345678"
			gomock.InOrder(
				client.EXPECT().RunEsxCommand(gomock.Any(), host, []string{"storage", "core", "device", "set", "--state", "off", "-d", naa}).Return(nil, nil),
				client.EXPECT().RunEsxCommand(gomock.Any(), host, []string{"storage", "core", "device", "list", "-d", naa}).Return([]esx.Values{{"Status": {"off"}}}, nil),
				client.EXPECT().RunEsxCommand(gomock.Any(), host, []string{"storage", "core", "device", "detached", "remove", "-d", naa}).Return(nil, nil),
				client.EXPECT().RunEsxCommand(gomock.Any(), host, []string{"storage", "core", "adapter", "rescan", "-t", "delete", "-A", "vmhba1"}).Return(nil, nil),
			)
			p := &populator.RemoteEsxcliPopulator{VSphereClient: client, StorageApi: cloner}
			quit := make(chan error, 1)
			pv := populator.PersistentVolume{Name: "target-pv", VolumeHandle: "01--fc--array--100--target-lun"}
			err = p.Populate(ctx, "vm-1", "host-123", "[datastore] vm/disk.vmdk", pv, locker, nil, nil, quit)
			if !errors.Is(err, context.Canceled) || !errors.Is(<-quit, context.Canceled) {
				t.Fatalf("Expected discovery cancellation to be preserved, got %v", err)
			}
			if len(array.deletePathCalls) != 2 {
				t.Errorf("Expected both offload groups to be unmapped once, got %+v", array.deletePathCalls)
			}
			restored, err := cloner.CurrentMappedGroups(lun, nil)
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(original)
			slices.Sort(restored)
			if !reflect.DeepEqual(restored, original) {
				t.Errorf("Expected original groups %v after cleanup, got %v", original, restored)
			}
		})
	}
}
