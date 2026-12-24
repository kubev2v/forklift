package plan

import (
	"context"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	"github.com/kubev2v/forklift/pkg/controller/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	vspheremodel "github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	webbase "github.com/kubev2v/forklift/pkg/controller/provider/web/base"
	"github.com/kubev2v/forklift/pkg/controller/provider/web/ocp"
	"github.com/kubev2v/forklift/pkg/provider/vmbuild"
	vmwtvalidator "github.com/kubev2v/forklift/pkg/provider/vmwaretemplate/controller/validator"

	"github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"

	ginkgo "github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"

	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"

	fakeClient "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// fakeInventory is a minimal web.Client implementation for plan-validation
// tests: it serves a fixed vSphere VM (or refuses with an error) for the
// source side, an empty destination side, and an empty host inventory.
type fakeInventory struct {
	vm    *vsphere.VM
	vmErr error
	// destVM makes VM() fail with NotFoundError for destination lookups.
	destVM bool
}

func (f *fakeInventory) Finder() webbase.Finder { return nil }

func (f *fakeInventory) Get(resource interface{}, id string) error {
	return webbase.NotFoundError{}
}

func (f *fakeInventory) List(list interface{}, param ...webbase.Param) error {
	// Destination inventory: list of OpenShift VMs, return empty.
	if out, ok := list.(*[]ocp.VM); ok {
		*out = []ocp.VM{}
		return nil
	}
	// vSphere source inventory: list of VMs, serve the fixture VM so
	// shared-disk validation can walk it.
	if out, ok := list.(*[]vsphere.VM); ok {
		if f.vm == nil {
			*out = nil
			return nil
		}
		*out = []vsphere.VM{*f.vm}
		return nil
	}
	return webbase.NotFoundError{}
}

func (f *fakeInventory) Watch(resource interface{}, h webbase.EventHandler) (*webbase.Watch, error) {
	return nil, webbase.NotFoundError{}
}

func (f *fakeInventory) Find(resource interface{}, r ref.Ref) error {
	switch res := resource.(type) {
	case *vsphere.Host:
		*res = vsphere.Host{}
		return nil
	case *vsphere.VM:
		if f.vm == nil {
			return webbase.NotFoundError{}
		}
		*res = *f.vm
		return nil
	case *vsphere.Workload:
		if f.vm == nil {
			return webbase.NotFoundError{}
		}
		*res = vsphere.Workload{VM: *f.vm}
		return nil
	}
	return webbase.NotFoundError{}
}

func (f *fakeInventory) VM(r *ref.Ref) (interface{}, error) {
	if f.destVM {
		return nil, webbase.NotFoundError{}
	}
	if f.vmErr != nil {
		return nil, f.vmErr
	}
	if f.vm == nil {
		return nil, webbase.NotFoundError{}
	}
	return f.vm, nil
}

func (f *fakeInventory) Workload(r *ref.Ref) (interface{}, error) {
	if f.vm == nil {
		return nil, webbase.NotFoundError{}
	}
	return &vsphere.Workload{VM: *f.vm}, nil
}

func (f *fakeInventory) Network(r *ref.Ref) (interface{}, error) { return nil, webbase.NotFoundError{} }
func (f *fakeInventory) Storage(r *ref.Ref) (interface{}, error) { return nil, webbase.NotFoundError{} }
func (f *fakeInventory) Host(r *ref.Ref) (interface{}, error)    { return nil, webbase.NotFoundError{} }

func templatePlanFixture(providerType api.ProviderType, mutate func(*api.Plan)) *api.Plan {
	p := &api.Plan{
		ObjectMeta: meta.ObjectMeta{Name: "plan-1", Namespace: "ns"},
		Spec: api.PlanSpec{
			Type:            api.MigrationTemplate,
			TargetNamespace: "target-ns",
			VMs: []plan.VM{
				{Ref: ref.Ref{ID: "vm-1", Name: "src-template"}},
			},
		},
	}
	p.Spec.Provider.Source = core.ObjectReference{Name: "source", Namespace: "ns"}
	p.Spec.Provider.Destination = core.ObjectReference{Name: "destination", Namespace: "ns"}
	p.Provider.Source = &api.Provider{Spec: api.ProviderSpec{Type: ptr.To(providerType)}}
	p.Provider.Destination = &api.Provider{Spec: api.ProviderSpec{Type: ptr.To(api.OpenShift)}}
	if mutate != nil {
		mutate(p)
	}
	return p
}

func templateCtx(p *api.Plan, inv *fakeInventory) *plancontext.Context {
	scheme := runtime.NewScheme()
	_ = core.AddToScheme(scheme)
	gv := schema.GroupVersion{Group: vmbuild.VMTemplateAPIGroup, Version: vmbuild.VMTemplateAPIVersion}
	meta.AddToGroupVersion(scheme, gv)
	scheme.AddKnownTypeWithName(gv.WithKind(vmbuild.VMTemplateKind), &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(gv.WithKind(vmbuild.VMTemplateKind+"List"), &unstructured.UnstructuredList{})
	fake := fakeClient.NewClientBuilder().WithScheme(scheme).Build()
	return &plancontext.Context{
		Client: fake,
		Plan:   p,
		Source: plancontext.Source{
			Provider:  p.Provider.Source,
			Inventory: inv,
			Secret:    &core.Secret{},
		},
		Destination: plancontext.Destination{
			Client:    fake,
			Provider:  p.Provider.Destination,
			Inventory: &fakeInventory{destVM: true},
		},
	}
}

func templateVMFixture(isTemplate bool) *vsphere.VM {
	return &vsphere.VM{
		VM1: vsphere.VM1{
			VM0: vsphere.VM0{
				ID:   "vm-1",
				Name: "src-template",
			},
			IsTemplate: isTemplate,
			PowerState: "poweredOff",
			Disks: []vspheremodel.Disk{
				{Key: 2000, File: "[ds] vm/root.vmdk", Capacity: 10 << 30, Bus: "scsi", Datastore: vspheremodel.Ref{Kind: "Datastore", ID: "ds-1"}},
			},
		},
		CpuCount:       2,
		CoresPerSocket: 1,
		MemoryMB:       4096,
		GuestName:      "Red Hat Enterprise Linux 9",
		GuestID:        "rhel9_64Guest",
	}
}

var _ = ginkgo.Describe("template migration validation", func() {
	var (
		reconciler *Reconciler
	)

	ginkgo.BeforeEach(func() {
		reconciler = &Reconciler{base.Reconciler{}, nil}
	})

	ginkgo.It("validateMigrationType passes for vSphere source with template type", func() {
		p := templatePlanFixture(api.VSphere, nil)
		ctx := &plancontext.Context{Plan: p}
		err := reconciler.validateMigrationType(ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(VMMigrationTypeUnsupported)).To(gomega.BeFalse())
		gomega.Expect(p.Status.HasCondition(MigrationTypeNotValid)).To(gomega.BeFalse())
	})

	ginkgo.It("validateMigrationType rejects template type for non-vSphere source", func() {
		p := templatePlanFixture(api.Ova, nil)
		ctx := &plancontext.Context{Plan: p}
		err := reconciler.validateMigrationType(ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(MigrationTypeNotValid)).To(gomega.BeTrue())
	})

	ginkgo.It("validateMigrationType rejects template type combined with warm: true", func() {
		p := templatePlanFixture(api.VSphere, func(p *api.Plan) { p.Spec.Warm = true })
		ctx := &plancontext.Context{Plan: p}
		err := reconciler.validateMigrationType(ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(MigrationTypeNotValid)).To(gomega.BeTrue())
	})

	ginkgo.It("validateVM passes for a template plan selecting a template", func() {
		p := templatePlanFixture(api.VSphere, nil)
		inv := &fakeInventory{vm: templateVMFixture(true)}
		ctx := templateCtx(p, inv)
		err := reconciler.validateVM(p, ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(vmwtvalidator.VMNotATemplate)).To(gomega.BeFalse())
		gomega.Expect(p.Status.HasCondition(vmwtvalidator.VMIsATemplate)).To(gomega.BeFalse())
	})

	ginkgo.It("validateVM rejects a template plan selecting a regular VM", func() {
		p := templatePlanFixture(api.VSphere, nil)
		inv := &fakeInventory{vm: templateVMFixture(false)}
		ctx := templateCtx(p, inv)
		err := reconciler.validateVM(p, ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(vmwtvalidator.VMNotATemplate)).To(gomega.BeTrue())
		cnd := findCondition(p, vmwtvalidator.VMNotATemplate)
		gomega.Expect(cnd).NotTo(gomega.BeNil())
		gomega.Expect(cnd.Category).To(gomega.Equal(api.CategoryCritical))
		gomega.Expect(cnd.Items[0]).To(gomega.ContainSubstring("vm-1"))
	})

	ginkgo.It("validateVM rejects a cold plan selecting a template VM", func() {
		p := templatePlanFixture(api.VSphere, func(p *api.Plan) {
			p.Spec.Type = api.MigrationCold
		})
		inv := &fakeInventory{vm: templateVMFixture(true)}
		ctx := templateCtx(p, inv)
		err := reconciler.validateVM(p, ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(vmwtvalidator.VMIsATemplate)).To(gomega.BeTrue())
		gomega.Expect(p.Status.HasCondition(vmwtvalidator.VMNotATemplate)).To(gomega.BeFalse())
		cnd := findCondition(p, vmwtvalidator.VMIsATemplate)
		gomega.Expect(cnd).NotTo(gomega.BeNil())
		gomega.Expect(cnd.Category).To(gomega.Equal(api.CategoryCritical))
		gomega.Expect(cnd.Items[0]).To(gomega.ContainSubstring("vm-1"))
	})

	ginkgo.It("validateVM passes for a cold plan selecting a regular VM", func() {
		p := templatePlanFixture(api.VSphere, func(p *api.Plan) {
			p.Spec.Type = api.MigrationCold
		})
		inv := &fakeInventory{vm: templateVMFixture(false)}
		ctx := templateCtx(p, inv)
		err := reconciler.validateVM(p, ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(vmwtvalidator.VMIsATemplate)).To(gomega.BeFalse())
		gomega.Expect(p.Status.HasCondition(vmwtvalidator.VMNotATemplate)).To(gomega.BeFalse())
	})

	ginkgo.It("validateVM rejects a warm plan selecting a template VM", func() {
		p := templatePlanFixture(api.VSphere, func(p *api.Plan) {
			p.Spec.Type = api.MigrationWarm
			p.Spec.Warm = true
		})
		inv := &fakeInventory{vm: templateVMFixture(true)}
		ctx := templateCtx(p, inv)
		err := reconciler.validateVM(p, ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(vmwtvalidator.VMIsATemplate)).To(gomega.BeTrue())
	})

	ginkgo.It("validateVM rejects a template plan with excludeDisks", func() {
		p := templatePlanFixture(api.VSphere, func(p *api.Plan) {
			p.Spec.VMs[0].ExcludeDisks = []string{"scsi:0:1"}
		})
		inv := &fakeInventory{vm: templateVMFixture(true)}
		ctx := templateCtx(p, inv)
		err := reconciler.validateVM(p, ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(vmwtvalidator.TemplateExcludeDisksNotSupported)).To(gomega.BeTrue())
		cnd := findCondition(p, vmwtvalidator.TemplateExcludeDisksNotSupported)
		gomega.Expect(cnd).NotTo(gomega.BeNil())
		gomega.Expect(cnd.Category).To(gomega.Equal(api.CategoryCritical))
		gomega.Expect(cnd.Items[0]).To(gomega.ContainSubstring("vm-1"))
	})

	ginkgo.It("validateVM rejects a template plan with shared disks", func() {
		p := templatePlanFixture(api.VSphere, nil)
		vm := templateVMFixture(true)
		vm.Disks = append(vm.Disks, vspheremodel.Disk{
			Key: 2001, File: "[ds] vm/shared.vmdk", Capacity: 1 << 30, Bus: "scsi", Shared: true,
			Datastore: vspheremodel.Ref{Kind: "Datastore", ID: "ds-1"},
		})
		inv := &fakeInventory{vm: vm}
		ctx := templateCtx(p, inv)
		err := reconciler.validateVM(p, ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(vmwtvalidator.TemplateSharedDisksNotSupported)).To(gomega.BeTrue())
		cnd := findCondition(p, vmwtvalidator.TemplateSharedDisksNotSupported)
		gomega.Expect(cnd).NotTo(gomega.BeNil())
		gomega.Expect(cnd.Category).To(gomega.Equal(api.CategoryCritical))
		gomega.Expect(cnd.Items[0]).To(gomega.ContainSubstring("vm-1"))
	})

	ginkgo.It("validateVM flags an existing VMTemplate for template plans", func() {
		p := templatePlanFixture(api.VSphere, nil)
		inv := &fakeInventory{vm: templateVMFixture(true)}
		ctx := templateCtx(p, inv)
		tmpl := &unstructured.Unstructured{}
		tmpl.SetGroupVersionKind(schema.GroupVersionKind{
			Group:   vmbuild.VMTemplateAPIGroup,
			Version: vmbuild.VMTemplateAPIVersion,
			Kind:    vmbuild.VMTemplateKind,
		})
		tmpl.SetName("src-template")
		tmpl.SetNamespace("target-ns")
		gomega.Expect(ctx.Destination.Client.Create(context.TODO(), tmpl)).To(gomega.Succeed())

		err := reconciler.validateVM(p, ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(VMAlreadyExists)).To(gomega.BeTrue())
	})

	ginkgo.It("validateVM does not flag a same-named VM for template plans", func() {
		// The destination inventory finds a same-named VM, but a template
		// plan publishes a VMTemplate and must not be blocked by it.
		p := templatePlanFixture(api.VSphere, nil)
		inv := &fakeInventory{vm: templateVMFixture(true)}
		ctx := templateCtx(p, inv)
		ctx.Destination.Inventory = &fakeInventory{vm: templateVMFixture(true)}
		err := reconciler.validateVM(p, ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(VMAlreadyExists)).To(gomega.BeFalse())
	})

	ginkgo.It("validateVM leaves excludeDisks unchecked on cold plans", func() {
		p := templatePlanFixture(api.VSphere, func(p *api.Plan) {
			p.Spec.Type = api.MigrationCold
			p.Spec.VMs[0].ExcludeDisks = []string{"scsi:0:1"}
		})
		inv := &fakeInventory{vm: templateVMFixture(false)}
		ctx := templateCtx(p, inv)
		err := reconciler.validateVM(p, ctx)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(p.Status.HasCondition(vmwtvalidator.TemplateExcludeDisksNotSupported)).To(gomega.BeFalse())
		gomega.Expect(p.Status.HasCondition(vmwtvalidator.TemplateSharedDisksNotSupported)).To(gomega.BeFalse())
	})
})

func findCondition(p *api.Plan, conditionType string) *libcnd.Condition {
	return p.Status.FindCondition(conditionType)
}
