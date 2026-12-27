package ensurer

import (
	"context"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	webbase "github.com/kubev2v/forklift/pkg/controller/provider/web/base"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	vmbuild "github.com/kubev2v/forklift/pkg/provider/vmbuild"

	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"

	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeClient "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	testMigrationUID = "mig-uid-1"
	testPlanUID      = "plan-uid-1"
	targetNS         = "target-ns"
)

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

func testContext(client client.Client) *plancontext.Context {
	hostType := api.OpenShift
	destProvider := &api.Provider{
		ObjectMeta: meta.ObjectMeta{Name: "host", Namespace: targetNS},
		Spec:       api.ProviderSpec{Type: &hostType},
	}
	srcType := api.VSphere
	srcProvider := &api.Provider{
		ObjectMeta: meta.ObjectMeta{Name: "source", Namespace: "source-ns"},
		Spec:       api.ProviderSpec{Type: &srcType},
	}
	p := &api.Plan{
		ObjectMeta: meta.ObjectMeta{Name: "template-plan", Namespace: "source-ns", UID: testPlanUID},
		Spec: api.PlanSpec{
			Type:            api.MigrationTemplate,
			TargetNamespace: targetNS,
		},
	}
	p.Provider.Source = srcProvider
	p.Provider.Destination = destProvider
	p.Secret = &core.Secret{}

	ctx := &plancontext.Context{
		Client: client,
		Plan:   p,
		Migration: &api.Migration{
			ObjectMeta: meta.ObjectMeta{Name: "mig", Namespace: "source-ns", UID: testMigrationUID},
		},
		Source:      plancontext.Source{Provider: srcProvider, Secret: &core.Secret{}},
		Destination: plancontext.Destination{Client: client, Provider: destProvider},
		Log:         logging.WithName("ensurer-test"),
	}
	ctx.Labeler = plancontext.Labeler{Context: ctx}
	return ctx
}

func templateObject() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": vmbuild.VMTemplateAPIGroup + "/" + vmbuild.VMTemplateAPIVersion,
		"kind":       vmbuild.VMTemplateKind,
		"metadata": map[string]interface{}{
			"name":      "src-template",
			"namespace": targetNS,
		},
		"spec": map[string]interface{}{},
	}}
}

func testStatus() *plan.VMStatus {
	return &plan.VMStatus{
		VM: plan.VM{Ref: ref.Ref{ID: "vm-1", Name: "src-template"}},
	}
}

