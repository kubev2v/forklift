package migrator

import (
	"context"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	vmbuild "github.com/kubev2v/forklift/pkg/provider/vmbuild"

	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"

	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeClient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/provider/web/base"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
)

const (
	testMigrationUID = "mig-uid-1"
	testPlanUID      = "plan-uid-1"
	targetNS         = "target-ns"
	sourceNS         = "source-ns"
)

// fakeVSphereInventory serves the single template fixture for source-side
// lookups.
type fakeVSphereInventory struct {
	vm *model.VM
}

func (f *fakeVSphereInventory) Finder() base.Finder { return nil }
func (f *fakeVSphereInventory) Get(resource interface{}, id string) error {
	return base.NotFoundError{}
}
func (f *fakeVSphereInventory) List(list interface{}, param ...base.Param) error {
	if out, ok := list.(*[]model.VM); ok {
		*out = []model.VM{*f.vm}
		return nil
	}
	return base.NotFoundError{}
}
func (f *fakeVSphereInventory) Watch(resource interface{}, h base.EventHandler) (*base.Watch, error) {
	return nil, base.NotFoundError{}
}
func (f *fakeVSphereInventory) Find(resource interface{}, r ref.Ref) error {
	switch res := resource.(type) {
	case *model.VM:
		*res = *f.vm
		return nil
	}
	return base.NotFoundError{}
}
func (f *fakeVSphereInventory) VM(r *ref.Ref) (interface{}, error) { return f.vm, nil }
func (f *fakeVSphereInventory) Workload(r *ref.Ref) (interface{}, error) {
	return &model.Workload{VM: *f.vm}, nil
}
func (f *fakeVSphereInventory) Network(r *ref.Ref) (interface{}, error) {
	return nil, base.NotFoundError{}
}
func (f *fakeVSphereInventory) Storage(r *ref.Ref) (interface{}, error) {
	return nil, base.NotFoundError{}
}
func (f *fakeVSphereInventory) Host(r *ref.Ref) (interface{}, error) {
	return nil, base.NotFoundError{}
}

func templateFixtureVM() *model.VM {
	return &model.VM{
		VM1: model.VM1{
			VM0:        model.VM0{ID: "vm-1", Name: "src-template"},
			IsTemplate: true,
			PowerState: "poweredOff",
			Disks: []vsphere.Disk{
				{Key: 2000, File: "[ds] vm/root.vmdk", Capacity: 10 << 30, Bus: vsphere.SCSI, ControllerKey: 100, UnitNumber: 0},
			},
		},
		CpuCount:       2,
		CoresPerSocket: 2,
		MemoryMB:       4096,
		GuestName:      "Red Hat Enterprise Linux 9",
		GuestID:        "rhel9_64Guest",
		Firmware:       "bios",
	}
}

func diskPVC(name string) *core.PersistentVolumeClaim {
	return &core.PersistentVolumeClaim{
		ObjectMeta: meta.ObjectMeta{
			Name:      name,
			Namespace: targetNS,
			Labels: map[string]string{
				"migration": testMigrationUID,
				"plan":      testPlanUID,
				"vmID":      "vm-1",
			},
			Annotations: map[string]string{
				"forklift.konveyor.io/disk-source": "[ds] vm/root.vmdk",
				"forklift.konveyor.io/disk-index":  "0",
			},
		},
	}
}

func diskDV(name string) *cdi.DataVolume {
	return &cdi.DataVolume{
		ObjectMeta: meta.ObjectMeta{
			Name:      name,
			Namespace: targetNS,
			Labels: map[string]string{
				"migration": testMigrationUID,
				"plan":      testPlanUID,
				"vmID":      "vm-1",
			},
		},
	}
}

