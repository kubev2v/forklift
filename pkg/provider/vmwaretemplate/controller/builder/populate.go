// Package builder turns vSphere inventory objects into vmbuild.VMBuildInfo.
package builder

import (
	"fmt"
	"regexp"
	"strings"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	"github.com/kubev2v/forklift/pkg/controller/plan/util"
	"github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	"github.com/kubev2v/forklift/pkg/provider/vmbuild"

	core "k8s.io/api/core/v1"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	AnnDisplayName = "openshift.io/display-name"
	AnnOriginalID  = "original-ID"

	networkTypePod     = "pod"
	networkTypeMultus  = "multus"
	networkTypeIgnored = "ignored"

	sourceTagKeyPrefix = "vsphere.forklift.konveyor.io/"
	inputTablet        = "tablet"
	busVirtio          = "virtio"
	busSATA            = "sata"
	efiFirmware        = "efi"
	uefiFirmware       = "uefi"
	biosFirmware       = "bios"
)

var backingFilePattern = regexp.MustCompile(`-\d\d\d\d\d\d.vmdk`)

func trimBackingFileName(fileName string) string {
	return backingFilePattern.ReplaceAllString(fileName, ".vmdk")
}

// Options carries the extra inputs Populate needs beyond the inventory VM.
type Options struct {
	// Inventory resolves source networks for the network mapping. May be
	// nil when the plan has no network map (NICs are then skipped).
	Inventory web.Client
	// MigrationUID is recorded on the VMBuildInfo for traceability.
	MigrationUID string
	// DestinationClient resolves instancetype and preference kinds on the
	// destination. May be nil in tests, kinds are then left unset.
	DestinationClient client.Client
}

