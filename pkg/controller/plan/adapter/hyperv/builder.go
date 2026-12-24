package hyperv

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/provider/model/hyperv"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/hyperv"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libitr "github.com/kubev2v/forklift/pkg/lib/itinerary"
	"github.com/kubev2v/forklift/pkg/settings"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/utils/ptr"
	cnv "kubevirt.io/api/core/v1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
)

// Firmware types
const (
	BIOS = "bios"
	UEFI = "uefi"
)

// Network types
const (
	Pod     = "pod"
	Multus  = "multus"
	Ignored = "ignored"
)

// Template label keys
const (
	templateOSLabel       = "os.template.kubevirt.io/%s"
	templateWorkloadLabel = "workload.template.kubevirt.io/server"
	templateFlavorLabel   = "flavor.template.kubevirt.io/medium"
	redHatGuestOS         = "red hat"
	centosGuestOS         = "centos"
	defaultTemplateOS     = "rhel8.1"
)

// mapHypervGuestOS maps Hyper-V guest OS name strings (from KVP exchange) to
// KubeVirt template OS identifiers.
func mapHypervGuestOS(guestOS string) string {
	os := strings.ToLower(guestOS)
	switch {
	case strings.Contains(os, "windows server 2022"):
		return "win2k22"
	case strings.Contains(os, "windows server 2019"):
		return "win2k19"
	case strings.Contains(os, "windows server 2016"):
		return "win2k16"
	case strings.Contains(os, "windows server 2012 r2"):
		return "win2k12r2"
	case strings.Contains(os, "windows server 2012"):
		return "win2k12r2"
	case strings.Contains(os, "windows 11"):
		return "win11"
	case strings.Contains(os, "windows 10"):
		return "win10"
	case strings.Contains(os, "windows"):
		return "win10"
	case strings.Contains(os, redHatGuestOS) && (strings.Contains(os, " 9.") || strings.Contains(os, " 9 ") || strings.HasSuffix(os, " 9")):
		return "rhel9.4"
	case strings.Contains(os, redHatGuestOS) && (strings.Contains(os, " 8.") || strings.Contains(os, " 8 ") || strings.HasSuffix(os, " 8")):
		return defaultTemplateOS
	case strings.Contains(os, redHatGuestOS) && (strings.Contains(os, " 7.") || strings.Contains(os, " 7 ") || strings.HasSuffix(os, " 7")):
		return "rhel7.7"
	case strings.Contains(os, redHatGuestOS):
		return defaultTemplateOS
	case strings.Contains(os, centosGuestOS) && (strings.Contains(os, " 9.") || strings.Contains(os, " 9 ") || strings.HasSuffix(os, " 9")):
		return "centos-stream9"
	case strings.Contains(os, centosGuestOS) && (strings.Contains(os, " 8.") || strings.Contains(os, " 8 ") || strings.HasSuffix(os, " 8")):
		return "centos8"
	case strings.Contains(os, centosGuestOS) && (strings.Contains(os, " 7.") || strings.Contains(os, " 7 ") || strings.HasSuffix(os, " 7")):
		return "centos7.0"
	case strings.Contains(os, centosGuestOS):
		return "centos7.0"
	case strings.Contains(os, "ubuntu"):
		return "ubuntu18.04"
	case strings.Contains(os, "debian"):
		return "debian10"
	case strings.Contains(os, "fedora"):
		return "fedora31"
	case strings.Contains(os, "suse") || strings.Contains(os, "sles"):
		return "opensuse15.0"
	case strings.Contains(os, "linux"):
		return defaultTemplateOS
	default:
		return ""
	}
}

type Builder struct {
	*plancontext.Context
}

// SMB credentials handled by CSI driver at pod mount time, not per-VM
func (r *Builder) Secret(_ ref.Ref, _, _ *core.Secret) error {
	return nil
}

// No per-VM config needed for HyperV
func (r *Builder) ConfigMap(_ ref.Ref, _ *core.Secret, _ *core.ConfigMap) error {
	return nil
}