func schemeWithVMTemplate() *runtime.Scheme {
	scheme := runtime.NewScheme()
	_ = core.AddToScheme(scheme)
	_ = cdi.AddToScheme(scheme)
	_ = api.SchemeBuilder.AddToScheme(scheme)
	gv := schema.GroupVersion{Group: vmbuild.VMTemplateAPIGroup, Version: vmbuild.VMTemplateAPIVersion}
	meta.AddToGroupVersion(scheme, gv)
	scheme.AddKnownTypeWithName(gv.WithKind("VirtualMachineTemplate"), &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(gv.WithKind("VirtualMachineTemplateList"), &unstructured.UnstructuredList{})
	return scheme
}

func TestExecutePhaseCreateTemplateEndToEnd(t *testing.T) {
	scheme := schemeWithVMTemplate()

	mgmtClient := fakeClient.NewClientBuilder().WithScheme(scheme).Build()
	destClient := fakeClient.NewClientBuilder().WithScheme(scheme).WithObjects(
		diskPVC("root-pvc"),
		diskDV("root-dv"),
	).Build()

	vsphereType := api.VSphere
	sourceProvider := &api.Provider{
		ObjectMeta: meta.ObjectMeta{Name: "source", Namespace: sourceNS},
		Spec:       api.ProviderSpec{Type: &vsphereType},
	}
	hostType := api.OpenShift
	destProvider := &api.Provider{
		ObjectMeta: meta.ObjectMeta{Name: "host", Namespace: targetNS},
		Spec:       api.ProviderSpec{Type: &hostType},
	}

	p := &api.Plan{
		ObjectMeta: meta.ObjectMeta{Name: "template-plan", Namespace: sourceNS, UID: testPlanUID},
		Spec: api.PlanSpec{
			Type:            api.MigrationTemplate,
			TargetNamespace: targetNS,
			VMs: []plan.VM{
				{Ref: ref.Ref{ID: "vm-1", Name: "src-template"}},
			},
		},
	}
	p.Provider.Source = sourceProvider
	p.Provider.Destination = destProvider
	p.Secret = &core.Secret{}

	migration := &api.Migration{
		ObjectMeta: meta.ObjectMeta{Name: "mig", Namespace: sourceNS, UID: testMigrationUID},
	}

	ctx := &plancontext.Context{
		Client:    mgmtClient,
		Plan:      p,
		Migration: migration,
		Source: plancontext.Source{
			Provider:  sourceProvider,
			Inventory: &fakeVSphereInventory{vm: templateFixtureVM()},
			Secret:    &core.Secret{},
		},
		Destination: plancontext.Destination{
			Client:    destClient,
			Provider:  destProvider,
			Inventory: &fakeVSphereInventory{vm: templateFixtureVM()},
		},
		Log: logging.WithName("migrator-integration-test"),
	}
	ctx.Labeler = plancontext.Labeler{Context: ctx}

	m, err := New(ctx)
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	vm := &plan.VMStatus{
		VM: plan.VM{
			Ref: ref.Ref{ID: "vm-1", Name: "src-template"},
		},
		Phase: PhaseCreateTemplate,
	}

	pipeline, err := m.Pipeline(vm.VM)
	if err != nil {
		t.Fatalf("Pipeline() = %v", err)
	}
	vm.Pipeline = pipeline

	// Pipeline contains the CreateTemplate step, not VirtualMachineCreation.
	step, found := vm.FindStep(CreateTemplate)
	if !found {
		t.Fatalf("pipeline missing CreateTemplate step")
	}
	if step.Description != "Create template." {
		t.Errorf("CreateTemplate description = %q", step.Description)
	}
	if _, found := vm.FindStep("VirtualMachineCreation"); found {
		t.Errorf("pipeline must not contain VirtualMachineCreation")
	}

	ok, err := m.ExecutePhase(vm)
	if err != nil {
		t.Fatalf("ExecutePhase() = %v", err)
	}
	if !ok {
		t.Fatal("ExecutePhase() returned ok=false")
	}
	if vm.Error != nil && len(vm.Error.Reasons) > 0 {
		t.Fatalf("ExecutePhase() recorded error: %v", vm.Error.Reasons)
	}

	// VMTemplate exists on the destination with the migration labels.
	gvk := schema.GroupVersionKind{Group: vmbuild.VMTemplateAPIGroup, Version: vmbuild.VMTemplateAPIVersion, Kind: vmbuild.VMTemplateKind}
	created := &unstructured.Unstructured{}
	created.SetGroupVersionKind(gvk)
	if err := destClient.Get(context.TODO(), client.ObjectKey{Name: "src-template", Namespace: targetNS}, created); err != nil {
		t.Fatalf("get VMTemplate: %v", err)
	}
	gotLabels := created.GetLabels()
	for k, v := range map[string]string{
		"migration": testMigrationUID,
		"plan":      testPlanUID,
		"vmID":      "vm-1",
		"resource":  "vmtemplate-config",
	} {
		if gotLabels[k] != v {
			t.Errorf("VMTemplate label %q = %q, want %q (all labels: %v)", k, gotLabels[k], v, gotLabels)
		}
	}

	// PVC references the VMTemplate and carries migration-done.
	pvc := &core.PersistentVolumeClaim{}
	if err := destClient.Get(context.TODO(), client.ObjectKey{Name: "root-pvc", Namespace: targetNS}, pvc); err != nil {
		t.Fatalf("get PVC: %v", err)
	}
	if len(pvc.OwnerReferences) == 0 {
		t.Fatal("PVC has no owner reference")
	}
	owner := pvc.OwnerReferences[0]
	if owner.Kind != vmbuild.VMTemplateKind || owner.Name != "src-template" {
		t.Errorf("PVC owner = %s/%s, want %s/src-template", owner.Kind, owner.Name, vmbuild.VMTemplateKind)
	}
	if pvc.Labels["migration-done"] != testMigrationUID {
		t.Errorf("PVC migration-done = %q, want %q", pvc.Labels["migration-done"], testMigrationUID)
	}

	// The DataVolume is deleted by the post-create cleanup.
	dv := &cdi.DataVolume{}
	if err := destClient.Get(context.TODO(), client.ObjectKey{Name: "root-dv", Namespace: targetNS}, dv); err == nil {
		t.Fatal("DataVolume root-dv still exists; expected cleanup to delete it")
	} else if !apierrors.IsNotFound(err) {
		t.Fatalf("get DataVolume: %v", err)
	}

	// Phase advances to Completed (non-Windows guest).
	if vm.Phase != api.PhaseCompleted {
		t.Errorf("vm.Phase = %q, want %q", vm.Phase, api.PhaseCompleted)
	}
}
