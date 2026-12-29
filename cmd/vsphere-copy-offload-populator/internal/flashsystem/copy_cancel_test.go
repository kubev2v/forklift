package flashsystem

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/populator"
	vmware_mocks "github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware/mocks"
	"github.com/kubev2v/forklift/pkg/storage/resolver"
	"go.uber.org/mock/gomock"
	"k8s.io/klog/v2"
)

type arrayTransport func(*http.Request) (*http.Response, error)

func (f arrayTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRDMPopulateDoesNotCopyAfterCancel(t *testing.T) {
	ctrl := gomock.NewController(t)
	vsphere := vmware_mocks.NewMockClient(ctrl)
	vsphere.EXPECT().
		GetVMDiskBacking(gomock.Any(), "vm-001", "[ds] vm/disk.vmdk").
		Return(&resolver.DiskBacking{IsRDM: true, LunUuid: "0200000000600507681088804cb800000000001074"}, nil)

	var copyRequests []string
	transport := arrayTransport(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/lsvdisk") {
			copyRequests = append(copyRequests, r.URL.Path)
		}
		body := `[{"id":"5","name":"vol","vdisk_UID":"600507681088804CB800000000001074"}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	log := klog.Background()
	cloner := &FlashSystemClonner{
		api: &FlashSystemAPIClient{ManagementIP: "test", httpClient: &http.Client{Transport: transport}, log: log},
		log: log,
	}
	rdm, err := populator.NewRDMPopulator(cloner, vsphere, populator.CopyContext{})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	quit := make(chan error, 1)
	rdm.Populate(ctx, "vm-001", "", "[ds] vm/disk.vmdk",
		populator.PersistentVolume{VolumeHandle: "SVC:5;600507681088804CB800000000001074"},
		nil, make(chan uint64, 10), make(chan int, 10), quit)

	if err := <-quit; err == nil || len(copyRequests) != 0 {
		t.Fatalf("expected no array copy after cancellation, requests=%v err=%v", copyRequests, err)
	}
}
