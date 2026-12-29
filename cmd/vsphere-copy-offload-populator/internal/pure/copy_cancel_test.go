package pure

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/populator"
	vmware_mocks "github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware/mocks"
	"github.com/kubev2v/forklift/pkg/storage/resolver"
	"go.uber.org/mock/gomock"
	"k8s.io/klog/v2"
)

func TestRDMPopulateStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			cancel()
			<-release
			return
		}
		fmt.Fprint(w, `{"items":[{"name":"vol","serial":"ABC123"}]}`)
	}))
	defer server.Close()
	defer close(release)

	ctrl := gomock.NewController(t)
	vsphere := vmware_mocks.NewMockClient(ctrl)
	vsphere.EXPECT().
		GetVMDiskBacking(gomock.Any(), "vm-001", "[ds] vm/disk.vmdk").
		Return(&resolver.DiskBacking{IsRDM: true, DeviceName: "naa." + FlashProviderID + "abc123"}, nil)

	cloner := &FlashArrayClonner{
		restClient: &RestClient{
			hostname:   strings.TrimPrefix(server.URL, "https://"),
			httpClient: server.Client(),
			apiV2:      "2.0",
		},
		log: klog.Background(),
	}
	rdm, err := populator.NewRDMPopulator(cloner, vsphere, populator.CopyContext{})
	if err != nil {
		t.Fatal(err)
	}

	quit := make(chan error, 1)
	go rdm.Populate(ctx, "vm-001", "", "[ds] vm/disk.vmdk", populator.PersistentVolume{VolumeHandle: "id"},
		nil, make(chan uint64, 10), make(chan int, 10), quit)

	select {
	case err := <-quit:
		if err == nil || ctx.Err() == nil {
			t.Fatalf("expected a cancellation error, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Populate still running 10s after cancellation")
	}
}