func TestVirtualMachineTemplateCreatesAndAdopts(t *testing.T) {
	scheme := schemeWithVMTemplate()
	destClient := fakeClient.NewClientBuilder().WithScheme(scheme).WithObjects(
		diskPVC("root-pvc"),
		diskDV("root-dv"),
	).Build()
	ctx := testContext(destClient)
	e := New(ctx)

	obj := templateObject()
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   vmbuild.VMTemplateAPIGroup,
		Version: vmbuild.VMTemplateAPIVersion,
		Kind:    vmbuild.VMTemplateKind,
	})
	if err := e.VirtualMachineTemplate(testStatus(), obj); err != nil {
		t.Fatalf("VirtualMachineTemplate: %v", err)
	}

	// Template created with migration labels.
	created := &unstructured.Unstructured{}
	created.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   vmbuild.VMTemplateAPIGroup,
		Version: vmbuild.VMTemplateAPIVersion,
		Kind:    vmbuild.VMTemplateKind,
	})
	key := client.ObjectKey{Name: "src-template", Namespace: targetNS}
	if err := destClient.Get(context.TODO(), key, created); err != nil {
		t.Fatalf("get VMTemplate: %v", err)
	}
	for k, v := range map[string]string{
		"migration": testMigrationUID,
		"plan":      testPlanUID,
		"vmID":      "vm-1",
		"resource":  "vmtemplate-config",
	} {
		if got := created.GetLabels()[k]; got != v {
			t.Errorf("VMTemplate label %q = %q, want %q", k, got, v)
		}
	}

	// PVC adopted: ownerRef + migration-done.
	pvc := &core.PersistentVolumeClaim{}
	if err := destClient.Get(context.TODO(), client.ObjectKey{Name: "root-pvc", Namespace: targetNS}, pvc); err != nil {
		t.Fatalf("get PVC: %v", err)
	}
	if len(pvc.OwnerReferences) != 1 || pvc.OwnerReferences[0].Kind != vmbuild.VMTemplateKind || pvc.OwnerReferences[0].Name != "src-template" {
		t.Fatalf("PVC owner refs = %+v", pvc.OwnerReferences)
	}
	if pvc.Labels["migration-done"] != testMigrationUID {
		t.Errorf("PVC migration-done = %q", pvc.Labels["migration-done"])
	}

	// DV adopted: ownerRef + migration-done.
	dv := &cdi.DataVolume{}
	if err := destClient.Get(context.TODO(), client.ObjectKey{Name: "root-dv", Namespace: targetNS}, dv); err != nil {
		t.Fatalf("get DV: %v", err)
	}
	if len(dv.OwnerReferences) != 1 || dv.OwnerReferences[0].Kind != vmbuild.VMTemplateKind || dv.OwnerReferences[0].Name != "src-template" {
		t.Fatalf("DV owner refs = %+v", dv.OwnerReferences)
	}
	if dv.Labels["migration-done"] != testMigrationUID {
		t.Errorf("DV migration-done = %q", dv.Labels["migration-done"])
	}
}

func TestVirtualMachineTemplateIdempotent(t *testing.T) {
	scheme := schemeWithVMTemplate()
	existing := templateObject()
	existing.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   vmbuild.VMTemplateAPIGroup,
		Version: vmbuild.VMTemplateAPIVersion,
		Kind:    vmbuild.VMTemplateKind,
	})
	// Existing object belongs to this migration (concurrent reconcile) but
	// has none of the bookkeeping labels. Adoption must preserve user labels.
	existing.SetLabels(map[string]string{"custom": "keep", "migration": testMigrationUID, "plan": testPlanUID, "vmID": "vm-1"})

	destClient := fakeClient.NewClientBuilder().WithScheme(scheme).WithObjects(
		existing,
		diskPVC("root-pvc"),
		diskDV("root-dv"),
	).Build()
	ctx := testContext(destClient)
	e := New(ctx)

	obj := templateObject()
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   vmbuild.VMTemplateAPIGroup,
		Version: vmbuild.VMTemplateAPIVersion,
		Kind:    vmbuild.VMTemplateKind,
	})
	if err := e.VirtualMachineTemplate(testStatus(), obj); err != nil {
		t.Fatalf("VirtualMachineTemplate: %v", err)
	}
	// Second call must not fail and must not clobber user labels.
	if err := e.VirtualMachineTemplate(testStatus(), obj); err != nil {
		t.Fatalf("VirtualMachineTemplate (2nd): %v", err)
	}
	created := &unstructured.Unstructured{}
	created.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   vmbuild.VMTemplateAPIGroup,
		Version: vmbuild.VMTemplateAPIVersion,
		Kind:    vmbuild.VMTemplateKind,
	})
	if err := destClient.Get(context.TODO(), client.ObjectKey{Name: "src-template", Namespace: targetNS}, created); err != nil {
		t.Fatalf("get VMTemplate: %v", err)
	}
	if created.GetLabels()["custom"] != "keep" {
		t.Errorf("user label clobbered: %v", created.GetLabels())
	}
	if created.GetLabels()["vmID"] != "vm-1" {
		t.Errorf("migration labels missing: %v", created.GetLabels())
	}
}

