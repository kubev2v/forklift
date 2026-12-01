package copyappliance

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/types"
)

var _ = DescribeTable("Clone resource pool placement", func(ctx SpecContext, templateName, root, override string, missing bool) {
	_, _, vc := simulatedVCenter(GinkgoTB()) // One standalone host and one cluster.
	finder := find.NewFinder(vc.Client, false)
	dc, err := finder.DefaultDatacenter(ctx)
	Expect(err).NotTo(HaveOccurred())
	folder, err := finder.SetDatacenter(dc).DefaultFolder(ctx)
	Expect(err).NotTo(HaveOccurred())
	ds, err := finder.DefaultDatastore(ctx)
	Expect(err).NotTo(HaveOccurred())
	a := testAppliance()
	a.Spec.Template = folder.InventoryPath + "/" + templateName
	a.Spec.Datastore = ds.InventoryPath
	a.Spec.Folder = folder.InventoryPath
	a.Spec.AttachDisks = nil
	a.Spec.ResourcePool = override
	ac := &ApplianceContext{Appliance: a, VCenter: vc, finder: finder, folder: folder, Log: testLog()}
	template, err := finder.VirtualMachine(ctx, a.Spec.Template)
	Expect(err).NotTo(HaveOccurred())
	stop, err := template.PowerOff(ctx)
	Expect(err).NotTo(HaveOccurred())
	Expect(stop.Wait(ctx)).To(Succeed())
	Expect(template.MarkAsTemplate(ctx)).To(Succeed())
	want, err := finder.ResourcePool(ctx, root)
	Expect(err).NotTo(HaveOccurred())
	if override != "" && !missing {
		want, err = want.Create(ctx, "child", types.DefaultResourceConfigSpec())
		Expect(err).NotTo(HaveOccurred())
	}
	task, err := ac.CloneVM(ctx)
	if missing {
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(override))
		Expect(task).To(BeNil())
		return
	}
	Expect(err).NotTo(HaveOccurred())
	info, err := task.WaitForResult(ctx)
	Expect(err).NotTo(HaveOccurred())
	clone := object.NewVirtualMachine(vc.Client, info.Result.(types.ManagedObjectReference))
	pool, err := clone.ResourcePool(ctx)
	Expect(err).NotTo(HaveOccurred())
	Expect(pool.Reference()).To(Equal(want.Reference()))
},
	Entry("defaults to the template cluster's root", "DC0_C0_RP0_VM0", "/DC0/host/DC0_C0/Resources", "", false),
	Entry("defaults to the standalone host's root", "DC0_H0_VM0", "/DC0/host/DC0_H0/Resources", "", false),
	Entry("uses an explicit child pool", "DC0_C0_RP0_VM0", "/DC0/host/DC0_C0/Resources", "/DC0/host/DC0_C0/Resources/child", false),
	Entry("rejects an invalid override", "DC0_C0_RP0_VM0", "/DC0/host/DC0_C0/Resources", "/DC0/host/DC0_C0/Resources/missing", true),
)
