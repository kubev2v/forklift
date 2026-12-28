// Package ensurer ensures the destination VMTemplate exists and adopts the
// migration's disks.
package ensurer

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	vmwt "github.com/kubev2v/forklift/pkg/provider/vmwaretemplate"

	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"

	core "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8slabels "k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Ensurer ensures the VMTemplate exists on the destination and adopts the
// migration's disks.
type Ensurer struct {
	*plancontext.Context
	log logging.LevelLogger
}

// New builds an Ensurer from a plan context.
func New(ctx *plancontext.Context) *Ensurer {
	return &Ensurer{
		Context: ctx,
		log:     ctx.Log,
	}
}

// migrationLabels builds the labels identifying objects of this migration
// (migration, plan, plan-name, plan-namespace, vmID, resource).
func (r *Ensurer) migrationLabels(vmRef ref.Ref) map[string]string {
	labels := r.Labeler.MigrationVMLabels(vmRef)
	labels["plan-name"] = r.Plan.Name
	labels["plan-namespace"] = r.Plan.Namespace
	labels["resource"] = vmwt.ResourceVMTemplateConfig
	return labels
}

// migrationUID returns the UID of the current migration.
func (r *Ensurer) migrationUID() string {
	if r.Migration == nil {
		return ""
	}
	return string(r.Migration.UID)
}

// sameCloneSources reports whether two VMTemplate objects reference the
// same set of clone-source PVCs in their dataVolumeTemplates.
func sameCloneSources(a, b *unstructured.Unstructured) bool {
	return sets.New(dataVolumeSourcePVCs(a)...).Equal(sets.New(dataVolumeSourcePVCs(b)...))
}

// dataVolumeSourcePVCs returns the clone-source PVC names referenced by a
// VMTemplate's dataVolumeTemplates.
func dataVolumeSourcePVCs(obj *unstructured.Unstructured) []string {
	dvts, found, err := unstructured.NestedSlice(obj.Object, "spec", "virtualMachine", "spec", "dataVolumeTemplates")
	if err != nil || !found {
		return nil
	}
	var names []string
	for _, dvt := range dvts {
		entry, ok := dvt.(map[string]interface{})
		if !ok {
			continue
		}
		name, found, err := unstructured.NestedString(entry, "spec", "source", "pvc", "name")
		if err != nil || !found || name == "" {
			continue
		}
		names = append(names, name)
	}
	return names
}

// sourceVMUUID fetches the source VM from inventory and extracts its UUID.
func (r *Ensurer) sourceVMUUID(vmRef ref.Ref) (string, error) {
	v, err := r.Source.Inventory.VM(&vmRef)
	if err != nil {
		return "", liberr.Wrap(err)
	}
	if vsVM, ok := v.(*model.VM); ok {
		if vsVM.UUID != "" {
			return vsVM.UUID, nil
		}
		return "", fmt.Errorf("vSphere VM %q has an empty UUID", vmRef.ID)
	}
	// Non-vSphere providers use vmRef.ID as the vmUUID label.
	if vmRef.ID == "" {
		return "", fmt.Errorf("VM ref has an empty ID for non-vSphere provider")
	}
	return vmRef.ID, nil
}

// ListDiskPVCs returns the PVCs backing the VM's disks, sorted by disk index.
// A resume-conversion run reuses disks the current migration did not create,
// so they are found by vmID and vmUUID labels instead of migration labels.
func (r *Ensurer) ListDiskPVCs(vmRef ref.Ref) (pvcs []*core.PersistentVolumeClaim, err error) {
	selectorLabels := r.Labeler.MigrationVMLabels(vmRef)
	if r.IsResumeConversion() {
		var uuid string
		if uuid, err = r.sourceVMUUID(vmRef); err != nil {
			return nil, err
		}
		selectorLabels = map[string]string{
			"vmID":               vmRef.ID,
			planbase.LabelVMUUID: uuid,
		}
	}
	list := &core.PersistentVolumeClaimList{}
	err = r.Destination.List(
		context.TODO(),
		list,
		&client.ListOptions{
			LabelSelector: k8slabels.SelectorFromSet(selectorLabels),
			Namespace:     r.Plan.Spec.TargetNamespace,
		})
	if err != nil {
		return nil, liberr.Wrap(err)
	}
	for i := range list.Items {
		pvc := &list.Items[i]
		if strings.HasPrefix(pvc.Name, "prime-") || !hasDiskIdentity(pvc) {
			continue
		}
		pvcs = append(pvcs, pvc)
	}
	sort.Slice(pvcs, func(i, j int) bool {
		return getDiskIndex(pvcs[i]) < getDiskIndex(pvcs[j])
	})
	return pvcs, nil
}