func (r *Builder) VirtualMachine(vmRef ref.Ref, object *cnv.VirtualMachineSpec, persistentVolumeClaims []*core.PersistentVolumeClaim, usesInstanceType bool, sortVolumesByLibvirt bool) error {
	vm := &model.VM{}
	err := r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		return liberr.Wrap(err, "vm", vmRef.String())
	}

	if object.Template == nil {
		object.Template = &cnv.VirtualMachineInstanceTemplateSpec{}
	}
	r.mapDisks(vm, persistentVolumeClaims, object)
	r.mapFirmware(vm, object)
	r.mapInput(object)
	r.mapTpm(vm, object)
	if err := r.mapNetworks(vm, object); err != nil {
		return err
	}
	r.mapCPU(vmRef, vm, object, usesInstanceType)
	r.mapMemory(vm, object, usesInstanceType)

	return nil
}

func (r *Builder) mapDisks(vm *model.VM, pvcs []*core.PersistentVolumeClaim, object *cnv.VirtualMachineSpec) {
	var kVolumes []cnv.Volume
	var kDisks []cnv.Disk

	for i, disk := range vm.Disks {
		pvc := r.findPVC(disk.ID, pvcs)
		if pvc == nil {
			// Fall back to the legacy positional ID for pre-upgrade PVCs.
			pvc = r.findPVC(fmt.Sprintf("%s-disk-%d", vm.ID, i), pvcs)
		}
		if pvc == nil {
			r.Log.Info("PVC not found for disk, skipping",
				"diskID", disk.ID,
				"vmName", vm.Name)
			continue
		}
		volumeName := fmt.Sprintf("vol-%d", i)
		kVolumes = append(kVolumes, cnv.Volume{
			Name: volumeName,
			VolumeSource: cnv.VolumeSource{
				PersistentVolumeClaim: &cnv.PersistentVolumeClaimVolumeSource{
					PersistentVolumeClaimVolumeSource: core.PersistentVolumeClaimVolumeSource{
						ClaimName: pvc.Name,
					},
				},
			},
		})
		kDisks = append(kDisks, cnv.Disk{
			Name: volumeName,
			DiskDevice: cnv.DiskDevice{
				Disk: &cnv.DiskTarget{
					Bus: cnv.DiskBusVirtio,
				},
			},
			Serial: planbase.DiskSerial(disk.ID, vm.ID, i),
		})
	}
	object.Template.Spec.Volumes = kVolumes
	object.Template.Spec.Domain.Devices.Disks = kDisks
}

func (r *Builder) findPVC(diskID string, pvcs []*core.PersistentVolumeClaim) *core.PersistentVolumeClaim {
	for _, pvc := range pvcs {
		if pvc.Annotations != nil {
			if pvc.Annotations[planbase.AnnDiskSource] == diskID {
				return pvc
			}
		}
	}
	return nil
}

func (r *Builder) mapFirmware(vm *model.VM, object *cnv.VirtualMachineSpec) {
	firmware := &cnv.Firmware{}
	if vm.Firmware == UEFI {
		firmware.Bootloader = &cnv.Bootloader{
			EFI: &cnv.EFI{
				SecureBoot: &vm.SecureBoot,
			},
		}
		if vm.SecureBoot {
			object.Template.Spec.Domain.Features = &cnv.Features{
				SMM: &cnv.FeatureState{
					Enabled: &vm.SecureBoot,
				},
			}
		}
	} else {
		firmware.Bootloader = &cnv.Bootloader{BIOS: &cnv.BIOS{}}
	}
	object.Template.Spec.Domain.Firmware = firmware
}

func (r *Builder) mapTpm(vm *model.VM, object *cnv.VirtualMachineSpec) {
	if vm.TpmEnabled {
		// If the VM has vTPM enabled, we need to set Persistent in the VM spec.
		object.Template.Spec.Domain.Devices.TPM = &cnv.TPMDevice{Persistent: ptr.To(true)}
	} else {
		// Force disable the vTPM
		object.Template.Spec.Domain.Devices.TPM = &cnv.TPMDevice{Enabled: ptr.To(false)}
	}
}

