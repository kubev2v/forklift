package primera3par

import (
	"context"
	"testing"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/logger"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/populator"
	vmware_mocks "github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware/mocks"
	"github.com/kubev2v/forklift/pkg/storage/resolver"
	"go.uber.org/mock/gomock"
)

type countingCopyClient struct {
	*MockPrimera3ParClient
	copies int
}

func (c *countingCopyClient) GetVolumes(string) ([]Volume, error) {
	return []Volume{{Name: "source", WWN: "abc123"}}, nil
}

func (c *countingCopyClient) GetLunDetailsByVolumeName(_ string, lun populator.LUN) (populator.LUN, error) {
	return lun, nil
}

func (c *countingCopyClient) CopyVolume(string, string, chan<- uint64) error {
	c.copies++
	return nil
}

func TestVvolPopulateDoesNotCopyAfterCancel(t *testing.T) {
	ctrl := gomock.NewController(t)
	vsphere := vmware_mocks.NewMockClient(ctrl)
	vsphere.EXPECT().
		GetVMDiskBacking(gomock.Any(), "vm-001", "[ds] vm/disk.vmdk").
		Return(&resolver.DiskBacking{VVolID: "rfc4122.abc123"}, nil)

	client := &countingCopyClient{MockPrimera3ParClient: NewMockPrimera3ParClient()}
	vvol, err := populator.NewVvolPopulator(
		&Primera3ParClonner{client: client, log: logger.New("primera3par")}, vsphere, populator.CopyContext{})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	quit := make(chan error, 1)
	vvol.Populate(ctx, "vm-001", "", "[ds] vm/disk.vmdk", populator.PersistentVolume{VolumeHandle: "target"},
		nil, make(chan uint64, 10), make(chan int, 10), quit)

	if err := <-quit; err == nil || client.copies != 0 {
		t.Fatalf("expected no array copy after cancellation, copies=%d err=%v", client.copies, err)
	}
}