func TestDeleteDataVolumesKeepsPVCs(t *testing.T) {
	scheme := schemeWithVMTemplate()
	destClient := fakeClient.NewClientBuilder().WithScheme(scheme).WithObjects(
		diskPVC("root-pvc"),
		diskDV("root-dv"),
	).Build()
	ctx := testContext(destClient)
	e := New(ctx)

	if err := e.DeleteDataVolumes(testStatus()); err != nil {
		t.Fatalf("DeleteDataVolumes: %v", err)
	}

	dv := &cdi.DataVolume{}
	err := destClient.Get(context.TODO(), client.ObjectKey{Name: "root-dv", Namespace: targetNS}, dv)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("DV not deleted: err=%v", err)
	}
	pvc := &core.PersistentVolumeClaim{}
	if err := destClient.Get(context.TODO(), client.ObjectKey{Name: "root-pvc", Namespace: targetNS}, pvc); err != nil {
		t.Fatalf("PVC wrongly deleted: %v", err)
	}
}

func TestVirtualMachineTemplateRejectsForeignSameName(t *testing.T) {
	scheme := schemeWithVMTemplate()
	foreign := templateObject()
	foreign.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   vmbuild.VMTemplateAPIGroup,
		Version: vmbuild.VMTemplateAPIVersion,
		Kind:    vmbuild.VMTemplateKind,
	})
	// A foreign template with the same name must not be adopted.
	foreign.SetLabels(map[string]string{"team": "other"})

	destClient := fakeClient.NewClientBuilder().WithScheme(scheme).WithObjects(foreign).Build()
	ctx := testContext(destClient)
	e := New(ctx)

	obj := templateObject()
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   vmbuild.VMTemplateAPIGroup,
		Version: vmbuild.VMTemplateAPIVersion,
		Kind:    vmbuild.VMTemplateKind,
	})
	if err := e.VirtualMachineTemplate(testStatus(), obj); err == nil {
		t.Fatal("expected error when a foreign VMTemplate with the same name exists")
	}
}

// templateWithCloneSource returns a VMTemplate object whose
// dataVolumeTemplates clone pvcName.
func templateWithCloneSource(pvcName string) *unstructured.Unstructured {
	obj := templateObject()
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   vmbuild.VMTemplateAPIGroup,
		Version: vmbuild.VMTemplateAPIVersion,
		Kind:    vmbuild.VMTemplateKind,
	})
	_ = unstructured.SetNestedSlice(obj.Object, []interface{}{
		map[string]interface{}{
			"spec": map[string]interface{}{
				"source": map[string]interface{}{
					"pvc": map[string]interface{}{"name": pvcName},
				},
			},
		},
	}, "spec", "virtualMachine", "spec", "dataVolumeTemplates")
	return obj
}

// resumeInventory serves the source VM for the resume-conversion UUID
// lookup, every other lookup fails as NotFound.
type resumeInventory struct {
	vm *model.VM
}

func (f *resumeInventory) Finder() webbase.Finder { return nil }

func (f *resumeInventory) Get(resource interface{}, id string) error { return webbase.NotFoundError{} }

func (f *resumeInventory) List(list interface{}, param ...webbase.Param) error {
	return webbase.NotFoundError{}
}

func (f *resumeInventory) Watch(resource interface{}, h webbase.EventHandler) (*webbase.Watch, error) {
	return nil, webbase.NotFoundError{}
}

func (f *resumeInventory) Find(resource interface{}, r ref.Ref) error { return webbase.NotFoundError{} }

func (f *resumeInventory) VM(r *ref.Ref) (interface{}, error) { return f.vm, nil }

func (f *resumeInventory) Workload(r *ref.Ref) (interface{}, error) {
	return nil, webbase.NotFoundError{}
}

func (f *resumeInventory) Network(r *ref.Ref) (interface{}, error) {
	return nil, webbase.NotFoundError{}
}

func (f *resumeInventory) Storage(r *ref.Ref) (interface{}, error) {
	return nil, webbase.NotFoundError{}
}