func (r *Builder) mapInput(object *cnv.VirtualMachineSpec) {
	object.Template.Spec.Domain.Devices.Inputs = []cnv.Input{
		{
			Type: "tablet",
			Name: "tablet",
			Bus:  cnv.InputBusVirtio,
		},
	}
}

func (r *Builder) findInterfaceIps(vm *model.VM, nic hyperv.NIC) []string {
	var interfaceIps []string
	for _, gn := range vm.GuestNetworks {
		if !strings.EqualFold(gn.MAC, nic.MAC) {
			continue
		}
		if ip := net.ParseIP(gn.IP); ip != nil && ip.To4() != nil {
			interfaceIps = append(interfaceIps, gn.IP)
		}
	}
	return interfaceIps
}

func (r *Builder) mapNetworks(vm *model.VM, object *cnv.VirtualMachineSpec) error {
	var kNetworks []cnv.Network
	var kInterfaces []cnv.Interface
	staticIpInterfaces := make(map[string][]string)

	numNetworks := 0
	hasUDN := r.Plan.DestinationHasUdnNetwork(r.Destination)
	pool := planbase.NewNADPool()
	nicKeys, pairsBySource, err := r.buildNICResolver(vm.NICs)
	if err != nil {
		return err
	}

	srcMACs := make([]string, len(vm.NICs))
	for i, nic := range vm.NICs {
		srcMACs[i] = nic.MAC
	}
	macRemap, err := planbase.MacRemapForPlan(r.Plan, r.Destination.Inventory, planbase.FirstNonEmpty(vm.UUID, vm.ID), vm.ID, srcMACs)
	if err != nil {
		return err
	}

	for i, nic := range vm.NICs {
		pair, allocated := planbase.AllocateNetwork(pool, pairsBySource[nicKeys[i]])
		var mapped *api.NetworkPair
		if allocated {
			mapped = &pair
		}

		// Skip if no valid mapping found or the destination type is Ignored
		if mapped == nil || mapped.Destination.Type == Ignored {
			continue
		}

		networkName := fmt.Sprintf("net-%d", numNetworks)
		numNetworks++

		kNetwork := cnv.Network{Name: networkName}
		kInterface := cnv.Interface{
			Name: networkName,
		}
		if r.Plan.Spec.RegenerateNicMacAddress {
			kInterface.MacAddress = planbase.RemappedMAC(nic.MAC, macRemap)
		} else if !hasUDN || settings.Settings.UdnSupportsMac {
			kInterface.MacAddress = nic.MAC
		}

		switch mapped.Destination.Type {
		case Multus:
			networkName := planbase.QualifiedMultusNetworkName(mapped.Destination.Namespace, mapped.Destination.Name, r.Plan.Spec.TargetNamespace)
			kNetwork.Multus = &cnv.MultusNetwork{
				NetworkName: networkName,
			}
			kInterface.Bridge = &cnv.InterfaceBridge{}
		case Pod:
			fallthrough
		default:
			kNetwork.Pod = &cnv.PodNetwork{}
			if hasUDN {
				kInterface.Binding = &cnv.PluginBinding{
					Name: planbase.UdnL2bridge,
				}
				if r.Plan.Spec.PreserveStaticIPs {
					ips := r.findInterfaceIps(vm, nic)
					if len(ips) > 0 {
						staticIpInterfaces[networkName] = ips
					}
				}
			} else {
				kInterface.Masquerade = &cnv.InterfaceMasquerade{}
			}
		}

		kNetworks = append(kNetworks, kNetwork)
		kInterfaces = append(kInterfaces, kInterface)
	}

	object.Template.Spec.Networks = kNetworks
	object.Template.Spec.Domain.Devices.Interfaces = kInterfaces

	if settings.Settings.StaticUdnIpAddresses && hasUDN && r.Plan.Spec.PreserveStaticIPs && len(staticIpInterfaces) > 0 {
		var staticIpInterfacesAnnotation []byte
		staticIpInterfacesAnnotation, err = json.Marshal(staticIpInterfaces)
		if err != nil {
			return err
		}
		if object.Template.ObjectMeta.Annotations == nil {
			object.Template.ObjectMeta.Annotations = make(map[string]string)
		}
		object.Template.ObjectMeta.Annotations[planbase.AnnStaticUdnIp] = string(staticIpInterfacesAnnotation)
	}
	return nil
}

