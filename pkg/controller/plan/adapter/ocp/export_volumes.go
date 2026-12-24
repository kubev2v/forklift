package ocp

import (
	"fmt"
	"strings"

	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	cnv "kubevirt.io/api/core/v1"
	export "kubevirt.io/api/export/v1beta1"
)

// pvcOrDVClaimNames returns claim/DV names for volumes that cold OCP migration exports.
func pvcOrDVClaimNames(vm *cnv.VirtualMachine) []string {
	if vm == nil || vm.Spec.Template == nil {
		return nil
	}
	names := make([]string, 0, len(vm.Spec.Template.Spec.Volumes))
	for _, vol := range vm.Spec.Template.Spec.Volumes {
		switch {
		case vol.PersistentVolumeClaim != nil:
			names = append(names, vol.PersistentVolumeClaim.ClaimName)
		case vol.DataVolume != nil:
			names = append(names, vol.DataVolume.Name)
		}
	}
	return names
}

// invalidExportClaimNames returns claim names longer than a DNS-1123 label.
// VMExport may omit those. PVC names are subdomains, so dots are allowed.
func invalidExportClaimNames(names []string) []string {
	var invalid []string
	for _, name := range names {
		if len(name) > k8svalidation.DNS1123LabelMaxLength {
			invalid = append(invalid, name)
		}
	}
	return invalid
}

func exportListedVolumeCount(vmExport *export.VirtualMachineExport) int {
	if vmExport == nil || vmExport.Status == nil || vmExport.Status.Links == nil || vmExport.Status.Links.External == nil {
		return 0
	}
	return len(vmExport.Status.Links.External.Volumes)
}

func exportVolumeMismatchError(vmName string, expected, listed int) error {
	return fmt.Errorf(
		"VMExport for %q listed %d volumes but the VM has %d PVC/DataVolume disks. "+
			"Long volume names (over 63 characters) are often omitted by VirtualMachineExport. "+
			"Rename the source PVCs or fix CNV restore naming / export before migrating",
		vmName, listed, expected)
}

func nonExportableClaimNamesMessage(vmRef string, names []string) string {
	return fmt.Sprintf(
		"VM %s has PVC/DataVolume names longer than %d characters that VirtualMachineExport may omit: %s. "+
			"Rename the volumes or fix CNV restore naming / VirtualMachineExport before migrating",
		vmRef, k8svalidation.DNS1123LabelMaxLength, strings.Join(names, ", "))
}