// Populate converts a vSphere inventory VM (or template) into a
// vmbuild.VMBuildInfo. Deterministic: the same inventory snapshot always
// renders the same info.
//
// Returns an error when a disk has no matching PVC.
func Populate(vm *model.VM, status *plan.VMStatus, planSpec *api.Plan, pvcs []*core.PersistentVolumeClaim, opts Options) (info vmbuild.VMBuildInfo, err error) {
	if vm == nil {
		return info, fmt.Errorf("nil inventory VM")
	}
	if status == nil {
		return info, fmt.Errorf("nil VM status")
	}
	if planSpec == nil {
		return info, fmt.Errorf("nil plan")
	}

	name := status.NewName
	if name == "" {
		name = status.Name
	}

	sourceKind := "vm"
	if vm.IsTemplate {
		sourceKind = "template"
	}

	labels := make(map[string]string, len(vm.Tags))
	for _, tag := range vm.Tags {
		mapTag(labels, tag, planSpec.Spec.TagMapping)
	}

	annotations := map[string]string{}
	if status.NewName != "" {
		annotations[AnnDisplayName] = status.Name
		annotations[AnnOriginalID] = status.ID
	}

	efi := strings.EqualFold(vm.Firmware, efiFirmware) || strings.EqualFold(vm.Firmware, uefiFirmware)
	firmware := biosFirmware
	if efi {
		firmware = uefiFirmware
	}

	coresPerSocket := int(vm.CoresPerSocket)
	if coresPerSocket < 1 {
		coresPerSocket = 1
	}
	vcpus := int(vm.CpuCount)
	sockets := vcpus / coresPerSocket
	if vcpus > 0 && vcpus%coresPerSocket != 0 {
		sockets++
	}
	if sockets < 1 {
		sockets = 1
	}

	compatibilityBus := planSpec.Spec.SkipGuestConversion && planSpec.Spec.UseCompatibilityMode
	diskBus := busVirtio
	if compatibilityBus {
		diskBus = busSATA
	}

	// Boot disk: plan VM rootDisk (device letter), else the virt-v2v
	// detected boot disk, else the first disk.
	bootDisk := 0
	for i := range planSpec.Spec.VMs {
		vmConf := &planSpec.Spec.VMs[i]
		if vmConf.ID == status.ID {
			if vmConf.RootDisk != "" {
				bootDisk = util.GetBootDiskNumber(vmConf.RootDisk)
			} else if status.DetectedBootDisk != nil && *status.DetectedBootDisk >= 0 {
				bootDisk = *status.DetectedBootDisk
			}
			break
		}
	}

	pvcMap := make(map[string]*core.PersistentVolumeClaim, len(pvcs))
	for i := range pvcs {
		pvc := pvcs[i]
		source := pvc.Annotations[planbase.AnnDiskSource]
		if source == "" {
			source = pvc.Annotations[planbase.AnnImportBackingFile]
		}
		if source != "" {
			pvcMap[trimBackingFileName(source)] = pvc
		}
	}

	disks := vm.SortedDisksAsVmware()
	diskInfos := make([]vmbuild.DiskInfo, 0, len(disks))
	var bootOrder []vmbuild.DiskRef
	var missing []string
	for i, disk := range disks {
		pvc := pvcMap[trimBackingFileName(disk.File)]
		if pvc == nil {
			missing = append(missing, disk.File)
			continue
		}
		sizeGiB := (disk.Capacity + (1 << 30) - 1) >> 30
		bootOrderValue := uint(0)
		if i == bootDisk {
			bootOrderValue = 1
		}
		diskName := fmt.Sprintf("vol-%d", i)
		diskInfos = append(diskInfos, vmbuild.DiskInfo{
			Name:         diskName,
			Bus:          diskBus,
			SizeGiB:      sizeGiB,
			BootOrder:    bootOrderValue,
			PVCName:      pvc.Name,
			StorageClass: ptr.Deref(pvc.Spec.StorageClassName, ""),
		})
		if i == bootDisk {
			bootOrder = []vmbuild.DiskRef{{Name: diskName, Bus: diskBus}}
		}
	}
	if len(missing) > 0 {
		return info, fmt.Errorf("no matching PVC for disk(s) %s", strings.Join(missing, ", "))
	}

	nics, err := populateNICs(vm, planSpec, opts, compatibilityBus)
	if err != nil {
		return info, err
	}
	// A template must not carry VM-specific identity: instances get fresh
	// MACs, so the source MACs are never rendered.
	if planSpec.Spec.Type == api.MigrationTemplate {
		for i := range nics {
			nics[i].Mac = ""
		}
	}

	pvcNames := make([]string, 0, len(diskInfos))
	var dataVolumes []vmbuild.DataVolumeInfo
	for i, d := range diskInfos {
		pvcNames = append(pvcNames, d.PVCName)
		if planSpec.Spec.Type == api.MigrationTemplate {
			_ = i
			dataVolumes = append(dataVolumes, vmbuild.DataVolumeInfo{
				Name:            vmbuild.VMParamNamePlaceholder + "-" + d.Name,
				SizeGiB:         d.SizeGiB,
				StorageClass:    d.StorageClass,
				SourcePVC:       d.PVCName,
				SourceNamespace: planSpec.Spec.TargetNamespace,
			})
		}
	}

	guestOS := vm.GuestName
	if guestOS == "" {
		guestOS = vm.GuestNameFromVmwareTools
	}

	info = vmbuild.VMBuildInfo{
		Name:               name,
		Namespace:          planSpec.Spec.TargetNamespace,
		SourceID:           vm.ID,
		SourceName:         vm.Name,
		SourceKind:         sourceKind,
		SourceProvider:     string(api.VSphere),
		Plan:               planSpec.Name,
		Migration:          opts.MigrationUID,
		GuestOS:            guestOS,
		GuestID:            vm.GuestID,
		Firmware:           firmware,
		SecureBoot:         vm.SecureBoot,
		TPM:                vm.TpmEnabled,
		VCPUs:              vcpus,
		CoresPerSocket:     coresPerSocket,
		Sockets:            sockets,
		MemoryMiB:          int64(vm.MemoryMB),
		BootOrder:          bootOrder,
		Disks:              diskInfos,
		NICs:               nics,
		Inputs:             []vmbuild.InputInfo{{Name: inputTablet, Type: inputTablet, Bus: tabletBus(compatibilityBus)}},
		InstanceType:       status.InstanceType,
		InstanceTypeKind:   lookupKind(opts.DestinationClient, planSpec.Spec.TargetNamespace, status.InstanceType, false),
		Preference:         status.Preference,
		PreferenceKind:     lookupKind(opts.DestinationClient, planSpec.Spec.TargetNamespace, status.Preference, true),
		UsesInstanceType:   status.InstanceType != "",
		Labels:             labels,
		Annotations:        annotations,
		PVCNames:           pvcNames,
		DataVolumes:        dataVolumes,
		TargetLabels:       planSpec.Spec.TargetLabels,
		TargetAffinity:     planSpec.Spec.TargetAffinity,
		TargetNodeSelector: planSpec.Spec.TargetNodeSelector,
	}
	return info, nil
}

// lookupKind resolves the destination kind (namespaced or cluster-scoped)
// for an instancetype or preference name. Unresolved names leave the kind
// unset, matching the VM flow's degraded behavior.
func lookupKind(c client.Client, namespace, name string, preference bool) string {
	if c == nil || name == "" {
		return ""
	}
	var (
		kind string
		err  error
	)
	if preference {
		kind, err = planbase.LookupPreference(c, namespace, name)
	} else {
		kind, err = planbase.LookupInstancetype(c, namespace, name)
	}
	if err != nil {
		return ""
	}
	return kind
}

func tabletBus(compatibility bool) string {
	if compatibility {
		return "usb"
	}
	return busVirtio
}