func (r *Builder) buildNICResolver(nics []hyperv.NIC) ([]string, map[string][]api.NetworkPair, error) {
	networkCount := nicNetworkCount(nics)

	pairsBySource := map[string][]api.NetworkPair{}
	vlanQualifiedNetworks := map[string]bool{}
	if r.Map.Network != nil {
		for _, pair := range r.Map.Network.Spec.Map {
			network := &model.Network{}
			if err := r.Source.Inventory.Find(network, pair.Source.Ref); err != nil {
				return nil, nil, liberr.Wrap(err, "buildNICResolver, source", pair.Source.String())
			}
			key := buildPairKey(network.ID, pair.Source.Vlan, networkCount)
			pairsBySource[key] = append(pairsBySource[key], pair)
			if pair.Source.Vlan != "" {
				vlanQualifiedNetworks[network.ID] = true
			}
		}
	}

	return buildNICKeys(nics, networkCount, vlanQualifiedNetworks), pairsBySource, nil
}

// nicNetworkCount returns a map of network ID → number of NICs attached to it.
func nicNetworkCount(nics []hyperv.NIC) map[string]int {
	count := map[string]int{}
	for _, nic := range nics {
		count[nic.Network.ID]++
	}
	return count
}

// buildNICKeys produces a lookup key per NIC. VLAN suffixes are only appended
// when the NetworkMap has VLAN-qualified entries for that network. This ensures
// backward compatibility: if the map uses plain network IDs (no Vlan field),
// NIC keys remain plain too, preserving the old 1:1 fallback behavior.
func buildNICKeys(nics []hyperv.NIC, networkCount map[string]int, vlanQualifiedNetworks map[string]bool) []string {
	keys := make([]string, len(nics))
	for i, nic := range nics {
		if networkCount[nic.Network.ID] > 1 && nic.VlanId > 0 && vlanQualifiedNetworks[nic.Network.ID] {
			keys[i] = nic.Network.ID + "/" + strconv.Itoa(nic.VlanId)
		} else {
			keys[i] = nic.Network.ID
		}
	}
	return keys
}

// buildPairKey constructs the lookup key for a network map pair entry.
// The VLAN suffix is only added when the network has multiple NICs attached.
func buildPairKey(networkID, vlan string, networkCount map[string]int) string {
	if vlan != "" && networkCount[networkID] > 1 {
		return networkID + "/" + vlan
	}
	return networkID
}

func (r *Builder) mapCPU(vmRef ref.Ref, vm *model.VM, object *cnv.VirtualMachineSpec, usesInstanceType bool) {
	if usesInstanceType {
		return
	}
	object.Template.Spec.Domain.CPU = &cnv.CPU{
		Sockets: 1,
		Cores:   uint32(vm.CpuCount),
		Threads: 1,
	}
	if enableNestedVirt := r.NestedVirtualizationSetting(vmRef, false); enableNestedVirt != nil {
		policy := "optional"
		if !*enableNestedVirt {
			policy = "disable"
		}
		object.Template.Spec.Domain.CPU.Features = append(object.Template.Spec.Domain.CPU.Features,
			cnv.CPUFeature{Name: "vmx", Policy: policy},
			cnv.CPUFeature{Name: "svm", Policy: policy},
		)
	}
}

func (r *Builder) mapMemory(vm *model.VM, object *cnv.VirtualMachineSpec, usesInstanceType bool) {
	if usesInstanceType {
		return
	}
	memory := resource.NewQuantity(int64(vm.MemoryMB)*1024*1024, resource.BinarySI)
	object.Template.Spec.Domain.Memory = &cnv.Memory{Guest: memory}
}

