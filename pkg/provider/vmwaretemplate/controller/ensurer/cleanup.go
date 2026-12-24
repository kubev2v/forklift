package ensurer

import (
	"context"
	"path"

	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"

	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"

	core "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	k8slabels "k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// DeleteImporterPodsForDisks deletes CDI importer pods for the migration's
// disk PVCs.
func (r *Ensurer) DeleteImporterPodsForDisks(vm *plan.VMStatus) error {
	pvcs, err := r.ListDiskPVCs(vm.Ref)
	if err != nil {
		return liberr.Wrap(err)
	}
	for _, pvc := range pvcs {
		pvc := pvc
		if err := r.DeleteImporterPods(vm, pvc); err != nil {
			return liberr.Wrap(err, "pvc", pvc.Name)
		}
	}
	return nil
}

// DeleteDataVolumes deletes the DataVolumes backing this migration's disks.
func (r *Ensurer) DeleteDataVolumes(vm *plan.VMStatus) error {
	list := &cdi.DataVolumeList{}
	err := r.Destination.List(
		context.TODO(),
		list,
		&client.ListOptions{
			LabelSelector: k8slabels.SelectorFromSet(r.Labeler.MigrationVMLabels(vm.Ref)),
			Namespace:     r.Plan.Spec.TargetNamespace,
		})
	if err != nil {
		return liberr.Wrap(err)
	}
	for i := range list.Items {
		dv := &list.Items[i]
		r.log.Info("Deleting DataVolume.",
			"dv", path.Join(dv.Namespace, dv.Name), "vm", vm.String())
		if err := r.Destination.Delete(context.TODO(), dv); err != nil {
			if k8serr.IsNotFound(err) {
				continue
			}
			return liberr.Wrap(err, "datavolume", dv.Name)
		}
	}
	return nil
}

// DeletePVCConsumerPods deletes the wait-for-consumer binding pods created
// for this migration's PVCs.
func (r *Ensurer) DeletePVCConsumerPods(vm *plan.VMStatus) error {
	labels := r.Labeler.MigrationVMLabels(vm.Ref)
	labels["forklift.app"] = "consumer"
	list := &core.PodList{}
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
	r.log.Info("Found PVC consumer pods to delete.", "count", len(list.Items), "vm", vm.String())
	for i := range list.Items {
		pod := &list.Items[i]
		if err := r.Destination.Delete(context.TODO(), pod); err != nil {
			if k8serr.IsNotFound(err) {
				continue
			}
			return liberr.Wrap(err, "pod", pod.Name)
		}
	}
	return nil
}

// DeleteImporterPods deletes CDI importer pods associated with the PVC.
func (r *Ensurer) DeleteImporterPods(vm *plan.VMStatus, pvc *core.PersistentVolumeClaim) error {
	annotatedName := pvc.Annotations["cdi.kubevirt.io/storage.import.importPodName"]
	if annotatedName == "" {
		// No importer pod annotation, nothing to clean (virt-v2v copy path).
		return nil
	}
	pod := &core.Pod{}
	err := r.Destination.Get(
		context.TODO(),
		client.ObjectKey{Namespace: r.Plan.Spec.TargetNamespace, Name: annotatedName},
		pod)
	if err != nil {
		if k8serr.IsNotFound(err) {
			return nil
		}
		return liberr.Wrap(err, "pod", annotatedName)
	}
	if err := r.Destination.Delete(context.TODO(), pod); err != nil {
		if k8serr.IsNotFound(err) {
			return nil
		}
		return liberr.Wrap(err, "pod", pod.Name)
	}
	r.log.Info("Deleted importer pod.", "pod", pod.Name, "pvc", pvc.Name)
	return nil
}