// populateNICs maps source NICs to destination networks using the plan's
// network map. Unmapped or ignored NICs are skipped.
func populateNICs(vm *model.VM, planSpec *api.Plan, opts Options, compatibilityBus bool) ([]vmbuild.NICInfo, error) {
	var nics []vmbuild.NICInfo
	if planSpec.Map.Network == nil {
		// All NICs default to the pod network when there is no mapping.
		podModel := busVirtio
		if compatibilityBus {
			podModel = "e1000e"
		}
		for i, nic := range vm.NICs {
			nics = append(nics, vmbuild.NICInfo{
				Name:    fmt.Sprintf("net-%d", i),
				Mac:     nic.MAC,
				Model:   podModel,
				Network: networkTypePod,
			})
		}
		return nics, nil
	}

	nicKeys, pairsBySource, err := buildNICResolver(vm.NICs, planSpec, opts.Inventory)
	if err != nil {
		return nil, err
	}

	pool := planbase.NewNADPool()
	networkModel := busVirtio
	if compatibilityBus {
		networkModel = "e1000e"
	}

	numNetworks := 0
	for i, nic := range vm.NICs {
		pair, allocated := planbase.AllocateNetwork(pool, pairsBySource[nicKeys[i]])
		if !allocated || pair.Destination.Type == networkTypeIgnored {
			continue
		}
		network := networkTypePod
		switch pair.Destination.Type {
		case networkTypePod:
		case networkTypeMultus:
			network = planbase.QualifiedMultusNetworkName(pair.Destination.Namespace, pair.Destination.Name, planSpec.Spec.TargetNamespace)
			if network == networkTypePod {
				// A NAD literally named "pod" in the target namespace collides
				// with the pod-network sentinel. Always qualify it.
				network = pair.Destination.Namespace + "/" + pair.Destination.Name
			}
		default:
			continue
		}
		nics = append(nics, vmbuild.NICInfo{
			Name:    fmt.Sprintf("net-%d", numNetworks),
			Mac:     nic.MAC,
			Model:   networkModel,
			Network: network,
		})
		numNetworks++
	}
	return nics, nil
}

// buildNICResolver groups the network-map pairs by source network key.
func buildNICResolver(nics []vsphere.NIC, planSpec *api.Plan, inventory web.Client) ([]string, map[string][]api.NetworkPair, error) {
	pairsBySource := map[string][]api.NetworkPair{}
	if planSpec.Map.Network != nil {
		for i := range planSpec.Map.Network.Spec.Map {
			pair := &planSpec.Map.Network.Spec.Map[i]
			network := &model.Network{}
			if inventory != nil {
				if err := inventory.Find(network, pair.Source.Ref); err != nil {
					return nil, nil, fmt.Errorf("lookup network %q: %w", pair.Source.String(), err)
				}
				if network.Variant == vsphere.NetDvPortGroup || network.Variant == vsphere.OpaqueNetwork {
					pairsBySource[network.Key] = append(pairsBySource[network.Key], *pair)
				}
				pairsBySource[network.ID] = append(pairsBySource[network.ID], *pair)
			} else {
				pairsBySource[pair.Source.ID] = append(pairsBySource[pair.Source.ID], *pair)
			}
		}
	}
	nicKeys := make([]string, len(nics))
	for i, nic := range nics {
		nicKeys[i] = nic.Network.ID
	}
	return nicKeys, pairsBySource, nil
}

// Tag mapping (kept local to avoid touching the vSphere builder).

func mapTag(labels map[string]string, tag vsphere.Tag, tagMapping *api.TagMapping) {
	if tagMapping != nil && tagMapping.Disabled {
		return
	}
	if tagMapping != nil && len(tagMapping.LabelTags) > 0 && !isInLabelTags(tag.Name, tagMapping.LabelTags) {
		return
	}
	sanitizedKey := sanitizeForK8sMetadata(tag.Name)
	if sanitizedKey == "" {
		return
	}
	labels[sourceTagKeyPrefix+sanitizedKey] = sanitizeForK8sMetadata(tag.Description)
}

func isInLabelTags(tagName string, labelTags []string) bool {
	for _, lt := range labelTags {
		if strings.EqualFold(tagName, lt) {
			return true
		}
	}
	return false
}

var invalidMetadataValueRx = regexp.MustCompile(`[^a-zA-Z0-9._-]`)

func sanitizeForK8sMetadata(s string) string {
	if s == "" {
		return ""
	}
	if len(k8svalidation.IsValidLabelValue(s)) == 0 {
		return s
	}
	sanitized := invalidMetadataValueRx.ReplaceAllString(s, "_")
	sanitized = strings.Trim(sanitized, "_.-")
	if len(sanitized) > 63 {
		sanitized = sanitized[:63]
		sanitized = strings.TrimRight(sanitized, "_.-")
	}
	return sanitized
}