func (r *Builder) DataVolumes(vmRef ref.Ref, secret *core.Secret, configMap *core.ConfigMap, dvTemplate *cdi.DataVolume, vddkConfigMap *core.ConfigMap) (dvs []cdi.DataVolume, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}

	for i, disk := range vm.Disks {
		dv, dvErr := r.mapDataVolume(vm, disk, i, dvTemplate)
		if dvErr != nil {
			err = dvErr
			return
		}
		dvs = append(dvs, *dv)
	}
	return
}

func (r *Builder) mapDataVolume(vm *model.VM, disk hyperv.Disk, diskIndex int, dvTemplate *cdi.DataVolume) (*cdi.DataVolume, error) {
	storageClass := r.getStorageClass()
	dvSource := cdi.DataVolumeSource{
		Blank: &cdi.DataVolumeBlankImage{},
	}
	storageSpec := &cdi.StorageSpec{
		Resources: core.VolumeResourceRequirements{
			Requests: core.ResourceList{
				core.ResourceStorage: *resource.NewQuantity(disk.Capacity, resource.BinarySI),
			},
		},
		StorageClassName: &storageClass,
	}
	if r.Plan.Spec.PreCopySourceDisks || r.Plan.IsWarm() {
		blockMode := core.PersistentVolumeBlock
		storageSpec.VolumeMode = &blockMode
	}
	dvSpec := cdi.DataVolumeSpec{
		Source:  &dvSource,
		Storage: storageSpec,
	}

	dv := dvTemplate.DeepCopy()
	dv.Spec = dvSpec
	if dv.Annotations == nil {
		dv.Annotations = make(map[string]string)
	}
	dv.Annotations[planbase.AnnDiskSource] = disk.ID
	// Without this the PVC sort in getPVCs sees -1 for every disk and
	// leaves the order to the API server, so /dev/blockN can be paired
	// with the wrong disk.
	dv.Annotations[planbase.AnnDiskIndex] = fmt.Sprintf("%d", diskIndex)

	targetVmName := planbase.ResolveTargetVmName(r.Plan, vm.ID, vm.Name)

	templateData := &api.PVCNameTemplateData{
		VmName:       vm.Name,
		TargetVmName: targetVmName,
		PlanName:     r.Plan.Name,
		DiskIndex:    diskIndex,
		VmId:         vm.ID,
		DiskId:       disk.ID,
	}
	pvcNameTemplate := planbase.GetPVCNameTemplate(r.Plan, vm.ID)
	if err := planbase.SetPVCNameOnObject(&dv.ObjectMeta, pvcNameTemplate, planbase.GetPVCNameTemplateUseGenerateName(r.Plan), templateData); err != nil {
		return nil, liberr.Wrap(err, "vm", vm.ID, "disk", disk.ID, "diskIndex", diskIndex)
	}
	return dv, nil
}

func (r *Builder) getStorageClass() string {
	if r.Map.Storage != nil {
		for _, pair := range r.Map.Storage.Spec.Map {
			return pair.Destination.StorageClass
		}
	}
	return ""
}

func (r *Builder) Tasks(vmRef ref.Ref) (tasks []*plan.Task, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}

	for _, disk := range vm.Disks {
		mB := disk.Capacity / 0x100000
		tasks = append(tasks, &plan.Task{
			Name: disk.ID,
			Progress: libitr.Progress{
				Total: mB,
			},
			Annotations: map[string]string{
				"unit": "MB",
			},
		})
	}
	return
}

func (r *Builder) TemplateLabels(vmRef ref.Ref) (labels map[string]string, err error) {
	// Prefer the OS detected by virt-v2v inspection (set during conversion).
	var os string
	for _, vmConf := range r.Migration.Status.VMs {
		if vmConf.ID == vmRef.ID {
			os = mapOperatingSystemToTemplate(vmConf.OperatingSystem)
			break
		}
	}

	// Fall back to inventory GuestOS from KVP Exchange (only available when
	// the VM was running with Integration Services).
	if os == "" {
		vm := &model.VM{}
		err = r.Source.Inventory.Find(vm, vmRef)
		if err != nil {
			err = liberr.Wrap(err, "vm", vmRef.String())
			return
		}
		if vm.GuestOS != "" {
			os = mapHypervGuestOS(vm.GuestOS)
		}
	}

	if os == "" {
		err = liberr.New("guest OS not detected, cannot determine template")
		return
	}

	labels = make(map[string]string)
	labels[fmt.Sprintf(templateOSLabel, os)] = "true"
	labels[templateWorkloadLabel] = "true"
	labels[templateFlavorLabel] = "true"

	return
}