func hasDiskIdentity(pvc *core.PersistentVolumeClaim) bool {
	if pvc.Annotations == nil {
		return false
	}
	source, ok := pvc.Annotations[planbase.AnnDiskSource]
	return ok && strings.TrimSpace(source) != ""
}

func getDiskIndex(pvc *core.PersistentVolumeClaim) int {
	if idx, ok := pvc.Annotations[planbase.AnnDiskIndex]; ok {
		var v int
		if _, err := fmt.Sscanf(idx, "%d", &v); err == nil {
			return v
		}
	}
	return -1
}

// getDVs returns the DataVolumes backing the VM's disks (migration labels).
func (r *Ensurer) getDVs(vmRef ref.Ref) ([]cdi.DataVolume, error) {
	list := &cdi.DataVolumeList{}
	err := r.Destination.List(
		context.TODO(),
		list,
		&client.ListOptions{
			LabelSelector: k8slabels.SelectorFromSet(r.Labeler.MigrationVMLabels(vmRef)),
			Namespace:     r.Plan.Spec.TargetNamespace,
		})
	if err != nil {
		return nil, liberr.Wrap(err)
	}
	return list.Items, nil
}

func vmTemplateListGVK(template client.Object) schema.GroupVersionKind {
	gvk := template.GetObjectKind().GroupVersionKind()
	return schema.GroupVersionKind{Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind + "List"}
}

func ownerReferenceFor(obj client.Object) meta.OwnerReference {
	gvk := obj.GetObjectKind().GroupVersionKind()
	blockOwnerDeletion := true
	isController := false
	return meta.OwnerReference{
		APIVersion:         gvk.GroupVersion().String(),
		Kind:               gvk.Kind,
		Name:               obj.GetName(),
		UID:                obj.GetUID(),
		BlockOwnerDeletion: &blockOwnerDeletion,
		Controller:         &isController,
	}
}

