package ocp

import (
	"context"
	"fmt"
	"strings"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	inventory "github.com/kubev2v/forklift/pkg/controller/provider/web/ocp"
	ocpclient "github.com/kubev2v/forklift/pkg/lib/client/openshift"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/settings"
	core "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	cnv "kubevirt.io/api/core/v1"
	k8sclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const VM_NOT_FOUND = "VM not found."
const FeatureDecentralizedLiveMigration = "DecentralizedLiveMigration"
const ConditionStorageLiveMigratable = "StorageLiveMigratable"
const ConditionLiveMigratable = "LiveMigratable"
const True = "True"

var Settings = &settings.Settings

// Validator
type Validator struct {
	log logging.LevelLogger
	*plancontext.Context
	sourceClient k8sclient.Client
}

// PowerState validates that the VM is in a power state that is compatible
// with the migration type.
func (r *Validator) PowerState(vmRef ref.Ref) (ok bool, err error) {
	switch r.Plan.Spec.Type {
	case api.MigrationLive:
		vmi := &cnv.VirtualMachineInstance{}
		err = r.sourceClient.Get(context.TODO(), k8sclient.ObjectKey{Namespace: vmRef.Namespace, Name: vmRef.Name}, vmi)
		if err != nil {
			if k8serr.IsNotFound(err) {
				err = nil
				return
			}
			err = liberr.Wrap(err, "vm", vmRef.String())
			return
		}
		ok = true
	default:
		ok = true
	}
	return
}

// VMMigrationType validates that the VM is compatible with the selected migration type.
func (r *Validator) VMMigrationType(vmRef ref.Ref) (ok bool, err error) {
	switch r.Plan.Spec.Type {
	case api.MigrationLive:
		vm := &cnv.VirtualMachine{}
		err = r.sourceClient.Get(context.TODO(), k8sclient.ObjectKey{Namespace: vmRef.Namespace, Name: vmRef.Name}, vm)
		if err != nil {
			err = liberr.Wrap(
				err,
				VM_NOT_FOUND,
				"vm",
				vmRef.String())
			return
		}
		for _, cnd := range vm.Status.Conditions {
			if cnd.Type == ConditionStorageLiveMigratable {
				if cnd.Status != True {
					ok = false
					return
				}
			}
		}
	}
	ok = true
	return
}

// NO-OP
func (r *Validator) GuestToolsInstalled(vmRef ref.Ref) (ok bool, err error) {
	ok = true
	return
}

// NO-OP
func (r *Validator) ConsolidationNeeded(vmRef ref.Ref) (needed bool, err error) {
	return
}

// MaintenanceMode implements base.Validator
func (r *Validator) MaintenanceMode(vmRef ref.Ref) (bool, error) {
	return true, nil
}

// NICNetworkRefs returns one source-network ref per VM NIC.
func (r *Validator) NICNetworkRefs(vmRef ref.Ref) (refs []ref.Ref, err error) {
	vm := &cnv.VirtualMachine{}
	err = r.sourceClient.Get(context.TODO(), k8sclient.ObjectKey{Namespace: vmRef.Namespace, Name: vmRef.Name}, vm)
	if err != nil {
		err = liberr.Wrap(err, VM_NOT_FOUND, "vm", vmRef.String())
		return
	}
	if vm.Spec.Template == nil {
		return
	}
	refs = make([]ref.Ref, 0, len(vm.Spec.Template.Spec.Networks))
	for _, net := range vm.Spec.Template.Spec.Networks {
		if net.Pod != nil {
			refs = append(refs, ref.Ref{Type: Pod})
		} else if net.Multus != nil {
			name, namespace := ocpclient.GetNetworkNameAndNamespace(net.Multus.NetworkName, &vmRef)
			refs = append(refs, ref.Ref{Name: name, Namespace: namespace})
		}
	}
	return
}

// WarmMigration implements base.Validator
func (r *Validator) WarmMigration() bool {
	return false
}

// MigrationType indicates whether the plan's migration type
// is supported by this provider.
func (r *Validator) MigrationType() bool {
	switch r.Plan.Spec.Type {
	case api.MigrationCold, "":
		return true
	case api.MigrationLive:
		kvs := []inventory.KubeVirt{}
		err := r.Source.Inventory.List(&kvs, web.Param{
			Key:   web.DetailParam,
			Value: "all",
		})
		if err != nil {
			r.log.Error(err, "unable to read KubeVirt resource from source inventory.")
			return false
		}
		if len(kvs) == 0 {
			r.log.Info("No KubeVirt resources found in source cluster inventory.")
			return false
		}
		src := KubeVirt{}
		src.With(kvs[0])
		err = r.Destination.Inventory.List(&kvs, web.Param{
			Key:   web.DetailParam,
			Value: "all",
		})
		if err != nil {
			r.log.Error(err, "unable to read KubeVirt resource from destination inventory.")
			return false
		}
		if len(kvs) == 0 {
			r.log.Info("No KubeVirt resources found in destination cluster inventory.")
			return false
		}
		dest := KubeVirt{}
		dest.With(kvs[0])
		return Settings.OCPLiveMigration &&
			src.FeatureGate(FeatureDecentralizedLiveMigration) &&
			dest.FeatureGate(FeatureDecentralizedLiveMigration)
	default:
		return false
	}
}

// NOOP
func (r *Validator) InvalidDiskSizes(vmRef ref.Ref) ([]string, error) {
	return []string{}, nil
}

func (r *Validator) MacConflicts(vmRef ref.Ref) ([]planbase.MacConflict, error) {
	// OCP does not check MAC conflicts. The source VM is already off, or
	// will be shut down after migration, so the MAC is not used on both
	// sides. See MTV-6524.
	return []planbase.MacConflict{}, nil
}

func (r *Validator) SharedDisks(vmRef ref.Ref, client k8sclient.Client) (ok bool, s string, s2 string, err error) {
	ok = true
	return
}

func (r *Validator) ExcludedDisks(vmRef ref.Ref) (ok bool, msg string, category string, err error) {
	ok = true
	return
}

// ExportableVolumes fails cold plans when claim names are longer than a DNS-1123
// label (VMExport may omit them). Live plans skip this check.
func (r *Validator) ExportableVolumes(vmRef ref.Ref) (ok bool, msg string, category string, err error) {
	if r.Plan != nil && r.Plan.Spec.Type == api.MigrationLive {
		ok = true
		return
	}
	vm := &cnv.VirtualMachine{}
	err = r.sourceClient.Get(context.TODO(), k8sclient.ObjectKey{Namespace: vmRef.Namespace, Name: vmRef.Name}, vm)
	if err != nil {
		err = liberr.Wrap(err, VM_NOT_FOUND, "vm", vmRef.String())
		return
	}
	invalid := invalidExportClaimNames(pvcOrDVClaimNames(vm))
	if len(invalid) == 0 {
		ok = true
		return
	}
	return false, nonExportableClaimNamesMessage(vmRef.String(), invalid), api.CategoryCritical, nil
}

// HasSnapshot - OCP live migration doesn't require snapshot validation
func (r *Validator) HasSnapshot(vmRef ref.Ref) (ok bool, msg string, category string, err error) {
	ok = true
	return
}

func (r *Validator) StorageMapped(vmRef ref.Ref) (ok bool, err error) {
	if r.Plan.Map.Storage == nil {
		return
	}

	vm := &cnv.VirtualMachine{}
	err = r.sourceClient.Get(context.TODO(), k8sclient.ObjectKey{Namespace: vmRef.Namespace, Name: vmRef.Name}, vm)
	if err != nil {
		err = liberr.Wrap(
			err,
			VM_NOT_FOUND,
			"vm",
			vmRef.String())
		return
	}

	for _, vol := range vm.Spec.Template.Spec.Volumes {
		var pvcName string
		switch {
		case vol.PersistentVolumeClaim != nil:
			pvcName = vol.PersistentVolumeClaim.ClaimName
		case vol.DataVolume != nil:
			pvcName = vol.DataVolume.Name
		default:
			r.log.Info("Not PVC or DataVolume, skipping volume...", "volume", vol.Name)
			continue
		}

		pvc := &core.PersistentVolumeClaim{}
		err = r.sourceClient.Get(context.TODO(), k8sclient.ObjectKey{
			Namespace: vmRef.Namespace,
			Name:      pvcName,
		}, pvc)
		if err != nil {
			err = liberr.Wrap(
				err,
				"PVC not found.",
				"pvc",
				pvcName)
			return
		}

		storageClass := pvc.Spec.StorageClassName
		if storageClass == nil {
			return false, nil
		}

		_, found := r.Plan.Map.Storage.FindStorageByName(*storageClass)
		if !found {
			err = liberr.Wrap(
				err,
				"StorageClass not found.",
				"StorageClass",
				*storageClass)

			return false, err
		}
	}

	return true, nil
}

// Validate that a VM's networks have been mapped.
func (r *Validator) NetworksMapped(vmRef ref.Ref) (ok bool, err error) {
	if r.Plan.Map.Network == nil {
		return
	}

	vm := &cnv.VirtualMachine{}
	err = r.sourceClient.Get(context.TODO(), k8sclient.ObjectKey{Namespace: vmRef.Namespace, Name: vmRef.Name}, vm)
	if err != nil {
		err = liberr.Wrap(
			err,
			VM_NOT_FOUND,
			"vm",
			vmRef.String())
		return
	}

	for _, net := range vm.Spec.Template.Spec.Networks {
		if net.Pod != nil {
			_, found := r.Plan.Map.Network.FindNetworkByType(Pod)
			if !found {
				err = liberr.Wrap(
					err,
					"Pod network not found.",
					"vm",
					vmRef.String(),
				)
				r.log.Error(err, "Pod network not found.")

				return false, err
			}
		} else if net.Multus != nil {
			name, namespace := ocpclient.GetNetworkNameAndNamespace(net.Multus.NetworkName, &vmRef)
			_, found := r.Plan.Map.Network.FindNetworkByNameAndNamespace(namespace, name)
			if !found {
				err = liberr.Wrap(
					err,
					"Multus network not found.",
					"network",
					fmt.Sprintf("%s/%s", namespace, name),
				)
				r.log.Error(err, "Multus network not found.")
				return false, err
			}
		}
	}

	return true, nil
}

// NO-OP
func (r *Validator) DirectStorage(vmRef ref.Ref) (bool, error) {
	return true, nil
}

// NO-OP
func (r *Validator) UdnStaticIPs(vmRef ref.Ref, client k8sclient.Client) (ok bool, err error) {
	return true, nil
}

// NO-OP
func (r *Validator) StaticIPs(vmRef ref.Ref) (bool, error) {
	return true, nil
}

// NO-OP
func (r *Validator) ChangeTrackingEnabled(vmRef ref.Ref) (bool, error) {
	return true, nil
}

// KubeVirt CR representation.
type KubeVirt struct {
	*cnv.KubeVirt
}

func (r *KubeVirt) With(kv inventory.KubeVirt) {
	r.KubeVirt = &kv.Object
}

func (r *KubeVirt) FeatureGate(feature string) (enabled bool) {
	if r.Spec.Configuration.DeveloperConfiguration == nil {
		return
	}
	for _, gate := range r.Spec.Configuration.DeveloperConfiguration.FeatureGates {
		if strings.EqualFold(gate, feature) {
			enabled = true
			return
		}
	}
	return
}

// PVCNameTemplate validates that the PVC name template is valid for the given VM
func (r *Validator) PVCNameTemplate(vmRef ref.Ref, pvcNameTemplate string) (ok bool, err error) {
	// Get the VM from source
	vm := &cnv.VirtualMachine{}
	err = r.sourceClient.Get(context.TODO(), k8sclient.ObjectKey{Namespace: vmRef.Namespace, Name: vmRef.Name}, vm)
	if err != nil {
		err = liberr.Wrap(err, VM_NOT_FOUND, "vm", vmRef.String())
		return
	}

	targetVmName := planbase.ResolveTargetVmName(r.Plan, vmRef.ID, vmRef.Name)

	// Test template with sample data for each disk
	diskIndex := 0
	for _, vol := range vm.Spec.Template.Spec.Volumes {
		var pvcName, pvcNamespace string
		switch {
		case vol.PersistentVolumeClaim != nil:
			pvcName = vol.PersistentVolumeClaim.ClaimName
			pvcNamespace = vmRef.Namespace
		case vol.DataVolume != nil:
			pvcName = vol.DataVolume.Name
			pvcNamespace = vmRef.Namespace
		default:
			continue
		}

		testData := api.PVCNameTemplateData{
			VmName:             vmRef.Name,
			TargetVmName:       targetVmName,
			PlanName:           r.Plan.Name,
			DiskIndex:          diskIndex,
			VmId:               vmRef.ID,
			SourcePVCName:      pvcName,
			SourcePVCNamespace: pvcNamespace,
		}

		// Use shared template validation utility
		_, templateErr := planbase.ValidatePVCNameTemplate(pvcNameTemplate, testData)
		if templateErr != nil {
			return false, templateErr
		}

		diskIndex++
	}

	r.log.Info("PVC name template is valid", "plan", r.Plan.Name, "namespace", r.Plan.Namespace, "vm", vmRef.String(), "pvcNameTemplate", pvcNameTemplate)

	return true, nil
}