func mapOperatingSystemToTemplate(operatingSystem string) string {
	if operatingSystem == "" {
		return ""
	}
	os := strings.ToLower(operatingSystem)
	switch {
	// Windows Server
	case strings.Contains(os, "2022srvnext"):
		return "win2k25"
	case strings.Contains(os, "2019srvnext"):
		return "win2k22"
	case strings.Contains(os, "2019"):
		return "win2k19"
	case strings.Contains(os, "windows9server"):
		return "win2k16"
	case strings.Contains(os, "windows8server"):
		return "win2k12r2"
	case strings.Contains(os, "windows7server"):
		return "win2k8r2"
	// Windows desktop
	case strings.Contains(os, "windows12"):
		return "win11"
	case strings.Contains(os, "windows11"):
		return "win11"
	case strings.Contains(os, "windows9") || strings.Contains(os, "windows10"):
		return "win10"
	case strings.Contains(os, "windows"):
		return "win10"
	// Linux distributions
	case strings.Contains(os, "rhel10"):
		return "rhel10.0"
	case strings.Contains(os, "rhel9"):
		return "rhel9.4"
	case strings.Contains(os, "rhel8"):
		return defaultTemplateOS
	case strings.Contains(os, "rhel7"):
		return "rhel7.7"
	case strings.Contains(os, "centos9") || strings.Contains(os, "centosstream9"):
		return "centos-stream9"
	case strings.Contains(os, "centos8"):
		return "centos8"
	case strings.Contains(os, "centos"):
		return "centos7.0"
	case strings.Contains(os, "ubuntu"):
		return "ubuntu18.04"
	case strings.Contains(os, "debian"):
		return "debian10"
	case strings.Contains(os, "fedora"):
		return "fedora31"
	case strings.Contains(os, "sles") || strings.Contains(os, "suse") || strings.Contains(os, "opensuse"):
		return "opensuse15.0"
	case strings.Contains(os, "linux"):
		return defaultTemplateOS
	default:
		return ""
	}
}

func (r *Builder) ResolveDataVolumeIdentifier(dv *cdi.DataVolume) string {
	if dv.Annotations != nil {
		if id, ok := dv.Annotations[planbase.AnnDiskSource]; ok {
			return id
		}
	}
	return dv.Name
}

func (r *Builder) ResolvePersistentVolumeClaimIdentifier(pvc *core.PersistentVolumeClaim) string {
	if pvc.Annotations != nil {
		if id, ok := pvc.Annotations[planbase.AnnDiskSource]; ok {
			return id
		}
	}
	return pvc.Name
}