// VirtualMachineTemplate creates the VMTemplate on the destination, or
// patches its labels if it already exists and belongs to this migration,
// then sets owner references and the migration-done label on the
// migration's PVCs and DataVolumes.
func (r *Ensurer) VirtualMachineTemplate(vm *plan.VMStatus, object client.Object) error {
	if object == nil {
		return liberr.New("nil destination object")
	}
	desired, ok := object.(*unstructured.Unstructured)
	if !ok {
		return liberr.New("destination object is not unstructured", "kind", object.GetObjectKind().GroupVersionKind().Kind)
	}

	labels := r.migrationLabels(vm.Ref)
	gvk := object.GetObjectKind().GroupVersionKind()
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(vmTemplateListGVK(object))

	err := r.Destination.List(
		context.TODO(),
		list,
		&client.ListOptions{
			LabelSelector: k8slabels.SelectorFromSet(labels),
			Namespace:     r.Plan.Spec.TargetNamespace,
		})
	if err != nil {
		return liberr.Wrap(err)
	}

	patchTemplateLabels := func(tmpl *unstructured.Unstructured) error {
		merged := mergeLabels(tmpl.GetLabels(), labels)
		patchCopy := tmpl.DeepCopy()
		tmpl.SetLabels(merged)
		return r.Destination.Patch(context.TODO(), tmpl, client.MergeFrom(patchCopy))
	}

	var template *unstructured.Unstructured
	switch len(list.Items) {
	case 0:
		tpl, ok := object.(*unstructured.Unstructured)
		if !ok {
			return liberr.New("destination object is not unstructured", "kind", gvk.Kind)
		}
		tpl.SetLabels(mergeLabels(tpl.GetLabels(), labels))
		if tpl.GetNamespace() == "" {
			tpl.SetNamespace(r.Plan.Spec.TargetNamespace)
		}
		if err = r.Destination.Create(context.TODO(), tpl); err != nil {
			if !k8serr.IsAlreadyExists(err) {
				return liberr.Wrap(err)
			}
			// A foreign template (different plan or VM) is never adopted. A
			// template from this migration is adopted (concurrent reconcile).
			// A template from a previous migration is adopted only for
			// resume-conversion, where the reused PVCs make the clone sources
			// identical. A retry that re-copied its disks would otherwise keep
			// the template on PVCs from the failed attempt.
			existing := &unstructured.Unstructured{}
			existing.SetGroupVersionKind(gvk)
			if gerr := r.Destination.Get(context.TODO(), client.ObjectKey{Name: tpl.GetName(), Namespace: tpl.GetNamespace()}, existing); gerr != nil {
				return liberr.Wrap(gerr)
			}
			existingLabels := existing.GetLabels()
			if existingLabels[plancontext.LabelPlan] != labels[plancontext.LabelPlan] ||
				existingLabels[plancontext.LabelVM] != labels[plancontext.LabelVM] {
				return liberr.New(
					"VMTemplate already exists and is not managed by this migration; choose a different targetName",
					"vmtemplate", tpl.GetName(), "namespace", tpl.GetNamespace())
			}
			if existingLabels[plancontext.LabelMigration] != r.migrationUID() &&
				(!r.IsResumeConversion() || !sameCloneSources(existing, tpl)) {
				return liberr.New(
					"VMTemplate already exists from a previous migration; delete it or choose a different targetName",
					"vmtemplate", tpl.GetName(), "namespace", tpl.GetNamespace())
			}
			r.log.Info("VMTemplate already exists; adopting it.", "name", tpl.GetName())
			template = existing
			if err = patchTemplateLabels(template); err != nil {
				return liberr.Wrap(err)
			}
		} else {
			r.log.Info("Created VMTemplate.", "vmtemplate", tpl.GetName(), "source", vm.String())
			template = tpl
		}
	default:
		// Exists: patch labels only, never the spec.
		template = &list.Items[0]
		if err = patchTemplateLabels(template); err != nil {
			return liberr.Wrap(err)
		}
	}

	// An adopted template may reference stale clone sources, e.g. a retry
	// that re-copied its disks after a partial create. Reconcile the
	// dataVolumeTemplates to the current render so the published template
	// always matches the disks this migration marks done.
	if !sameCloneSources(template, desired) {
		dvts, found, nErr := unstructured.NestedSlice(desired.Object, "spec", "virtualMachine", "spec", "dataVolumeTemplates")
		if nErr != nil || !found {
			return liberr.New("desired VMTemplate carries no dataVolumeTemplates", "vmtemplate", desired.GetName())
		}
		if nErr = unstructured.SetNestedSlice(template.Object, dvts, "spec", "virtualMachine", "spec", "dataVolumeTemplates"); nErr != nil {
			return liberr.Wrap(nErr)
		}
		r.log.Info("VMTemplate clone sources changed; updating spec.", "name", desired.GetName())
		if err = r.Destination.Update(context.TODO(), template); err != nil {
			return liberr.Wrap(err)
		}
	}

	mOwner := ownerReferenceFor(template)
	doneUID := r.migrationUID()

	// Set owner references so the disks are cleaned up with the template.
	pvcs, err := r.ListDiskPVCs(vm.Ref)
	if err != nil {
		return liberr.Wrap(err)
	}
	for _, pvc := range pvcs {
		pvcCopy := pvc.DeepCopy()
		pvc.OwnerReferences = ownerRefsUnion(pvc.OwnerReferences, mOwner)
		if pvc.Labels == nil {
			pvc.Labels = map[string]string{}
		}
		pvc.Labels[plancontext.LabelMigrationDone] = doneUID
		patch := client.MergeFrom(pvcCopy)
		if err = r.Destination.Patch(context.TODO(), pvc, patch); err != nil {
			return liberr.Wrap(err, "pvc", pvc.Name)
		}
	}

	dvs, err := r.getDVs(vm.Ref)
	if err != nil {
		return liberr.Wrap(err)
	}
	for i := range dvs {
		dv := &dvs[i]
		dvCopy := dv.DeepCopy()
		dv.OwnerReferences = ownerRefsUnion(dv.OwnerReferences, mOwner)
		if dv.Labels == nil {
			dv.Labels = map[string]string{}
		}
		dv.Labels[plancontext.LabelMigrationDone] = doneUID
		patch := client.MergeFrom(dvCopy)
		if err = r.Destination.Patch(context.TODO(), dv, patch); err != nil {
			return liberr.Wrap(err, "datavolume", dv.Name)
		}
	}
	return nil
}

func mergeLabels(existing, add map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range existing {
		out[k] = v
	}
	for k, v := range add {
		out[k] = v
	}
	return out
}

func ownerRefsUnion(existing []meta.OwnerReference, add meta.OwnerReference) []meta.OwnerReference {
	for _, ref := range existing {
		if ref.UID == add.UID && ref.Kind == add.Kind && ref.APIVersion == add.APIVersion {
			return existing
		}
	}
	return append(existing, add)
}
