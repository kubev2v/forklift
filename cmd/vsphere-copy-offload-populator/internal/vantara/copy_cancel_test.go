package vantara

import (
	"context"
	"testing"
	"time"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/logger"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/populator"
	vmware_mocks "github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware/mocks"
	"github.com/kubev2v/forklift/pkg/storage/resolver"
	"go.uber.org/mock/gomock"
)

// cancelOnPoll delivers the cancellation while the copy waits for its clone pair.
type cancelOnPoll struct {
	*mockVantaraClient
	cancel context.CancelFunc
}

func (c *cancelOnPoll) GetClonePairs(snapshotGroupName, sourceLdevId string) (*ClonePairResponse, error) {
	c.cancel()
	return &ClonePairResponse{}, nil
}

func TestRDMPopulateStopsOnCancel(t *testing.T) {
	naa := VantaraProviderID + "0000000000000000000000ab"
	ctrl := gomock.NewController(t)
	vsphere := vmware_mocks.NewMockClient(ctrl)
	vsphere.EXPECT().
		GetVMDiskBacking(gomock.Any(), "vm-001", "[ds] vm/disk.vmdk").
		Return(&resolver.DiskBacking{IsRDM: true, DeviceName: "naa." + naa}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &cancelOnPoll{
		mockVantaraClient: &mockVantaraClient{getLdevResp: &LdevResponse{LdevId: 171, NaaId: naa}},
		cancel:            cancel,
	}
	rdm, err := populator.NewRDMPopulator(
		&VantaraCloner{client: client, log: logger.New("vantara")}, vsphere, populator.CopyContext{})
	if err != nil {
		t.Fatal(err)
	}

	quit := make(chan error, 1)
	go rdm.Populate(ctx, "vm-001", "", "[ds] vm/disk.vmdk",
		populator.PersistentVolume{VolumeHandle: "01--fc--storage--999--target"},
		nil, make(chan uint64, 10), make(chan int, 10), quit)

	select {
	case err := <-quit:
		if err == nil || ctx.Err() == nil {
			t.Fatalf("expected a cancellation error, got %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Populate still running 20s after cancellation")
	}
}

func TestRDMPopulateDoesNotCloneAfterCancel(t *testing.T) {
	naa := VantaraProviderID + "0000000000000000000000ab"
	ctrl := gomock.NewController(t)
	vsphere := vmware_mocks.NewMockClient(ctrl)
	vsphere.EXPECT().
		GetVMDiskBacking(gomock.Any(), "vm-001", "[ds] vm/disk.vmdk").
		Return(&resolver.DiskBacking{IsRDM: true, DeviceName: "naa." + naa}, nil)

	client := &mockVantaraClient{
		getLdevResp: &LdevResponse{LdevId: 171, NaaId: naa},
		pairsResp:   &ClonePairResponse{Data: []CloneDataEntry{{Status: "PSUP"}}},
	}
	rdm, err := populator.NewRDMPopulator(
		&VantaraCloner{client: client, log: logger.New("vantara")}, vsphere, populator.CopyContext{})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	quit := make(chan error, 1)
	rdm.Populate(ctx, "vm-001", "", "[ds] vm/disk.vmdk",
		populator.PersistentVolume{VolumeHandle: "01--fc--storage--999--target"},
		nil, make(chan uint64, 10), make(chan int, 10), quit)

	if err := <-quit; err == nil || client.createCloneLdevCallCount != 0 {
		t.Fatalf("expected no clone after cancellation, calls=%d err=%v", client.createCloneLdevCallCount, err)
	}
}
