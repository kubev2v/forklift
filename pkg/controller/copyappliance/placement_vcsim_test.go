package copyappliance

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/types"
	core "k8s.io/api/core/v1"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
)

var _ = It("resolves the current clone source and the provider's datacenter from the referenced template", func(ctx SpecContext) {
	model := simulator.VPX()
	model.Datacenter = 2
	model.Machine = 0
	Expect(model.Create()).To(Succeed())
	DeferCleanup(model.Remove)
	server := model.Service.NewServer()
	DeferCleanup(server.Close)
	password, _ := server.URL.User.Password()
	secret := &core.Secret{Data: map[string][]byte{
		"user": []byte(server.URL.User.Username()), "password": []byte(password), api.Insecure: []byte("true"),
	}}
	provider := testProvider()
	provider.Namespace = "providers"
	secret.Name, secret.Namespace = "vcenter-creds", provider.Namespace
	provider.Spec.Secret = core.ObjectReference{Namespace: secret.Namespace, Name: secret.Name}
	provider.Spec.URL = server.URL.String()
	provider.Spec.Settings[api.Datacenter] = "DC1"
	template := testCopyApplianceTemplate()
	template.Spec.Provider = core.ObjectReference{Namespace: provider.Namespace, Name: provider.Name}
	appliance := testAppliance()
	appliance.Spec.CopyApplianceTemplate.Namespace = ""
	for _, entity := range model.Map().All("Datacenter") {
		dc := entity.(*simulator.Datacenter)
		if dc.Name == "DC1" {
			appliance.Spec.Folder = ref.Ref{ID: dc.VmFolder.Value, Name: "ignored"}
			break
		}
	}
	r := testReconciler(GinkgoTB(), appliance, template, provider, secret)
	source, err := r.resolveTemplate(ctx, appliance, true)
	Expect(err).NotTo(HaveOccurred())
	ac, err := r.ApplianceContext(ctx, appliance, source)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(ac.Close)
	Expect(ac.templateMoRef).To(Equal(template.Status.Template.Moref))
	Expect(ac.folder.InventoryPath).To(Equal("/DC1/vm"))
	folder, err := ac.finder.DefaultFolder(ctx)
	Expect(err).NotTo(HaveOccurred())
	Expect(folder.Reference()).To(Equal(ac.folder.Reference()))
})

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
	template, err := finder.VirtualMachine(ctx, folder.InventoryPath+"/"+templateName)
	Expect(err).NotTo(HaveOccurred())
	a.Spec.Datastore = ref.Ref{ID: ds.Reference().Value}
	a.Spec.Folder = ref.Ref{ID: folder.Reference().Value}
	a.Spec.AttachDisks = nil
	a.Spec.ResourcePool = nil
	ac := &ApplianceContext{Appliance: a, VCenter: vc, finder: finder, folder: folder, Log: testLog(), templateMoRef: template.Reference().Value}
	stop, err := template.PowerOff(ctx)
	Expect(err).NotTo(HaveOccurred())
	Expect(stop.Wait(ctx)).To(Succeed())
	Expect(template.MarkAsTemplate(ctx)).To(Succeed())
	want, err := finder.ResourcePool(ctx, root)
	Expect(err).NotTo(HaveOccurred())
	if override != "" && !missing {
		want, err = want.Create(ctx, "child", types.DefaultResourceConfigSpec())
		Expect(err).NotTo(HaveOccurred())
		a.Spec.ResourcePool = &ref.Ref{ID: want.Reference().Value}
	} else if missing {
		a.Spec.ResourcePool = &ref.Ref{ID: override}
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
	// A retry after clone completion must adopt the VM even when spec.folder is an ID.
	task, err = ac.CloneVM(ctx)
	Expect(err).NotTo(HaveOccurred())
	Expect(task).To(BeNil())
	Expect(a.Status.MoRef).To(Equal(clone.Reference().Value))
},
	Entry("defaults to the template cluster's root", "DC0_C0_RP0_VM0", "/DC0/host/DC0_C0/Resources", "", false),
	Entry("defaults to the standalone host's root", "DC0_H0_VM0", "/DC0/host/DC0_H0/Resources", "", false),
	Entry("uses an explicit child pool", "DC0_C0_RP0_VM0", "/DC0/host/DC0_C0/Resources", "child", false),
	Entry("rejects an invalid override", "DC0_C0_RP0_VM0", "/DC0/host/DC0_C0/Resources", "resgroup-999999", true),
)
