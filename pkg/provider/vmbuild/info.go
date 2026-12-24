// Package vmbuild renders destination objects (VirtualMachine or
// VirtualMachineTemplate) from a provider-agnostic VMBuildInfo struct.
// Providers fill the struct from their inventory. This package owns
// rendering only.
package vmbuild

import core "k8s.io/api/core/v1"

// OutputKind selects which built-in template renders a VMBuildInfo.
type OutputKind int

const (
	// VirtualMachine renders a kubevirt.io/v1 VirtualMachine.
	VirtualMachine OutputKind = iota
	// VirtualMachineTemplate renders a CNV 5.0 VMTemplate CR
	// (template.kubevirt.io/v1beta1, verified on CNV 5.0.3).
	VirtualMachineTemplate
)

// String describes the OutputKind for logging and errors.
func (k OutputKind) String() string {
	switch k {
	case VirtualMachine:
		return "VirtualMachine"
	case VirtualMachineTemplate:
		return "VirtualMachineTemplate"
	default:
		return "unknown"
	}
}

// VMBuildInfo is the single typed contract between inventory collection
// and destination-object rendering.
type VMBuildInfo struct {
	// Identity / placement
	Name           string // target name (plan target name / normalized source name)
	Namespace      string // plan target namespace
	SourceID       string // source object identifier (e.g. vSphere MoRef)
	SourceName     string // source object name
	SourceKind     string // vm | template
	SourceProvider string // e.g. vsphere
	Plan           string // plan name
	Migration      string // migration UID

	// Guest
	GuestOS    string // guest full name from inventory
	GuestID    string // e.g. rhel9_64Guest
	Firmware   string // bios | uefi
	SecureBoot bool
	TPM        bool

	// Compute
	VCPUs          int
	CoresPerSocket int
	Sockets        int
	MemoryMiB      int64

	// Boot & devices
	BootOrder []DiskRef
	Disks     []DiskInfo
	NICs      []NICInfo
	Inputs    []InputInfo

	// CNV boot-source wiring hints
	InstanceType     string // plan/VM instancetype override
	InstanceTypeKind string // resolved instancetype kind (namespaced or cluster)
	Preference       string // plan/VM preference override
	PreferenceKind   string // resolved preference kind (namespaced or cluster)
	UsesInstanceType bool   // when set, explicit domain cpu/memory are omitted (instancetype wins)

	// Source tags mapped per plan TagMapping + plan TargetLabels
	Labels      map[string]string
	Annotations map[string]string

	// Destination wiring
	PVCNames           []string
	TargetLabels       map[string]string
	TargetAffinity     *core.Affinity
	TargetNodeSelector map[string]string

	// DataVolumes to embed
	DataVolumes []DataVolumeInfo
}

// DiskInfo describes a source disk and its destination PVC.
type DiskInfo struct {
	Name         string
	Bus          string // virtio | sata | scsi | ...
	SizeGiB      int64
	BootOrder    uint
	PVCName      string
	StorageClass string // storage class of the imported PVC, reused by clones
}

// DiskRef references a disk (e.g. for the boot order list).
type DiskRef struct {
	Name string
	Bus  string
}

// NICInfo describes a source NIC mapped to a destination network.
type NICInfo struct {
	Name    string
	Mac     string
	Model   string // virtio | e1000e
	Network string // "pod" for the pod network, otherwise the multus network name
}

// InputInfo describes an input device (e.g. a tablet).
type InputInfo struct {
	Name string // tablet
	Type string // tablet
	Bus  string // virtio | usb
}

// DataVolumeInfo describes a DataVolume to embed in the destination object.
type DataVolumeInfo struct {
	Name         string // DV name; may contain ${NAME} for parameter substitution
	SizeGiB      int64
	StorageClass string
	// SourcePVC clones an existing PVC into the DV (used for template
	// outputs so each instantiation gets its own disk).
	SourcePVC       string
	SourceNamespace string
}