func (f *resumeInventory) Host(r *ref.Ref) (interface{}, error) { return nil, webbase.NotFoundError{} }

func TestVirtualMachineTemplateRejectsPreviousMigration(t *testing.T) {
	scheme := schemeWithVMTemplate()
	existing := templateWithCloneSource("pvc-old")
	existing.SetLabels(map[string]string{"migration": "old-mig-uid", "plan": testPlanUID, "vmID": "vm-1"})

	destClient := fakeClient.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()
	ctx := testContext(destClient)
	e := New(ctx)

	obj := templateWithCloneSource("pvc-new")
	if err := e.VirtualMachineTemplate(testStatus(), obj); err == nil {
		t.Fatal("expected error when a previous migration's VMTemplate exists")
	}
}

func TestVirtualMachineTemplateReconcilesCloneSources(t *testing.T) {
	scheme := schemeWithVMTemplate()
	existing := templateWithCloneSource("pvc-old")
	existing.SetLabels(map[string]string{"migration": testMigrationUID, "plan": testPlanUID, "vmID": "vm-1"})

	destClient := fakeClient.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()
	ctx := testContext(destClient)
	e := New(ctx)

	// A same-migration retry that re-copied its disks renders new clone
	// sources. The adopted template must be reconciled to them.
	obj := templateWithCloneSource("pvc-new")
	if err := e.VirtualMachineTemplate(testStatus(), obj); err != nil {
		t.Fatalf("VirtualMachineTemplate: %v", err)
	}
	stored := &unstructured.Unstructured{}
	stored.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   vmbuild.VMTemplateAPIGroup,
		Version: vmbuild.VMTemplateAPIVersion,
		Kind:    vmbuild.VMTemplateKind,
	})
	if err := destClient.Get(context.TODO(), client.ObjectKey{Name: "src-template", Namespace: targetNS}, stored); err != nil {
		t.Fatalf("get VMTemplate: %v", err)
	}
	if refs := dataVolumeSourcePVCs(stored); len(refs) != 1 || refs[0] != "pvc-new" {
		t.Errorf("clone sources = %v, want [pvc-new]", refs)
	}
}

func TestVirtualMachineTemplateAdoptsPreviousMigrationOnResume(t *testing.T) {
	scheme := schemeWithVMTemplate()
	existing := templateWithCloneSource("pvc-shared")
	existing.SetLabels(map[string]string{"migration": "old-mig-uid", "plan": testPlanUID, "vmID": "vm-1"})

	destClient := fakeClient.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()
	ctx := testContext(destClient)
	ctx.Source.Inventory = &resumeInventory{vm: &model.VM{UUID: "vm-uuid-1"}}
	ctx.Migration.Spec.ResumeConversion = true
	e := New(ctx)

	// Resume-conversion reuses the same PVCs, so the clone sources match
	// and the previous migration's template is adopted.
	obj := templateWithCloneSource("pvc-shared")
	if err := e.VirtualMachineTemplate(testStatus(), obj); err != nil {
		t.Fatalf("VirtualMachineTemplate: %v", err)
	}
}

func TestVirtualMachineTemplateRejectsResumeWithDifferentSources(t *testing.T) {
	scheme := schemeWithVMTemplate()
	existing := templateWithCloneSource("pvc-old")
	existing.SetLabels(map[string]string{"migration": "old-mig-uid", "plan": testPlanUID, "vmID": "vm-1"})

	destClient := fakeClient.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()
	ctx := testContext(destClient)
	ctx.Source.Inventory = &resumeInventory{vm: &model.VM{UUID: "vm-uuid-1"}}
	ctx.Migration.Spec.ResumeConversion = true
	e := New(ctx)

	obj := templateWithCloneSource("pvc-new")
	if err := e.VirtualMachineTemplate(testStatus(), obj); err == nil {
		t.Fatal("expected error when the existing VMTemplate clones different PVCs")
	}
}