func (r *Builder) PodEnvironment(vmRef ref.Ref, sourceSecret *core.Secret) (env []core.EnvVar, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}

	var diskPaths []string
	for _, disk := range vm.Disks {
		if disk.SMBPath != "" {
			diskPaths = append(diskPaths, disk.SMBPath)
		}
	}

	env = append(env,
		core.EnvVar{Name: "V2V_vmName", Value: vm.Name},
		core.EnvVar{Name: "V2V_source", Value: "hyperv"},
		core.EnvVar{Name: "V2V_diskPath", Value: strings.Join(diskPaths, ",")},
	)

	nicKeys, pairsBySource, err := r.buildNICResolver(vm.NICs)
	if err != nil {
		return
	}
	macs := make([]string, len(vm.NICs))
	for i, nic := range vm.NICs {
		macs[i] = nic.MAC
	}
	nicRefs, err := planbase.NICRefsFromKeys(macs, nicKeys)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	modeByMAC := planbase.ResolveNICModes(nicRefs, pairsBySource, r.Plan.Spec.PreserveStaticIPs)
	// Honor resolved preserve modes. Fall back to the plan-level flag only when
	// matching produced no modes (empty map), so a dhcp/none override still wins.
	// DHCP is also mapped on Linux so virt-v2v can write udev naming rules.
	shouldPreserve := planbase.HasPreserveMode(modeByMAC) ||
		(r.Plan.Spec.PreserveStaticIPs && len(modeByMAC) == 0)
	if shouldPreserve || planbase.HasDHCPMode(modeByMAC) {
		macsToIps, mapErr := r.mapMacStaticIps(vm, modeByMAC)
		if mapErr != nil {
			err = mapErr
			return
		}
		if macsToIps != "" {
			if shouldPreserve {
				env = append(env, core.EnvVar{Name: "V2V_preserveStaticIPs", Value: "true"})
			}
			env = append(env, core.EnvVar{Name: "V2V_staticIPs", Value: macsToIps})
		}
		if shouldPreserve && hasMultipleStaticIPsPerNIC(vm, modeByMAC) {
			env = append(env, core.EnvVar{
				Name:  "V2V_multipleIPsPerNic",
				Value: "true",
			})
		}
	}
	if remap, remapErr := planbase.MacRemapForPlan(r.Plan, r.Destination.Inventory, planbase.FirstNonEmpty(vm.UUID, vm.ID), vm.ID, macs); remapErr != nil {
		err = remapErr
		return
	} else {
		env = planbase.AppendMacRemapEnv(env, remap)
	}

	if vm.Firmware == UEFI {
		env = append(env, core.EnvVar{Name: "V2V_firmware", Value: "uefi"})
	}

	// Only collect Pod-network MACs for masquerade interfaces on IPv6-enabled
	// clusters. UDN namespaces use l2bridge (not masquerade) and IPv4-only
	// clusters need no special Pod network config.
	if r.Destination.Client != nil {
		hasUDN := r.Plan.DestinationHasUdnNetwork(r.Destination)
		if !hasUDN {
			hasIPv6, detectErr := planbase.PodNetworkHasIPv6(context.TODO(), r.Destination.Client)
			if detectErr != nil {
				err = liberr.Wrap(detectErr, "podNetworkHasIPv6")
				return
			}
			if !hasIPv6 {
				return
			}
			podMacs := planbase.CollectPodNetworkMACs(nicKeys, pairsBySource, vm.NICs, func(nic hyperv.NIC) string {
				return nic.MAC
			})
			if len(podMacs) > 0 {
				env = append(env, core.EnvVar{
					Name:  "V2V_podNetworkIPv6MACs",
					Value: strings.Join(podMacs, ","),
				})
			}
		}
	}

	return
}

func hasMultipleStaticIPsPerNIC(vm *model.VM, modeByMAC map[string]string) bool {
	if !isWindows(vm) {
		return false
	}
	var manualMACs []string
	for _, gn := range vm.GuestNetworks {
		if mode, ok := modeByMAC[gn.MAC]; ok && mode != string(api.NetworkIPModePreserve) {
			continue
		}
		if gn.Origin == hyperv.OriginManual {
			manualMACs = append(manualMACs, gn.MAC)
		}
	}
	return planbase.HasMultipleIPsPerMAC(manualMACs)
}

