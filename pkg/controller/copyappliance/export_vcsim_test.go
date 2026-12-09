package copyappliance

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/types"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
)

var _ = It("waits for shutdown before detaching a snapshot and for the next snapshot before power-on", func(ctx SpecContext) {
	t := GinkgoTB()
	vctx, _, vc := simulatedVCenter(t)
	ac, vm := simulatedAppliance(t, ctx, vc)
	finder := find.NewFinder(vc.Client)
	dc, err := finder.DefaultDatacenter(ctx)
	Expect(err).NotTo(HaveOccurred())
	ds, err := finder.SetDatacenter(dc).DefaultDatastore(ctx)
	Expect(err).NotTo(HaveOccurred())
	createDisk := func(name string) string {
		GinkgoHelper()
		path := ds.Path(name)
		task, err := object.NewVirtualDiskManager(vc.Client).CreateVirtualDisk(ctx, path, dc, &types.FileBackedVirtualDiskSpec{CapacityKb: 1024})
		Expect(err).NotTo(HaveOccurred())
		Expect(task.Wait(ctx)).To(Succeed())
		return path
	}
	previous := createDisk("source-000001.vmdk")
	next := createDisk("source-000002.vmdk")
	a := ac.Appliance
	a.Spec.AttachDisks = []api.AttachedDisk{{VMDKPath: previous}}
	task, err := ac.AttachDisks(ctx, vm)
	Expect(err).NotTo(HaveOccurred())
	Expect(task.Wait(ctx)).To(Succeed())
	a.Status.Exports = []api.ApplianceExport{{VMDKPath: previous}}
	a.Status.Phase = api.PhaseDeployCompleted

	runner := ExportRunner{context: ac}
	step := func() string {
		GinkgoHelper()
		_, err := runner.Run(ctx)
		Expect(err).NotTo(HaveOccurred())
		return a.Status.Phase
	}
	expectWait := func(phase string) {
		GinkgoHelper()
		Expect(step()).To(Equal(phase))
		delay, err := runner.Run(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(delay).To(BeNumerically(">", 0))
		Expect(a.Status.Phase).To(Equal(phase))
	}
	paths := func() map[string]bool {
		GinkgoHelper()
		devices, err := vm.Device(ctx)
		Expect(err).NotTo(HaveOccurred())
		return diskPathsOnVM(devices)
	}
	slowTasks(t, vctx, ac)
	a.Spec.AttachDisks = nil
	expectWait(api.PhaseWaitForShutdown)
	Eventually(ctx, step).Should(Equal(api.PhaseReleaseDisks))
	Expect(vm.PowerState(ctx)).To(Equal(types.VirtualMachinePowerStatePoweredOff))
	Expect(paths()).To(HaveKey(previous))
	expectWait(api.PhaseWaitForReleaseDisks)
	Expect(a.Status.Exports).To(HaveLen(1))
	Eventually(ctx, step).Should(Equal(api.PhaseReleased))
	Expect(paths()).NotTo(HaveKey(previous))
	Expect(a.Status.Exports).To(BeEmpty())

	a.Spec.AttachDisks = []api.AttachedDisk{{VMDKPath: next}}
	expectWait(api.PhaseWaitForAttachDisks)
	Eventually(ctx, step).Should(Equal(api.PhasePowerOn))
	Expect(vm.PowerState(ctx)).To(Equal(types.VirtualMachinePowerStatePoweredOff))
	Expect(paths()).To(HaveKey(next))
	Expect(step()).To(Equal(api.PhaseWaitForPowerOn))
	Eventually(ctx, vm.PowerState).Should(Equal(types.VirtualMachinePowerStatePoweredOn))
}, SpecTimeout(30*time.Second))
