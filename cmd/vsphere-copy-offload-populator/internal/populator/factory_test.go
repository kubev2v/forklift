package populator

import (
	"context"
	"errors"

	vmware_mocks "github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware/mocks"
	"github.com/kubev2v/forklift/pkg/storage/resolver"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"k8s.io/klog/v2"
)

var _ = Describe("fetchDiskInfo", func() {
	DescribeTable("when the size lookup fails",
		func(found *resolver.DiskBacking, expected resolver.DiskType) {
			ctrl := gomock.NewController(GinkgoT())
			client := vmware_mocks.NewMockClient(ctrl)
			client.EXPECT().GetVirtualDiskSizes(gomock.Any(), "vm-1", "[ds] vm/vm.vmdk").
				Return(int64(10), int64(0), found, errors.New("RefreshStorageInfo: fault"))

			capacity, allocated, backing := fetchDiskInfo(context.Background(), klog.Background(), client, "vm-1", "[ds] vm/vm.vmdk")

			Expect(resolver.DetectDiskType(backing)).To(Equal(expected))
			Expect(capacity).To(BeZero())
			Expect(allocated).To(BeZero())
		},
		Entry("keeps a detected NFS backing", &resolver.DiskBacking{IsNAS: true}, resolver.DiskTypeNFS),
		Entry("falls back when no backing was read", nil, resolver.DiskTypeVMDK),
	)
})
