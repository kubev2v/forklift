/*
Copyright 2019 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1beta1

import (
	"context"

	k8snet "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/provider"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	cnv "kubevirt.io/api/core/v1"
	k8sclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// MigrationType defines the type of migration to perform
type MigrationType string

const (
	// Migration types
	MigrationCold           MigrationType = "cold"
	MigrationWarm           MigrationType = "warm"
	MigrationLive           MigrationType = "live"
	MigrationOnlyConversion MigrationType = "conversion"
)

const (
	// namespaceLabelPrimaryUDN is the label key used to identify namespaces with primary user-defined networks
	namespaceLabelPrimaryUDN = "k8s.ovn.org/primary-user-defined-network"
	// nadLabelUDN is the label key used to identify NetworkAttachmentDefinitions that are user-defined networks
	nadLabelUDN = "k8s.ovn.org/user-defined-network"
)

// PlanSpec defines the desired state of Plan.
type PlanSpec struct {
	// Description
	Description string `json:"description,omitempty"`
	// Target namespace.
	TargetNamespace string `json:"targetNamespace"`
	// ServiceAccount is the name of the ServiceAccount to use for migration
	// pods in the target namespace. Overrides the global setting.
	// If empty, falls back to ForkliftController's controller_migration_service_account,
	// then to the namespace default.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	ServiceAccount string `json:"serviceAccount,omitempty"`
	// OffloadPopulatorPriorityClassName sets the existing PriorityClass for vSphere XCOPY populator pods.
	// +optional
	OffloadPopulatorPriorityClassName string `json:"offloadPopulatorPriorityClassName,omitempty"`
	// TargetLabels are labels that should be applied to the target virtual machines.
	// Note: System-managed labels (migration, plan, vmID, app) will override any user-defined
	// labels with the same keys to ensure proper system functionality.
	// See Pod Labels documentation for more details,
	// https://kubernetes.io/docs/concepts/overview/working-with-objects/labels/#labels
	TargetLabels map[string]string `json:"targetLabels,omitempty"`
	// TargetNodeSelector, constrains the scheduler to only schedule VMs on nodes,
	// which contain the specified labels.
	// See virtual machine instance NodeSelector documentation for more details,
	// https://kubevirt.io/user-guide/compute/node_assignment/#nodeselector
	TargetNodeSelector map[string]string `json:"targetNodeSelector,omitempty"`
	// TargetAffinity allows specifying hard- and soft-affinity for VMs.
	// it is possible to write matching rules against workloads (VMs and Pods) and Nodes.
	// Since VMs are a workload type based on Pods, Pod-affinity affects VMs as well.
	// See virtual machine instance Affinity documentation for more details,
	// https://kubevirt.io/user-guide/compute/node_assignment/#affinity-and-anti-affinity
	// +structType=atomic
	TargetAffinity *core.Affinity `json:"targetAffinity,omitempty"`
	// ConvertorLabels are labels that should be applied to the virt-v2v convertor pods.
	// The convertor pods run virt-v2v to convert VMware disks, install KVM guest agents and drivers,
	// and handle disk data migration for cold migrations from VMware to KubeVirt.
	// Note: System-managed labels (migration, plan, vmID, forklift.app) will override any user-defined
	// labels with the same keys to ensure proper system functionality.
	// See Pod Labels documentation for more details,
	// https://kubernetes.io/docs/concepts/overview/working-with-objects/labels/#labels
	ConvertorLabels map[string]string `json:"convertorLabels,omitempty"`
	// ConvertorNodeSelector constrains the scheduler to only schedule virt-v2v convertor pods on nodes
	// which contain the specified labels. This is useful for dedicating specific nodes for disk conversion
	// workloads that require high I/O performance or network access to source VMware infrastructure.
	// For vSphere warm migrations that use CDI VDDK DataVolumes for disk transfer,
	// this selector is also propagated to the CDI importer pods via the VDDK extra-args
	// ConfigMap (requires CDI with CNV-84595 support). The ConfigMap is automatically
	// cleaned up when the migration completes.
	// See Pod NodeSelector documentation for more details,
	// https://kubernetes.io/docs/concepts/scheduling-eviction/assign-pod-node/#nodeselector
	ConvertorNodeSelector map[string]string `json:"convertorNodeSelector,omitempty"`
	// ConvertorAffinity allows specifying hard- and soft-affinity for virt-v2v convertor pods.
	// This can be used to optimize placement for disk conversion performance, such as co-locating
	// with storage or ensuring network proximity to VMware infrastructure for cold migration data transfers.
	// See Pod Affinity documentation for more details,
	// https://kubernetes.io/docs/concepts/scheduling-eviction/assign-pod-node/#affinity-and-anti-affinity
	// +structType=atomic
	ConvertorAffinity *core.Affinity `json:"convertorAffinity,omitempty"`
	// ConversionTempStorageClass specifies the storage class to use for temporary conversion storage.
	// When specified, virt-v2v conversion pods will use a temporary PVC from this storage class
	// instead of using the node's ephemeral storage for the conversion scratch space.
	// This is useful for:
	//   - Large VM migrations (10+ TB disks) where fstrim operations create large overlays
	//   - OVA imports that require full uncompressed disk copies in temporary storage
	//   - Nodes with limited ephemeral storage that may cause pod eviction due to storage pressure
	// The temporary PVC is automatically created and deleted with the conversion pod.
	// +optional
	ConversionTempStorageClass string `json:"conversionTempStorageClass,omitempty"`
	// ConversionTempStorageSize specifies the size of the temporary conversion storage PVC.
	// Only used when ConversionTempStorageClass is specified.
	// User specification allows for buffer space beyond the largest disk size to accommodate:
	//   - Temporary files during conversion
	//   - Multiple concurrent conversions
	//   - OVA imports requiring full uncompressed copies
	// Recommended minimum: size of the largest VM disk being migrated.
	// Format: standard Kubernetes resource quantity (e.g., "30Gi", "1Ti")
	// +optional
	ConversionTempStorageSize string `json:"conversionTempStorageSize,omitempty"`
	// Providers.
	Provider provider.Pair `json:"provider"`
	// Resource mapping.
	Map plan.Map `json:"map"`
	// List of VMs.
	VMs []plan.VM `json:"vms"`
	// Whether this is a warm migration.
	// Deprecated: this field will be deprecated in 2.10. Use Type instead.
	Warm bool `json:"warm,omitempty"`
	// The network attachment definition that should be used for disk transfer.
	TransferNetwork *core.ObjectReference `json:"transferNetwork,omitempty"`
	// Whether this plan should be archived.
	Archived bool `json:"archived,omitempty"`
	// Preserve the CPU model and flags the VM runs with in its oVirt cluster.
	PreserveClusterCPUModel bool `json:"preserveClusterCpuModel,omitempty"`
	// Preserve static IPs of VMs in vSphere
	// +kubebuilder:default:=true
	PreserveStaticIPs bool `json:"preserveStaticIPs,omitempty"`
	// SkipNicMacAddress controls whether the source NIC MAC address is copied
	// onto the target VM interface.
	// Only applicable to vSphere sources. Ignored for other providers (EC2, Hyper-V, oVirt, OpenStack).
	// - false (default): copy the source MAC when one is available and the
	//   destination network allows it
	// - true: do not set macAddress. KubeVirt assigns a MAC
	// Mutually exclusive with regenerateNicMacAddress.
	// +optional
	SkipNicMacAddress bool `json:"skipNicMacAddress,omitempty"`
	// RegenerateNicMacAddress, when true, makes MTV generate a new LAA MAC per
	// NIC before conversion, pin it on the target VM, and remap static-IP /
	// guest NIC config from the source MAC to the new MAC.
	// Mutually exclusive with skipNicMacAddress.
	// Supported for providers that preserve source NIC MACs / static IPs.
	// +optional
	RegenerateNicMacAddress bool `json:"regenerateNicMacAddress,omitempty"`
	// SkipNicPciAddress controls whether the source NIC PCI address is copied
	// onto the target VM interface.
	// Only applicable to vSphere sources. Ignored for other providers (EC2, Hyper-V, oVirt, OpenStack).
	// A vSphere PCI address can conflict with the OpenShift Virtualization PCI
	// topology when the NIC is a conventional PCI device rather than PCI Express,
	// for example when useVirtioTransitional is set for a legacy guest such as
	// Windows Server 2003. The VM then fails to boot until pciAddress is removed.
	// - false (default): copy the source PCI address when one is available
	// - true: do not set pciAddress
	// +optional
	SkipNicPciAddress bool `json:"skipNicPciAddress,omitempty"`
	// PreCopySourceDisks enables two-phase disk transfer for Hyper-V migrations.
	// When true, an init container converts the source VHDX files to raw format
	// directly on the target block device using qemu-img, then virt-v2v performs
	// only in-place guest customization.
	// +optional
	PreCopySourceDisks bool `json:"preCopySourceDisks,omitempty"`
	// SkipZoneNodeSelector controls whether to skip adding a zone-based node selector to
	// migrated VMs. By default, the migration automatically reads the availability zone from
	// the source provider's spec.settings.target-az configuration and adds a node selector
	// (topology.kubernetes.io/zone=<target-az>) to the target VM. This ensures VMs are
	// scheduled on nodes in the same zone as their EBS volumes, which is required for
	// volume attachment by the CSI driver.
	// Currently supported for EC2 provider only.
	// - false (default): Add zone-based node selector using value from provider's spec.settings.target-az
	// - true: Skip adding zone-based node selector
	// +optional
	SkipZoneNodeSelector bool `json:"skipZoneNodeSelector,omitempty"`
	// Deprecated: this field will be deprecated in 2.8.
	DiskBus cnv.DiskBus `json:"diskBus,omitempty"`
	// PVCNameTemplate is a template for generating PVC names for VM disks.
	// Generated names must be valid DNS-1123 labels (lowercase alphanumerics, '-' allowed, max 63 chars).
	// It follows Go template syntax and has access to provider-specific variables.
	//
	// WARNING: The PVC name is reused as a building block in other K8s resource names
	// (e.g., "scratch-dv-{pvcName}-xxxxx", "convert-{pvcName}-xxxxx").
	// To avoid exceeding the 63-char DNS1123 label limit on derived resources,
	// keep the template output to at most 40 characters (46 if UseGenerateName is false).
	// The built-in default uses trunc 15 for plan and VM names to stay within this budget.
	//
	// Available template variables:
	//
	// All providers:
	//   - .VmName: original source VM name
	//   - .TargetVmName: DNS1123-safe target VM name
	//   - .PlanName: migration plan name
	//   - .DiskIndex: sequential index of the disk being migrated
	//   - .VmId: source VM identifier from the provider
	//
	// vSphere only (empty for other providers):
	//   - .WinDriveLetter: Windows drive letter (lowercase, e.g. "c"; requires guest agent)
	//   - .RootDiskIndex: index of the root/boot disk
	//   - .Shared: true if the disk is shared by multiple VMs
	//   - .FileName: source VMDK file name including the .vmdk suffix
	//
	// OpenShift only (empty for other providers):
	//   - .SourcePVCName: name of the PVC in the source cluster
	//   - .SourcePVCNamespace: namespace of the PVC in the source cluster
	//
	// EC2 only (empty for other providers):
	//   - .VolumeID: original EBS volume ID
	//   - .SnapshotID: snapshot ID used to create the volume
	//
	// Hyper-V / oVirt only (empty for other providers):
	//   - .DiskId: provider-specific disk identifier (Hyper-V VHDX GUID, oVirt disk attachment ID)
	//
	// Note:
	//   Optional. When empty, falls back at runtime to ForkliftController
	//   controller_pvc_name_template (non-OCP) or controller_ocp_pvc_name_template (OCP),
	//   then to the hardcoded default. Non-OCP hardcoded default is
	//   "{{trunc 15 .PlanName}}-{{trunc 15 .TargetVmName}}-disk-{{.DiskIndex}}".
	//   OCP hardcoded default is "{{.SourcePVCName}}" (exact name, preserves source PVC name).
	//   This template can be overridden at the individual VM level.
	//   Provider-specific variables are empty (zero value) when used with a different provider.
	// Examples:
	//   "{{.TargetVmName}}-disk-{{.DiskIndex}}"
	//   "{{if eq .DiskIndex .RootDiskIndex}}root{{else}}data{{end}}-{{.DiskIndex}}" (vSphere)
	//   "{{.TargetVmName}}-{{.SourcePVCName}}" (OpenShift)
	//   "{{.PlanName}}-{{.VmId}}" (plan + provider VM ID)
	//   "{{.VmName}}-{{.DiskId}}" (Hyper-V / oVirt stable disk identity)
	// See:
	// 	 https://github.com/kubev2v/forklift/tree/main/pkg/templateutil for template functions.
	// +optional
	PVCNameTemplate string `json:"pvcNameTemplate,omitempty"`
	// PVCNameTemplateUseGenerateName indicates if the PVC name template should use generateName instead of name.
	// This field controls whether the template output is used as an exact name or as a prefix for generated names.
	//
	//   - true: Template output is used as generateName prefix, Kubernetes adds a random suffix
	//     (e.g., "my-vm-disk-0-" becomes "my-vm-disk-0-abc12")
	//   - false: Template output is used as the exact PVC name
	//     **DANGER**: May cause conflicts if the generated name is not unique
	//
	// When unset (nil), defaults at runtime by source provider:
	//   - OpenShift (OCP): false (exact name; pairs with default "{{.SourcePVCName}}")
	//   - All other providers: true (generateName)
	//
	// +optional
	PVCNameTemplateUseGenerateName *bool `json:"pvcNameTemplateUseGenerateName,omitempty"`
	// VolumeNameTemplate is a template for generating volume interface names in the target virtual machine.
	// It follows Go template syntax and has access to the following variables:
	//   - .PVCName: name of the PVC mounted to the VM using this volume
	//   - .VolumeIndex: sequential index of the volume interface (0-based)
	//
	// Provider support:
	//   - VMware (vSphere): Supported. Default naming is "vol-{index}".
	//   - OpenShift: Not supported. Volume names are preserved from the source VM.
	//
	// Note:
	//   - This template can be overridden at the individual VM level
	//   - If not specified on VM level and on Plan level, default naming conventions will be used
	// Examples:
	//   "disk-{{.VolumeIndex}}"
	//   "pvc-{{.PVCName}}"
	// +optional
	VolumeNameTemplate string `json:"volumeNameTemplate,omitempty"`
	// NetworkNameTemplate is a template for generating network interface names in the target virtual machine.
	// It follows Go template syntax and has access to the following variables:
	//   - .NetworkName: If target network is multus, name of the Multus network attachment definition, empty otherwise.
	//   - .NetworkNamespace: If target network is multus, namespace where the network attachment definition is located.
	//   - .NetworkType: type of the network ("Multus" or "Pod")
	//   - .NetworkIndex: sequential index of the network interface (0-based)
	// The template can be used to customize network interface names based on target network configuration.
	//
	// Provider support:
	//   - VMware (vSphere): Supported. Network interface names can be customized.
	//   - OpenShift: Not supported. Network interface names are preserved from the source VM.
	//
	// Note:
	//   - This template can be overridden at the individual VM level
	//   - If not specified on VM level and on Plan level, default naming conventions will be used
	// Examples:
	//   "net-{{.NetworkIndex}}"
	//   "{{if eq .NetworkType "Pod"}}pod{{else}}multus-{{.NetworkIndex}}{{end}}"
	// +optional
	NetworkNameTemplate string `json:"networkNameTemplate,omitempty"`
	// Determines if the plan should migrate shared disks.
	// +kubebuilder:default:=true
	MigrateSharedDisks bool `json:"migrateSharedDisks,omitempty"`
	// RDMAsLun controls whether RDM (Raw Device Mapping) disks from VMware should be
	// mapped as LUN devices in the target KubeVirt VM instead of regular disk devices.
	// When true, RDM disks are attached using lun: {} which allows the guest to execute
	// arbitrary SCSI command passthrough (SGIO).
	// This is useful when the source VM uses RDM disks for applications that require
	// direct SCSI access, such as shared storage clusters or database applications.
	// +optional
	RDMAsLun bool `json:"rdmAsLun,omitempty"`
	// SCSIReservation controls whether SCSI persistent reservation is enabled for
	// shared RDM LUN disks. Requires rdmAsLun=true to have any effect.
	// When false (default), shared RDM LUNs are migrated without persistent reservation.
	// When true, shared RDM LUNs are configured with KubeVirt lun.reservation=true,
	// which is required for workloads that use SCSI PR-based fencing (e.g. shared-disk clusters).
	// Can be overridden per VM via spec.vms[].scsiReservation.
	// +optional
	SCSIReservation bool `json:"scsiReservation,omitempty"`
	// SelinuxRelabelAtBoot defers SELinux relabeling until the guest's first boot after conversion.
	// Passed to virt-v2v as --selinux-relabel-at-boot. Can be overridden per VM via spec.vms[].selinuxRelabelAtBoot.
	// +optional
	SelinuxRelabelAtBoot bool `json:"selinuxRelabelAtBoot,omitempty"`
	// SelinuxRelabelExclude lists guest directories excluded from SELinux relabeling during conversion.
	// Passed to virt-v2v as --selinux-relabel-exclude. Can be overridden per VM via spec.vms[].selinuxRelabelExclude.
	// Use carefully: changes made inside excluded directories during customization may retain incorrect
	// SELinux labels and cause failures later. Only exclude directories that are known not to need relabeling.
	// +optional
	SelinuxRelabelExclude []string `json:"selinuxRelabelExclude,omitempty"`
	// DeleteGuestConversionPod determines if the guest conversion pod should be deleted after successful migration.
	// Note:
	//   - If this option is enabled and migration succeeds then the pod will get deleted. However the VM could still not boot and the virt-v2v logs, with additional information, will be deleted alongside guest conversion pod.
	//   - If migration fails the conversion pod will remain present even if this option is enabled.
	// +optional
	DeleteGuestConversionPod bool `json:"deleteGuestConversionPod,omitempty"`
	// DeleteVmOnFailMigration controls whether the target VM created by this Plan is deleted when a migration fails.
	// When true and the migration fails after the target VM has been created, the controller
	// will delete the target VM (and related target-side resources) during failed-migration cleanup
	// and when the Plan is deleted. When false the target VM is preserved to aid
	// troubleshooting. The source VM is never modified.
	//
	// Note: If the Plan-level option is set to true, the VM-level option will be ignored.
	//
	// +optional
	// +kubebuilder:default:=true
	DeleteVmOnFailMigration bool `json:"deleteVmOnFailMigration,omitempty"`
	// InstallLegacyDrivers determines whether to install legacy windows drivers in the VM.
	//The following Vm's are lack of SHA-2 support and need legacy drivers:
	// Windows XP (all)
	// Windows Server 2003
	// Windows Vista (all)
	// Windows Server 2008
	// Windows 7 (pre-SP1)
	// Windows Server 2008 R2
	// Behavior:
	// - If set to nil (unset), the system will automatically detect whether the VM requires legacy drivers
	//   based on its guest OS type (using IsLegacyWindows).
	// - If set to true, legacy drivers will be installed unconditionally by setting the VIRTIO_WIN environment variable.
	// - If set to false, legacy drivers will be skipped, and the system will fall back to using the standard (SHA-2 signed) drivers.
	//
	// When enabled, legacy drivers are exposed to the virt-v2v conversion process via the VIRTIO_WIN environment variable,
	// which points to the legacy ISO at /usr/local/virtio-win-legacy.iso.
	InstallLegacyDrivers *bool `json:"installLegacyDrivers,omitempty"`
	// EnableNestedVirtualization controls whether nested virtualization CPU features (vmx for Intel,
	// svm for AMD) are requested on the target VM.
	//
	// - nil (default): Auto-detect from the source VM settings. If the source had nested
	//   virtualization enabled, the target will request it; otherwise no CPU feature is added.
	// - true: Request nested virtualization on the target VM (overrides source settings).
	//   Both vmx and svm CPU features are added with policy "optional", meaning the VM will
	//   have nested virtualization only if the underlying host hardware supports it.
	//   This does NOT guarantee nested virtualization; it is a best-effort hint to the hypervisor.
	// - false: Explicitly disable nested virtualization on the target VM (overrides source settings).
	//   Both vmx and svm CPU features are added with policy "disable", unconditionally preventing
	//   nested virtualization regardless of host capability.
	//
	// Both vmx and svm are added together so the VM is portable across Intel and AMD hosts.
	// The "optional" policy activates only the feature the host CPU supports; the other is ignored.
	//
	// +optional
	EnableNestedVirtualization *bool `json:"enableNestedVirtualization,omitempty"`
	// Determines if the plan should skip the guest conversion.
	// +kubebuilder:default:=false
	SkipGuestConversion bool `json:"skipGuestConversion,omitempty"`
	// useCompatibilityMode controls whether to use VirtIO devices when skipGuestConversion is true (Raw Copy mode).
	// This setting has no effect when skipGuestConversion is false (V2V Conversion always uses VirtIO).
	// - true (default): Use compatibility devices (SATA bus, E1000E NIC) to ensure bootability
	// - false: Use high-performance VirtIO devices (requires VirtIO drivers already installed in source VM)
	// +kubebuilder:default:=true
	UseCompatibilityMode bool `json:"useCompatibilityMode,omitempty"`
	// Migration type. e.g. "cold", "warm", "live", "conversion". Supersedes the `warm` boolean if set.
	// +optional
	// +kubebuilder:validation:Enum=cold;warm;live;conversion
	Type MigrationType `json:"type,omitempty"`
	// TargetPowerState specifies the desired power state of the target VM after migration.
	// - "on": Target VM will be powered on after migration
	// - "off": Target VM will be powered off after migration
	// - "auto" or nil (default): Target VM will match the source VM's power state
	// +optional
	// +kubebuilder:validation:Enum=on;off;auto
	TargetPowerState plan.TargetPowerState `json:"targetPowerState,omitempty"`
	// RunPreflightInspection controls whether an inspection step on VM base disks is performed before starting the first disk transfer. Applies only to warm migrations from VMWare.
	// - true (default): Inspection step runs before transferring any disks and may fail if it detects the migration would fail.
	// - false: No inspection is performed before disk transfer.
	// +kubebuilder:default:=true
	RunPreflightInspection bool `json:"runPreflightInspection,omitempty"`
	// CustomizationScripts references a ConfigMap containing customization scripts
	// to run during guest conversion. The ConfigMap must exist in the specified
	// namespace and contain script files with keys following these patterns:
	//   - Windows: [0-9]+_win_firstboot_[description_text].ps1
	//   - Linux: [0-9]+_linux_(run|firstboot)_[description_text].sh
	// Scripts are mounted at /mnt/dynamic_scripts in the conversion pod and
	// executed by virt-customize. The number at the start of the key determines the
	// execution order. If not specified, no custom scripts are injected.
	// +optional
	CustomizationScripts *core.ObjectReference `json:"customizationScripts,omitempty"`
	// VirtV2vImage overrides the global virt-v2v container image for this plan.
	// When set, virt-v2v pods created by this plan will use this image instead
	// of the cluster-wide VIRT_V2V_IMAGE setting.
	// Use this to run different virt-v2v builds for specific migration scenarios
	VirtV2vImage string `json:"virtV2vImage,omitempty"`
	// XfsCompatibility overrides the global virt-v2v container image for this plan.
	// When set, virt-v2v pods created by this plan will use the XFS compatible image
	// VIRT_V2V_IMAGE_XFS instead of the cluster-wide VIRT_V2V_IMAGE setting.
	// Use this to enable XFSv4 compatibility mode for specific plan.
	// Warning: Enabling XFSv4 support will drop support for BTRFS for the specific plan. Ensure that the plan only selects VMs with supported filesystem.
	// +kubebuilder:default:=false
	XfsCompatibility bool `json:"xfsCompatibility,omitempty"`
	// Fstrim runs fstrim on the guest filesystems during conversion, discarding
	// unused blocks (UNMAP) on the destination volumes. Useful for copy methods
	// that copy every block of the source disk (XCOPY offload), which otherwise
	// leave the destination fully allocated. Requires storage that honors
	// discards; conversion takes longer when enabled.
	// +optional
	Fstrim bool `json:"fstrim,omitempty"`
	// TagMapping configures how vSphere tags are converted to Kubernetes labels on the destination VM.
	// Only applicable to vSphere sources; ignored for other providers (EC2, Hyper-V, oVirt, OpenStack).
	// If not specified, all tags become labels (default behavior).
	// If specified with Disabled: true, no tags become labels.
	// If specified with LabelTags, only those tags become labels; others are ignored.
	// Custom attributes always become annotations regardless of this setting.
	// Examples:
	//   tagMapping:
	//     disabled: true
	//
	//   tagMapping:
	//     labelTags:
	//       - owner
	//       - cost-center
	//       - environment
	// +optional
	TagMapping *TagMapping `json:"tagMapping,omitempty"`
}

// Find a planned VM.
func (r *PlanSpec) FindVM(ref ref.Ref) (v *plan.VM, found bool) {
	for i := range r.VMs {
		vm := r.VMs[i]
		if vm.ID != "" && vm.ID == ref.ID {
			found = true
			v = &vm
			return
		}
	}
	// Fallback: match by Name when the spec VM has no ID
	for i := range r.VMs {
		vm := r.VMs[i]
		if vm.ID == "" && vm.Name != "" && vm.Name == ref.Name {
			found = true
			v = &vm
			return
		}
	}

	return
}

// PlanStatus defines the observed state of Plan.
type PlanStatus struct {
	// Conditions.
	libcnd.Conditions `json:",inline"`
	// The most recent generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// NetAppShiftDestination indicates whether the plan's storage map resolves to a NetApp
	// Shift/Trident destination StorageClass.
	// +optional
	NetAppShiftDestination bool `json:"netAppShiftDestination,omitempty"`
	// Migration
	Migration plan.MigrationStatus `json:"migration,omitempty"`
}

// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:openapi-gen=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="READY",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="EXECUTING",type=string,JSONPath=".status.conditions[?(@.type=='Executing')].status"
// +kubebuilder:printcolumn:name="SUCCEEDED",type=string,JSONPath=".status.conditions[?(@.type=='Succeeded')].status"
// +kubebuilder:printcolumn:name="FAILED",type=string,JSONPath=".status.conditions[?(@.type=='Failed')].status"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
type Plan struct {
	meta.TypeMeta   `json:",inline"`
	meta.ObjectMeta `json:"metadata,omitempty"`
	Spec            PlanSpec   `json:"spec,omitempty"`
	Status          PlanStatus `json:"status,omitempty"`
	// Referenced resources populated
	// during validation.
	Referenced `json:"-"`
}

// IsWarm returns true if the plan is a warm migration.
// Supports both the deprecated 'warm: true' field (for backward compatibility)
// and the current 'type: warm' field.
func (p *Plan) IsWarm() bool {
	return p.Spec.Warm || p.Spec.Type == MigrationWarm
}

// If the plan calls for the vm to be cold migrated to the local cluster, we can
// just use virt-v2v directly to convert the vm while copying data over. In other
// cases, we use CDI to transfer disks to the destination cluster and then use
// virt-v2v-in-place to convert these disks after cutover.
//
// Note: this is called once per VM from several places (adapters, scheduler, migrator,
// kubevirt.go, migration.go) on every reconcile, so it must not perform any API/client calls itself.
func (p *Plan) ShouldUseV2vForTransfer(vmRef ref.Ref) (bool, error) {
	source := p.Provider.Source
	if source == nil {
		return false, liberr.New("Cannot analyze plan, source provider is missing.")
	}
	destination := p.Provider.Destination
	if destination == nil {
		return false, liberr.New("Cannot analyze plan, destination provider is missing.")
	}

	switch source.Type() {
	case VSphere:
		// The virt-v2v transfers all disks attached to the VM. If we want to skip the shared disks so we don't transfer
		// them multiple times we need to manage the transfer using KubeVirt CDI DataVolumes and v2v-in-place.
		migrateSharedDisks := p.Spec.MigrateSharedDisks
		planVM, found := p.Spec.FindVM(vmRef)
		if found && planVM.MigrateSharedDisks != nil {
			migrateSharedDisks = *planVM.MigrateSharedDisks
		}
		if p.IsWarm() || !destination.IsHost() || !migrateSharedDisks ||
			p.Spec.SkipGuestConversion || p.Spec.Type == MigrationOnlyConversion {
			return false, nil
		}
		if found && len(planVM.ExcludeDisks) > 0 {
			// virt-v2v copies every attached disk; skip excluded disks via CDI instead.
			return false, nil
		}
		if p.HasNetAppShiftDestination() {
			return false, nil
		}
		if p.IsUsingOffloadPlugin() {
			return false, nil
		}
		return true, nil
	case Ova:
		return true, nil
	case HyperV:
		if p.IsWarm() {
			return false, nil
		}
		return true, nil
	default:
		return false, nil
	}
}

func (p *Plan) HasNetAppShiftDestination() bool {
	return p.Status.NetAppShiftDestination
}

// DestinationHasUdnNetwork reports whether the target namespace is a primary UDN.
// Lookup errors are treated as non-UDN (false). Prefer DestinationHasUdnNetworkErr
// when the caller must distinguish errors from a definitive non-UDN result.
func (r *Plan) DestinationHasUdnNetwork(client k8sclient.Client) bool {
	has, _ := r.DestinationHasUdnNetworkErr(client)
	return has
}

// DestinationHasUdnNetworkErr is like DestinationHasUdnNetwork but propagates
// namespace/NAD lookup errors instead of treating them as non-UDN.
func (r *Plan) DestinationHasUdnNetworkErr(client k8sclient.Client) (bool, error) {
	key := k8sclient.ObjectKey{
		Name: r.Spec.TargetNamespace,
	}
	namespace := &core.Namespace{}
	err := client.Get(context.TODO(), key, namespace)
	if err != nil {
		return false, err
	}
	_, hasUdnLabel := namespace.Labels[namespaceLabelPrimaryUDN]
	if !hasUdnLabel {
		return false, nil
	}

	nadList := &k8snet.NetworkAttachmentDefinitionList{}
	listOpts := []k8sclient.ListOption{
		k8sclient.InNamespace(r.Spec.TargetNamespace),
		k8sclient.MatchingLabels{nadLabelUDN: ""},
	}

	err = client.List(context.TODO(), nadList, listOpts...)
	if err != nil {
		return false, err
	}

	return len(nadList.Items) > 0, nil
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type PlanList struct {
	meta.TypeMeta `json:",inline"`
	meta.ListMeta `json:"metadata,omitempty"`
	Items         []Plan `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Plan{}, &PlanList{})
}

func (r *Plan) IsSourceProviderOpenstack() bool {
	return r.Provider.Source.Type() == OpenStack
}

func (r *Plan) IsSourceProviderOvirt() bool {
	return r.Provider.Source.Type() == OVirt
}

func (r *Plan) IsSourceProviderOCP() bool {
	return r.Provider.Source.Type() == OpenShift
}

func (r *Plan) IsSourceProviderVSphere() bool { return r.Provider.Source.Type() == VSphere }

func (r *Plan) IsSourceProviderHyperV() bool {
	return r.Provider.Source.Type() == HyperV
}

func (r *Plan) ShouldRunPreflightInspection() bool {
	if r.Spec.SkipGuestConversion || !r.Spec.RunPreflightInspection {
		return false
	}
	// VMware: warm only (requires snapshot for disk access)
	if r.IsSourceProviderVSphere() {
		return r.IsWarm()
	}
	// Hyper-V: cold with preCopySourceDisks, or warm.
	// For warm, the inspection runs after StoreInitialSnapshotDeltas and uses
	// the frozen parent VHDX.
	if r.IsSourceProviderHyperV() {
		return r.Spec.PreCopySourceDisks || r.IsWarm()
	}
	return false
}

// IsUsingOffloadPlugin determines if any of the mappings is using storage offload
func (r *Plan) IsUsingOffloadPlugin() bool {
	if r.Map.Storage == nil {
		return false
	}
	dsMapIn := r.Map.Storage.Spec.Map
	for _, m := range dsMapIn {
		if m.OffloadPlugin != nil && (m.OffloadPlugin.VSphereXcopyPluginConfig != nil ||
			m.OffloadPlugin.VSphereNfsCopyPluginConfig != nil || m.OffloadPlugin.CsiVolumeImport != nil) {
			return true
		}
	}
	return false
}

// PVCNameTemplateData contains all fields used in PVC naming templates across all providers.
// Fields not applicable to a given provider are left empty (zero value).
type PVCNameTemplateData struct {
	// VmName is the original source VM name (all providers).
	VmName string `json:"vmName"`
	// TargetVmName is the DNS1123-safe target VM name (all providers).
	TargetVmName string `json:"targetVmName"`
	// PlanName is the migration plan name (all providers).
	PlanName string `json:"planName"`
	// DiskIndex is the sequential index of the disk being migrated (all providers).
	DiskIndex int `json:"diskIndex"`
	// VmId is the source VM identifier from the provider (all providers).
	VmId string `json:"vmId"`

	// WinDriveLetter is the Windows drive letter, lowercase (vSphere only; requires guest agent).
	WinDriveLetter string `json:"winDriveLetter,omitempty"`
	// RootDiskIndex is the index of the root/boot disk (vSphere only).
	RootDiskIndex int `json:"rootDiskIndex,omitempty"`
	// Shared is true if the disk is shared by multiple VMs (vSphere only).
	Shared bool `json:"shared,omitempty"`
	// FileName is the source VMDK file name including suffix (vSphere only).
	FileName string `json:"fileName,omitempty"`

	// SourcePVCName is the name of the PVC in the source cluster (OpenShift only).
	SourcePVCName string `json:"sourcePVCName,omitempty"`
	// SourcePVCNamespace is the namespace of the PVC in the source cluster (OpenShift only).
	SourcePVCNamespace string `json:"sourcePVCNamespace,omitempty"`

	// VolumeID is the original EBS volume ID (EC2 only).
	VolumeID string `json:"volumeID,omitempty"`
	// SnapshotID is the snapshot ID used to create the volume (EC2 only).
	SnapshotID string `json:"snapshotID,omitempty"`

	// DiskId is the provider-specific disk identifier (Hyper-V VHDX GUID, oVirt disk attachment ID).
	DiskId string `json:"diskId,omitempty"`
}

// VolumeNameTemplateData contains fields used in naming templates.
type VolumeNameTemplateData struct {
	PVCName     string `json:"pvcName,omitempty"`
	VolumeIndex int    `json:"volumeIndex,omitempty"`
}

// NetworkNameTemplateData contains fields used in naming templates.
type NetworkNameTemplateData struct {
	// NetworkName is the name of the Multus network attachment definition if target network is multus, empty otherwise
	NetworkName string `json:"networkName,omitempty"`
	// NetworkNamespace is the namespace where the network attachment definition is located if target network is multus
	NetworkNamespace string `json:"networkNamespace,omitempty"`
	// NetworkType is the type of the network ("Multus" or "Pod")
	NetworkType string `json:"networkType,omitempty"`
	// NetworkIndex is the sequential index of the network interface (0-based)
	NetworkIndex int `json:"networkIndex,omitempty"`
}

type TagMapping struct {
	// Disabled completely prevents all tags from being converted to labels.
	// When true, LabelTags is ignored and no tag labels are applied.
	// +optional
	Disabled bool `json:"disabled,omitempty"`
	// LabelTags filters which vSphere tags become labels (case-insensitive).
	// Empty means all tags become labels. Ignored when Disabled is true.
	// +optional
	LabelTags []string `json:"labelTags,omitempty"`
}