func (r *Builder) mapMacStaticIps(vm *model.VM, modeByMAC map[string]string) (string, error) {
	isWin := isWindows(vm)
	networks := planbase.SortedIPv4First(vm.GuestNetworks, func(gn hyperv.GuestNetwork) string { return gn.IP })

	var configurations []string
	for _, gn := range networks {
		if mode, ok := modeByMAC[gn.MAC]; ok {
			// For Windows: skip DHCP (works natively)
			// For Linux: include DHCP (needed for udev rules)
			if mode != string(api.NetworkIPModePreserve) && (mode != string(api.NetworkIPModeDHCP) || isWin) {
				continue
			}
		}
		if !isWin || gn.Origin == hyperv.OriginManual {
			ip := net.ParseIP(gn.IP)
			if ip == nil {
				continue
			}
			if ip.IsLinkLocalUnicast() {
				continue
			}

			dnsString := strings.Join(gn.DNS, ",")
			configurationString := fmt.Sprintf("%s:ip:%s,%s,%d,%s",
				gn.MAC, gn.IP, gn.Gateway, gn.PrefixLength, dnsString)

			// if DNS is "", we get configurationString with trailing comma, use TrimSuffix to remove it.
			configurations = append(configurations, strings.TrimSuffix(configurationString, ","))
		}
	}
	return strings.Join(configurations, "_"), nil
}

func isWindows(vm *model.VM) bool {
	guestOS := strings.ToLower(vm.GuestOS)
	if strings.Contains(guestOS, "windows") {
		return true
	}
	// Fallback to name-based detection only if guestOS is empty/unknown
	if guestOS == "" {
		name := strings.ToLower(vm.Name)
		return strings.Contains(name, "win")
	}
	return false
}

func (r *Builder) LunPersistentVolumes(_ ref.Ref) (pvs []core.PersistentVolume, err error) {
	return
}

func (r *Builder) LunPersistentVolumeClaims(_ ref.Ref) (pvcs []core.PersistentVolumeClaim, err error) {
	return
}

func (r *Builder) SupportsVolumePopulators() bool {
	return false
}

func (r *Builder) PopulatorVolumes(_ ref.Ref, _ map[string]string, _ string) ([]*core.PersistentVolumeClaim, error) {
	return nil, planbase.VolumePopulatorNotSupportedError
}

func (r *Builder) PopulatorTransferredBytes(_ *core.PersistentVolumeClaim) (int64, error) {
	return 0, planbase.VolumePopulatorNotSupportedError
}

func (r *Builder) PopulatorOffloadInfo(_ *core.PersistentVolumeClaim) (map[string]string, error) {
	return map[string]string{}, nil
}

func (r *Builder) SetPopulatorDataSourceLabels(_ ref.Ref, _ []*core.PersistentVolumeClaim) error {
	return nil
}

func (r *Builder) GetPopulatorTaskName(_ *core.PersistentVolumeClaim) (string, error) {
	return "", nil
}

func (r *Builder) PreferenceName(_ ref.Ref, _ *core.ConfigMap) (string, error) {
	// HyperV doesn't have OS preference mapping configured
	// Users can manually specify instance types if needed
	return "", nil
}

func (r *Builder) ConfigMaps(_ ref.Ref) (list []core.ConfigMap, err error) {
	return nil, nil
}

func (r *Builder) Secrets(_ ref.Ref) (list []core.Secret, err error) {
	return nil, nil
}

func (r *Builder) ConversionPodConfig(_ ref.Ref) (*planbase.ConversionPodConfigResult, error) {
	return &planbase.ConversionPodConfigResult{}, nil
}

func (r *Builder) NetAppShiftPVCs(vmRef ref.Ref, labels map[string]string) ([]core.PersistentVolumeClaim, error) {
	return nil, nil
}

func (r *Builder) CsiImportPVCs(_ ref.Ref, _ map[string]string) ([]core.PersistentVolumeClaim, error) {
	return nil, nil
}

func (r *Builder) AdoptDownloadCookieSecretOwner(_ *cdi.DataVolume) error {
	return nil
}

func (r *Builder) RefreshImportCredentials(_ *cdi.DataVolume) (bool, error) {
	return false, nil
}

func (r *Builder) RefreshPopulatorCredentials(_ *core.PersistentVolumeClaim) (bool, error) {
	return false, nil
}

func (r *Builder) SourceVMLabelsAndAnnotations(vmRef ref.Ref, tagMapping *api.TagMapping) (labels map[string]string, annotations map[string]string, sanitizationReport map[string]string, err error) {
	return
}

func (r *Builder) DomainXML(vmRef ref.Ref, pvcs []*core.PersistentVolumeClaim) (string, error) {
	return "", nil
}
