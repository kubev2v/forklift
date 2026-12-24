package vsphere

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"

	model "github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	libref "github.com/kubev2v/forklift/pkg/lib/ref"
	"github.com/vmware/govmomi/vim25/types"
)

// Bus types — re-exported from the model package for backward compatibility.
const (
	NVME = model.NVME
	USB  = model.USB
	SATA = model.SATA
	SCSI = model.SCSI
	IDE  = model.IDE
)

// CtkEnabledKey is the VMware ExtraConfig key for Changed Block Tracking (canonical form).
const CtkEnabledKey = "ctkEnabled"

// VMware persistent PCI slot number encoding (Broadcom KB 311606).
// The slot is a packed integer with bitmap FFF.BBBBB.DDDDD:
//
//	DDDDD  (bits 0-4)   device number on the secondary bus
//	BBBBB  (bits 5-9)   bridge index: 0 = primary bus, N = pciBridge[N-1]
//	FFF    (bits 10-12)  root-port function number within the bridge device
const (
	pciSlotMaskDevice  = 0x1F
	pciSlotShiftBridge = 5
	pciSlotMaskBridge  = 0x1F
	pciSlotShiftFunc   = 10
	pciSlotMaskFunc    = 0x7

	// pciBusBaseOffset is the first bus number available for pciBridge devices
	// in the VMware I440BX virtual chipset. Bus 0 is the root complex and bus 1
	// is always the AGP bridge at 00:01.0. All VMware hardware versions (vmx-04
	// through vmx-21, ESXi 2.x–8.x) use I440BX for both BIOS and EFI firmware.
	pciBusBaseOffset = 2

	// pciLegacyBridgeFunctions is the number of secondary buses consumed by a
	// legacy PCI-to-PCI bridge (pciBridge0). Unlike PCIe root ports that reserve
	// one bus per function, the legacy bridge provides a single shared secondary bus.
	pciLegacyBridgeFunctions = 1
)

// computePciAddress converts a VMware persistent PCI slot number to the
// guest-visible PCI address using the VM's pciBridge topology. Returns an
// empty string when the bridge topology is unavailable or the slot is zero.
func computePciAddress(slot int32, bridges []model.PciBridge) string {
	if slot <= 0 {
		return ""
	}
	dev := slot & pciSlotMaskDevice
	bridgeIdx := (slot >> pciSlotShiftBridge) & pciSlotMaskBridge
	bridgeFunc := (slot >> pciSlotShiftFunc) & pciSlotMaskFunc
	// Primary bus devices don't need bridge topology.
	if bridgeIdx == 0 {
		return fmt.Sprintf("0000:00:%02x.0", dev)
	}
	if len(bridges) == 0 {
		return ""
	}
	bridgeNum := int(bridgeIdx) - 1
	bus := int32(pciBusBaseOffset)
	for _, b := range bridges {
		if b.Number == bridgeNum {
			return fmt.Sprintf("0000:%02x:%02x.0", bus+bridgeFunc, dev)
		}
		bus += int32(b.Functions)
	}
	return ""
}

// Model adapter.
// Each adapter provides provider-specific management of a model.
type Adapter interface {
	// The adapter model.
	Model() model.Model
	// Apply the update to the model.
	Apply(types.ObjectUpdate)
}

// Base adapter.
type Base struct {
}

// Apply the update to the model `Base`.
func (b *Base) Apply(m *model.Base, u types.ObjectUpdate) {
	for _, p := range u.ChangeSet {
		switch p.Op {
		case Assign:
			switch p.Name {
			case fName:
				m.Name = b.Decoded(p.Val)
			case fParent:
				m.Parent = b.Ref(p.Val)
			}
		}
	}
}

// Build ref.
func (b *Base) Ref(in types.AnyType) (ref model.Ref) {
	if r, cast := in.(types.ManagedObjectReference); cast {
		ref.ID = r.Value
		switch r.Type {
		case Folder:
			ref.Kind = model.FolderKind
		case Datacenter:
			ref.Kind = model.DatacenterKind
		case Cluster,
			ComputeResource:
			ref.Kind = model.ClusterKind
		case Network,
			DVPortGroup,
			DVSwitch:
			ref.Kind = model.NetKind
		case Datastore:
			ref.Kind = model.DsKind
		case Host:
			ref.Kind = model.HostKind
		case ResourcePool, VirtualApp:
			ref.Kind = model.ResourcePoolKind
		case VirtualMachine:
			ref.Kind = model.VmKind
		default:
			ref.Kind = r.Type
		}
	}

	return
}

// Build a []Ref.
func (b *Base) RefList(in types.AnyType) (list []model.Ref) {
	if a, cast := in.(types.ArrayOfManagedObjectReference); cast {
		for _, r := range a.ManagedObjectReference {
			list = append(list, b.Ref(r))
		}
	}

	return
}

// URL decoded string.
// Some property values returned by the property
// collector are URL-encoded.
func (b *Base) Decoded(in types.AnyType) (s string) {
	var cast bool
	if s, cast = in.(string); cast {
		decoded, err := url.PathUnescape(s)
		if err == nil {
			s = decoded
		}
	}

	return
}

// Folder model adapter.
type FolderAdapter struct {
	Base
	// The adapter model.
	model model.Folder
}

// Apply the update to the model.
func (v *FolderAdapter) Apply(u types.ObjectUpdate) {
	v.Base.Apply(&v.model.Base, u)
	for _, p := range u.ChangeSet {
		switch p.Op {
		case Assign:
			switch p.Name {
			case fParent:
				ref := v.Ref(p.Val)
				switch ref.Kind {
				case model.DatacenterKind:
					v.model.Datacenter = ref.ID
				case model.FolderKind:
					v.model.Folder = ref.ID
				}
			case fChildEntity:
				v.model.Children = v.RefList(p.Val)
			}
		}
	}
}

// The new model.
func (v *FolderAdapter) Model() model.Model {
	return &v.model
}

// Datacenter model adapter.
type DatacenterAdapter struct {
	Base
	// The adapter model.
	model model.Datacenter
}

// The adapter model.
func (v *DatacenterAdapter) Model() model.Model {
	return &v.model
}

// Apply the update to the model.
func (v *DatacenterAdapter) Apply(u types.ObjectUpdate) {
	v.Base.Apply(&v.model.Base, u)
	for _, p := range u.ChangeSet {
		switch p.Op {
		case Assign:
			switch p.Name {
			case fVmFolder:
				v.model.Vms = v.Ref(p.Val)
			case fHostFolder:
				v.model.Clusters = v.Ref(p.Val)
			case fNetFolder:
				v.model.Networks = v.Ref(p.Val)
			case fDsFolder:
				v.model.Datastores = v.Ref(p.Val)
			}
		}
	}
}

// Cluster model adapter.
type ClusterAdapter struct {
	Base
	// The adapter model.
	model model.Cluster
}

// The adapter model.
func (v *ClusterAdapter) Model() model.Model {
	return &v.model
}

func (v *ClusterAdapter) Apply(u types.ObjectUpdate) {
	v.Base.Apply(&v.model.Base, u)
	for _, p := range u.ChangeSet {
		switch p.Op {
		case Assign:
			switch p.Name {
			case fParent:
				v.model.Folder = v.Ref(p.Val).ID
			case fHost:
				v.model.Hosts = v.RefList(p.Val)
			case fNetwork:
				v.model.Networks = v.RefList(p.Val)
			case fDatastore:
				v.model.Datastores = v.RefList(p.Val)
			case fDasEnabled:
				if b, cast := p.Val.(bool); cast {
					v.model.DasEnabled = b
				}
			case fDasVmCfg:
				refList := []model.Ref{}
				if list, cast := p.Val.([]types.ClusterDasVmConfigInfo); cast {
					for _, val := range list {
						refList = append(refList, v.Ref(val.Key))
					}
				}
				v.model.DasVms = refList
			case fDrsEnabled:
				if b, cast := p.Val.(bool); cast {
					v.model.DrsEnabled = b
				}
			case fDrsVmCfg:
				refList := []model.Ref{}
				if list, cast := p.Val.([]types.ClusterDrsVmConfigInfo); cast {
					for _, val := range list {
						refList = append(refList, v.Ref(val.Key))
					}
				}
				v.model.DrsVms = refList
			case fDrsVmBehavior:
				if b, cast := p.Val.(types.DrsBehavior); cast {
					v.model.DrsBehavior = string(b)
				}
			}
		}
	}
}

// formatWorldWideName renders a vSphere WWN as a zero-padded hexadecimal identifier.
func formatWorldWideName(value int64) string {
	if value == 0 {
		return ""
	}
	return fmt.Sprintf("%016x", uint64(value))
}

// Host model adapter.
type HostAdapter struct {
	Base
	// The adapter model.
	model model.Host
}

// The adapter model.
func (v *HostAdapter) Model() model.Model {
	return &v.model
}

func (v *HostAdapter) Apply(u types.ObjectUpdate) {
	v.Base.Apply(&v.model.Base, u)
	for _, p := range u.ChangeSet {
		v.applyStorageProperty(p)
		switch p.Op {
		case Assign:
			switch p.Name {
			case fParent:
				v.model.Cluster = v.Ref(p.Val).ID
			case fOverallStatus:
				if s, cast := p.Val.(types.ManagedEntityStatus); cast {
					v.model.Status = string(s)
				}
			case fInMaintMode:
				if b, cast := p.Val.(bool); cast {
					v.model.InMaintenanceMode = b
				}
			case fMgtServerIp:
				if s, cast := p.Val.(string); cast {
					v.model.ManagementServerIp = s
				}
			case fThumbprint:
				if s, cast := p.Val.(string); cast {
					v.model.Thumbprint = s
				}
			case fTimezone:
				if s, cast := p.Val.(string); cast {
					v.model.Timezone = s
				}
			case fCpuSockets:
				if b, cast := p.Val.(int16); cast {
					v.model.CpuSockets = b
				}
			case fCpuCores:
				if b, cast := p.Val.(int16); cast {
					v.model.CpuCores = b
				}
			case fHostCpuModel:
				if value, ok := p.Val.(string); ok {
					v.model.CpuModel = strings.TrimSpace(value)
				}
			case fHostSystemInfo:
				var info *types.HostSystemInfo
				switch value := p.Val.(type) {
				case types.HostSystemInfo:
					info = &value
				case *types.HostSystemInfo:
					info = value
				}
				v.model.SerialNumber = ""
				v.model.ServiceTag = ""
				if info != nil {
					v.model.SerialNumber = strings.TrimSpace(info.SerialNumber)
					for _, identifier := range info.OtherIdentifyingInfo {
						if identifier.IdentifierType == nil || identifier.IdentifierType.GetElementDescription() == nil {
							continue
						}
						switch identifier.IdentifierType.GetElementDescription().Key {
						case string(types.HostSystemIdentificationInfoIdentifierSerialNumberTag):
							if v.model.SerialNumber == "" {
								v.model.SerialNumber = strings.TrimSpace(identifier.IdentifierValue)
							}
						case string(types.HostSystemIdentificationInfoIdentifierServiceTag):
							if v.model.ServiceTag == "" {
								v.model.ServiceTag = strings.TrimSpace(identifier.IdentifierValue)
							}
						}
					}
				}
			case fHostMemorySize:
				if n, cast := p.Val.(int64); cast {
					v.model.MemoryBytes = n
				}
			case fProductName:
				if s, cast := p.Val.(string); cast {
					v.model.ProductName = s
				}
			case fProductVersion:
				if s, cast := p.Val.(string); cast {
					v.model.ProductVersion = s
				}
			case fNetwork:
				v.model.Networks = v.RefList(p.Val)
			case fDatastore:
				v.model.Datastores = v.RefList(p.Val)
			case fVSwitch:
				if array, cast := p.Val.(types.ArrayOfHostVirtualSwitch); cast {
					network := &v.model.Network
					network.Switches = nil
					for _, vSwitch := range array.HostVirtualSwitch {
						network.Switches = append(
							network.Switches,
							model.Switch{
								Key:        vSwitch.Key,
								Name:       vSwitch.Name,
								MTU:        vSwitch.Mtu,
								PortGroups: vSwitch.Portgroup,
								PNICs:      vSwitch.Pnic,
								Teaming:    hostTeamingPolicy(vSwitch.Spec.Policy),
							})
					}
				}
			case fPortGroup:
				if array, cast := p.Val.(types.ArrayOfHostPortGroup); cast {
					network := &v.model.Network
					network.PortGroups = nil
					for _, portGroup := range array.HostPortGroup {
						network.PortGroups = append(
							network.PortGroups,
							model.PortGroup{
								Key:     portGroup.Key,
								Name:    portGroup.Spec.Name,
								Switch:  portGroup.Vswitch,
								VlanId:  portGroup.Spec.VlanId,
								Teaming: hostTeamingPolicy(&portGroup.Spec.Policy),
							})
					}
				}
			case fPNIC:
				if array, cast := p.Val.(types.ArrayOfPhysicalNic); cast {
					network := &v.model.Network
					network.PNICs = nil
					for _, nic := range array.PhysicalNic {
						linkSpeed := int32(0)
						if nic.LinkSpeed != nil {
							linkSpeed = nic.LinkSpeed.SpeedMb
						}
						network.PNICs = append(
							network.PNICs,
							model.PNIC{
								Key:       nic.Key,
								Device:    nic.Device,
								LinkSpeed: linkSpeed,
								Pci:       nic.Pci,
							})
					}
					sort.Slice(
						network.PNICs,
						func(i, j int) bool {
							return network.PNICs[i].LinkSpeed > network.PNICs[j].LinkSpeed
						})
				}
			case fVNIC:
				if array, cast := p.Val.(types.ArrayOfHostVirtualNic); cast {
					network := &v.model.Network
					network.VNICs = nil
					for _, nic := range array.HostVirtualNic {
						dGroup := func() (key string) {
							dp := nic.Spec.DistributedVirtualPort
							if dp != nil {
								key = dp.PortgroupKey
							}
							return
						}
						// Extract all IPv6 addresses
						var ipv6Addresses []string
						if nic.Spec.Ip.IpV6Config != nil {
							for _, ipv6 := range nic.Spec.Ip.IpV6Config.IpV6Address {
								ipv6Addresses = append(ipv6Addresses, ipv6.IpAddress)
							}
						}
						network.VNICs = append(
							network.VNICs,
							model.VNIC{
								Key:         nic.Key,
								Device:      nic.Device,
								PortGroup:   nic.Portgroup,
								DPortGroup:  dGroup(),
								IpAddress:   nic.Spec.Ip.IpAddress,
								IpV6Address: ipv6Addresses,
								SubnetMask:  nic.Spec.Ip.SubnetMask,
								MTU:         nic.Spec.Mtu,
							})
					}
					sort.Slice(
						network.VNICs,
						func(i, j int) bool {
							return network.VNICs[i].MTU > network.VNICs[j].MTU
						})
				}
			case fVirtualNicManagerNet:
				if array, cast := p.Val.(types.ArrayOfVirtualNicManagerNetConfig); cast {
					v.model.ManagementIPs = nil
					for _, nc := range array.VirtualNicManagerNetConfig {
						if nc.NicType != string(types.HostVirtualNicManagerNicTypeManagement) {
							continue
						}
						for ix := range nc.CandidateVnic {
							for _, selectedVnicKey := range nc.SelectedVnic {
								if nc.CandidateVnic[ix].Key != selectedVnicKey {
									continue
								}
								if nc.CandidateVnic[ix].Spec.Ip.IpAddress != "" {
									v.model.ManagementIPs = append(v.model.ManagementIPs, nc.CandidateVnic[ix].Spec.Ip.IpAddress)
								}
							}
						}
					}
				}
			case fScsiLun:
				if array, cast := p.Val.(types.ArrayOfScsiLun); cast {
					v.model.HostScsiDisks = nil
					for _, iScsiLun := range array.ScsiLun {
						hostScsiDisk := model.HostScsiDisk{}
						if disk, ok := iScsiLun.(*types.HostScsiDisk); ok && disk != nil {
							hostScsiDisk.UUID = disk.Uuid
							hostScsiDisk.CanonicalName = disk.CanonicalName
							hostScsiDisk.Vendor = strings.TrimSpace(disk.Vendor)
							hostScsiDisk.Model = strings.TrimSpace(disk.Model)
							hostScsiDisk.Key = strings.TrimSpace(disk.Key)
							v.model.HostScsiDisks = append(v.model.HostScsiDisks, hostScsiDisk)
						}
					}
				}
			case fAdvancedOption:
				v.model.AdvancedOptions = v.Ref(p.Val)
			case fHostBusAdapter:
				if array, cast := p.Val.(types.ArrayOfHostHostBusAdapter); cast {
					v.model.HbaDiskInfo = nil
					for _, hba := range array.HostHostBusAdapter {
						name := storageTypeName(hba)
						if name == "" {
							continue
						}
						hbaDiskInfo := model.HbaDiskInfo{Type: name}
						protocolType := model.ProtocolUnknown
						switch hba.(type) {
						case *types.HostFibreChannelHba:
							protocolType = model.ProtocolFibreChannel
						case *types.HostFibreChannelOverEthernetHba:
							protocolType = model.ProtocolFCoE
						case *types.HostInternetScsiHba:
							protocolType = model.ProtocolISCSI
						case *types.HostParallelScsiHba:
							protocolType = model.ProtocolSCSI
						case *types.HostSerialAttachedHba:
							protocolType = model.ProtocolSAS
						case *types.HostPcieHba:
							protocolType = model.ProtocolPCIe
						case *types.HostRdmaHba:
							protocolType = model.ProtocolRDMA
						case *types.HostTcpHba:
							protocolType = model.ProtocolTCP
						}
						hostHba := hba.GetHostHostBusAdapter()
						hbaDiskInfo.Pci = hostHba.Pci
						hbaDiskInfo.Device = hostHba.Device
						hbaDiskInfo.Model = hostHba.Model
						hbaDiskInfo.Driver = hostHba.Driver
						hbaDiskInfo.Key = hostHba.Key
						hbaDiskInfo.Protocol = string(protocolType)
						switch adapter := hba.(type) {
						case *types.HostFibreChannelHba:
							hbaDiskInfo.SpeedBitsPerSecond = &adapter.Speed
							hbaDiskInfo.NodeWorldWideName = formatWorldWideName(adapter.NodeWorldWideName)
							hbaDiskInfo.PortWorldWideName = formatWorldWideName(adapter.PortWorldWideName)
						case *types.HostFibreChannelOverEthernetHba:
							hbaDiskInfo.SpeedBitsPerSecond = &adapter.Speed
							hbaDiskInfo.NodeWorldWideName = formatWorldWideName(adapter.NodeWorldWideName)
							hbaDiskInfo.PortWorldWideName = formatWorldWideName(adapter.PortWorldWideName)
						}
						v.model.HbaDiskInfo = append(v.model.HbaDiskInfo, hbaDiskInfo)
					}
				}
			case fScsiTopology:
				if array, cast := p.Val.(types.ArrayOfHostScsiTopologyInterface); cast {
					v.model.HostScsiTopology = nil
					for _, scsiTopologyInterface := range array.HostScsiTopologyInterface {
						hostScsiTopology := model.HostScsiTopology{
							HbaKey: scsiTopologyInterface.Adapter,
						}
						for _, scsiTopologyTarget := range scsiTopologyInterface.Target {
							for _, lun := range scsiTopologyTarget.Lun {
								if lun.ScsiLun != "" {
									hostScsiTopology.ScsiDiskKeys = append(hostScsiTopology.ScsiDiskKeys, lun.ScsiLun)
								}
							}
						}
						v.model.HostScsiTopology = append(v.model.HostScsiTopology, hostScsiTopology)
					}
				}
			case fmodel:
				if b, cast := p.Val.(string); cast {
					v.model.Model = b
				}
			case fvendor:
				if b, cast := p.Val.(string); cast {
					v.model.Vendor = b
				}
			case fVMotionSupported:
				if b, cast := p.Val.(bool); cast {
					v.model.VMotionSupported = b
				}
			case fStorageVMotionSupported:
				if b, cast := p.Val.(bool); cast {
					v.model.StorageVMotionSupported = b
				}
			}
		case types.PropertyChangeOpRemove, types.PropertyChangeOpIndirectRemove:
			switch p.Name {
			case fVSwitch:
				v.model.Network.Switches = nil
			case fPortGroup:
				v.model.Network.PortGroups = nil
			case fPNIC:
				v.model.Network.PNICs = nil
			case fHostCpuModel:
				v.model.CpuModel = ""
			case fHostSystemInfo:
				v.model.SerialNumber = ""
				v.model.ServiceTag = ""
			}
		}
	}
	v.updatePciHardware()
}

// storageTypeName also rejects typed nil source objects before dereferencing
// govmomi's polymorphic HBA, policy and transport interfaces.
func storageTypeName(value any) string {
	if value == nil {
		return ""
	}
	v := reflect.ValueOf(value)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return ""
		}
		v = v.Elem()
	}
	return v.Type().Name()
}

// Collector.filter disables partial updates, so collection changes arrive as
// assignments of the requested property, not element-level Add operations.
func (v *HostAdapter) applyStorageProperty(p types.PropertyChange) {
	remove := p.Op == types.PropertyChangeOpRemove || p.Op == types.PropertyChangeOpIndirectRemove
	if !remove && p.Op != types.PropertyChangeOpAssign {
		return
	}
	switch p.Name {
	case fPciDevice:
		if remove || p.Val == nil {
			v.model.PciDevices = nil
			return
		}
		if array, ok := p.Val.(types.ArrayOfHostPciDevice); ok {
			v.model.PciDevices = nil
			for _, pci := range array.HostPciDevice {
				v.model.PciDevices = append(v.model.PciDevices, model.HostPciDevice{
					ID:         pci.Id,
					VendorName: strings.TrimSpace(pci.VendorName),
					DeviceName: strings.TrimSpace(pci.DeviceName),
				})
			}
		}
	case fMultipathInfo:
		if remove || p.Val == nil {
			v.model.HostMultipathInfo = nil
			return
		}
		switch info := p.Val.(type) {
		case types.HostMultipathInfo:
			v.model.HostMultipathInfo = storageMultipath(&info)
		case *types.HostMultipathInfo:
			v.model.HostMultipathInfo = storageMultipath(info)
		}
	case fNvmeTopology:
		if remove || p.Val == nil {
			v.model.HostNvmeTopology = nil
			return
		}
		if array, ok := p.Val.(types.ArrayOfHostNvmeTopologyInterface); ok {
			v.model.HostNvmeTopology = storageNvme(array.HostNvmeTopologyInterface)
		}
	case fHostBusAdapter:
		if remove || p.Val == nil {
			v.model.HbaDiskInfo = nil
		}
	case fScsiLun:
		if remove || p.Val == nil {
			v.model.HostScsiDisks = nil
		}
	case fScsiTopology:
		if remove || p.Val == nil {
			v.model.HostScsiTopology = nil
		}
	}
}

// PCI IDs are joined exactly within the owning host. Ambiguous duplicate IDs
// remain unknown. Persisting the PCI inventory makes partial updates order-free.
func (v *HostAdapter) updatePciHardware() {
	devices := map[string]model.HostPciDevice{}
	for _, pci := range v.model.PciDevices {
		if pci.ID == "" {
			continue
		}
		if _, exists := devices[pci.ID]; exists {
			devices[pci.ID] = model.HostPciDevice{}
		} else {
			devices[pci.ID] = pci
		}
	}
	for i := range v.model.HbaDiskInfo {
		v.model.HbaDiskInfo[i].Vendor = devices[v.model.HbaDiskInfo[i].Pci].VendorName
	}

	for i := range v.model.Network.PNICs {
		nic := &v.model.Network.PNICs[i]
		device := devices[nic.Pci]
		nic.Make = device.VendorName
		nic.Model = device.DeviceName
	}
}

func storageMultipath(info *types.HostMultipathInfo) (result []model.HostMultipathLun) {
	if info == nil {
		return
	}
	for _, lun := range info.Lun {
		out := model.HostMultipathLun{Key: lun.Key, ID: lun.Id, Lun: lun.Lun}
		if storageTypeName(lun.Policy) != "" {
			out.Policy = lun.Policy.GetHostMultipathInfoLogicalUnitPolicy().Policy
			if fixed, ok := lun.Policy.(*types.HostMultipathInfoFixedLogicalUnitPolicy); ok {
				out.PreferredPath = fixed.Prefer
			}
		}
		if lun.StorageArrayTypePolicy != nil {
			out.StorageArrayTypePolicy = lun.StorageArrayTypePolicy.Policy
		}
		for _, path := range lun.Path {
			out.Paths = append(out.Paths, model.HostMultipathPath{Key: path.Key, Name: path.Name, Adapter: path.Adapter, Lun: path.Lun, PathState: path.PathState, State: path.State, IsWorkingPath: path.IsWorkingPath, Transport: storageTarget(path.Transport)})
		}
		result = append(result, out)
	}
	return
}

func storageTarget(transport types.BaseHostTargetTransport) *model.HostStorageTarget {
	name := storageTypeName(transport)
	if name == "" {
		return nil
	}
	result := &model.HostStorageTarget{Type: name, Protocol: string(model.ProtocolUnknown)}
	switch t := transport.(type) {
	case *types.HostFibreChannelTargetTransport:
		result.Protocol = string(model.ProtocolFibreChannel)
		result.NodeWorldWideName = formatWorldWideName(t.NodeWorldWideName)
		result.PortWorldWideName = formatWorldWideName(t.PortWorldWideName)
	case *types.HostFibreChannelOverEthernetTargetTransport:
		result.Protocol = string(model.ProtocolFCoE)
		result.NodeWorldWideName = formatWorldWideName(t.NodeWorldWideName)
		result.PortWorldWideName = formatWorldWideName(t.PortWorldWideName)
		result.VnportMAC = t.VnportMac
		result.FcfMAC = t.FcfMac
		result.VLANID = &t.VlanId
	case *types.HostInternetScsiTargetTransport:
		result.Protocol = string(model.ProtocolISCSI)
		result.ISCSIName = t.IScsiName
		result.ISCSIAlias = t.IScsiAlias
		result.Addresses = append([]string(nil), t.Address...)
	case *types.HostParallelScsiTargetTransport:
		result.Protocol = string(model.ProtocolSCSI)
	case *types.HostSerialAttachedTargetTransport:
		result.Protocol = string(model.ProtocolSAS)
	}
	return result
}

func storageNvme(interfaces []types.HostNvmeTopologyInterface) (result []model.HostNvmeTopology) {
	for _, adapter := range interfaces {
		out := model.HostNvmeTopology{Key: adapter.Key, Adapter: adapter.Adapter}
		for _, controller := range adapter.ConnectedController {
			c := model.HostNvmeController{Key: controller.Key, ControllerNumber: controller.ControllerNumber, Subnqn: controller.Subnqn, Name: controller.Name, AssociatedAdapter: controller.AssociatedAdapter, TransportType: controller.TransportType, VendorID: controller.VendorId, Model: controller.Model, SerialNumber: controller.SerialNumber, FirmwareVersion: controller.FirmwareVersion}
			for _, ns := range controller.AttachedNamespace {
				c.AttachedNamespace = append(c.AttachedNamespace, model.HostNvmeNamespace{Key: ns.Key, Name: ns.Name, ID: ns.Id, BlockSize: ns.BlockSize, CapacityInBlocks: ns.CapacityInBlocks})
			}
			out.ConnectedController = append(out.ConnectedController, c)
		}
		result = append(result, out)
	}
	return
}

// Network model adapter.
type NetworkAdapter struct {
	Base
	// The adapter model.
	model model.Network
}

// The adapter model.
func (v *NetworkAdapter) Model() model.Model {
	return &v.model
}

// Apply the update to the model.
func (v *NetworkAdapter) Apply(u types.ObjectUpdate) {
	v.Base.Apply(&v.model.Base, u)
	for _, p := range u.ChangeSet {
		switch p.Op {
		case Assign:
			switch p.Name {
			case fTag:
				if s, cast := p.Val.(string); cast {
					v.model.Tag = s
				}
			case fKey:
				if s, cast := p.Val.(string); cast {
					v.model.Key = s
				}
			case fDVSwitch:
				v.model.DVSwitch = v.Ref(p.Val)
			case fSummary:
				if s, cast := p.Val.(types.OpaqueNetworkSummary); cast {
					v.model.Key = s.OpaqueNetworkId
				}
			case fDVSwitchVlan:
				v.model.Teaming = model.TeamingPolicy{}
				if portSettings, cast := p.Val.(types.VMwareDVSPortSetting); cast {
					v.model.Teaming = distributedTeamingPolicy(portSettings.UplinkTeamingPolicy)
					switch vlanIdSpec := portSettings.Vlan.(type) {
					case *types.VmwareDistributedVirtualSwitchVlanIdSpec:
						if int(vlanIdSpec.VlanId) > 0 {
							v.model.VlanId = strconv.Itoa(int(vlanIdSpec.VlanId))
						}
					case *types.VmwareDistributedVirtualSwitchTrunkVlanSpec:
						refList := []string{}
						for _, val := range vlanIdSpec.VlanId {
							refList = append(refList, fmt.Sprintf("%d-%d", val.Start, val.End))
						}
						v.model.VlanId = strings.Join(refList, ",")
					}
				}
			}
		case types.PropertyChangeOpRemove, types.PropertyChangeOpIndirectRemove:
			if p.Name == fDVSwitchVlan {
				v.model.Teaming = model.TeamingPolicy{}
			}
		}
	}
}

// DVSwitch model adapter.
type DVSwitchAdapter struct {
	Base
	// The adapter model.
	model model.Network
}

// The adapter model.
func (v *DVSwitchAdapter) Model() model.Model {
	return &v.model
}

// Apply the update to the model.
func (v *DVSwitchAdapter) Apply(u types.ObjectUpdate) {
	v.Base.Apply(&v.model.Base, u)
	for _, p := range u.ChangeSet {
		switch p.Op {
		case Assign:
			switch p.Name {
			case fDVSwitchHost:
				if array, cast := p.Val.(types.ArrayOfDistributedVirtualSwitchHostMember); cast {
					v.addHost(array)
				}
			case fDVSwitchConfig:
				v.model.MaxMTU = 0
				v.model.Teaming = model.TeamingPolicy{}
				v.model.LACP = nil
				if config, cast := p.Val.(types.VMwareDVSConfigInfo); cast {
					v.model.MaxMTU = config.MaxMtu
					settings, ok := config.DefaultPortConfig.(*types.VMwareDVSPortSetting)
					if ok && settings != nil {
						v.model.Teaming = distributedTeamingPolicy(settings.UplinkTeamingPolicy)
					}
					for _, group := range config.LacpGroupConfig {
						v.model.LACP = append(v.model.LACP, model.LACPGroup{
							Name:                 group.Name,
							Mode:                 group.Mode,
							LoadBalanceAlgorithm: group.LoadbalanceAlgorithm,
						})
					}
				}
			}
		case types.PropertyChangeOpRemove, types.PropertyChangeOpIndirectRemove:
			switch p.Name {
			case fDVSwitchConfig:
				v.model.MaxMTU = 0
				v.model.Teaming = model.TeamingPolicy{}
				v.model.LACP = nil
			case fDVSwitchHost:
				v.model.Host = nil
			}
		}
	}
}

// Add hosts.
func (v *DVSwitchAdapter) addHost(array types.ArrayOfDistributedVirtualSwitchHostMember) {
	list := []model.DVSHost{}
	for _, member := range array.DistributedVirtualSwitchHostMember {
		hostRef := v.Ref(*member.Config.Host)
		if backing, cast := member.Config.Backing.(*types.DistributedVirtualSwitchHostMemberPnicBacking); cast {
			names := []string{}
			links := []model.PNICLink{}
			for _, pn := range backing.PnicSpec {
				names = append(names, pn.PnicDevice)
				links = append(links, model.PNICLink{
					Device:             pn.PnicDevice,
					UplinkPortKey:      pn.UplinkPortKey,
					UplinkPortGroupKey: pn.UplinkPortgroupKey,
				})
			}
			list = append(list,
				model.DVSHost{
					Host:      hostRef,
					PNIC:      names,
					PNICLinks: links,
				})
		}
	}

	v.model.Host = list
}

// Datastore model adapter.
type DatastoreAdapter struct {
	Base
	// The adapter model.
	model model.Datastore
}

// The adapter model.
func (v *DatastoreAdapter) Model() model.Model {
	return &v.model
}

// ResourcePool model adapter.
type ResourcePoolAdapter struct {
	Base
	model model.ResourcePool
}

func (v *ResourcePoolAdapter) Model() model.Model {
	return &v.model
}

func (v *ResourcePoolAdapter) Apply(u types.ObjectUpdate) {
	v.Base.Apply(&v.model.Base, u)
}

// Apply the update to the model.
func (v *DatastoreAdapter) Apply(u types.ObjectUpdate) {
	v.Base.Apply(&v.model.Base, u)
	for _, p := range u.ChangeSet {
		if p.Name == fVmfsExtent && (p.Op == types.PropertyChangeOpRemove || p.Op == types.PropertyChangeOpIndirectRemove) {
			v.model.StorageArrays = nil
			v.model.StorageContainerID = ""
		}
		switch p.Op {
		case Assign:
			switch p.Name {
			case fDsType:
				if s, cast := p.Val.(string); cast {
					v.model.Type = s
				}
			case fCapacity:
				if n, cast := p.Val.(int64); cast {
					v.model.Capacity = n
				}
			case fFreeSpace:
				if n, cast := p.Val.(int64); cast {
					v.model.Free = n
				}
			case fAccessible:
				if b, cast := p.Val.(bool); cast {
					v.model.Accessible = b
				}
			case fDsMaintMode:
				if s, cast := p.Val.(string); cast {
					v.model.MaintenanceMode = s
				}
			case fVmfsExtent:
				applyDatastoreInfoProperty(p.Val, &v.model)
			case fDsCapabilityStorageIORMSupported:
				if b, cast := p.Val.(bool); cast {
					v.model.StorageIORMSupported = b
				}
			case fIormConfiguration:
				switch val := p.Val.(type) {
				case types.StorageIORMInfo:
					applyIormConfiguration(&val, &v.model)
				case *types.StorageIORMInfo:
					if val != nil {
						applyIormConfiguration(val, &v.model)
					}
				}
			}
		}
	}
}

// applyDatastoreInfoProperty decodes the datastore "info" property, including
// VMFS, NAS, and vVOL filesystem metadata.
func applyDatastoreInfoProperty(val types.AnyType, ds *model.Datastore) {
	ds.StorageArrays = nil
	ds.StorageContainerID = ""
	if val == nil {
		return
	}
	switch t := val.(type) {
	case types.VmfsDatastoreInfo:
		backing := []string{}
		if t.Vmfs != nil {
			ds.FilesystemType = t.Vmfs.Type
			ds.FilesystemMajorVersion = t.Vmfs.MajorVersion
			for _, e := range t.Vmfs.Extent {
				backing = append(backing, e.DiskName)
			}
		}
		ds.BackingDevicesNames = backing
	case *types.VmfsDatastoreInfo:
		if t != nil {
			applyDatastoreInfoProperty(*t, ds)
		}
	case types.NasDatastoreInfo:
		applyNasDatastoreNfsInfo(t, ds)
	case *types.NasDatastoreInfo:
		if t != nil {
			applyNasDatastoreNfsInfo(*t, ds)
		}
	case types.VvolDatastoreInfo:
		clearVvolDatastoreInfo(ds)
		if t.VvolDS != nil {
			ds.StorageContainerID = t.VvolDS.ScId
			for _, array := range t.VvolDS.StorageArray {
				ds.StorageArrays = append(ds.StorageArrays, model.StorageArray{UUID: array.Uuid, Name: array.Name, VendorID: array.VendorId, ModelID: array.ModelId})
			}
			ds.FilesystemType = t.VvolDS.Type
			ds.ProtocolEndpointType = t.VvolDS.ProtocolEndpointType
			backing := []string{}
			seen := map[string]struct{}{}
			for _, hostPE := range t.VvolDS.HostPE {
				for _, endpoint := range hostPE.ProtocolEndpoint {
					deviceID := strings.TrimSpace(endpoint.DeviceId)
					if deviceID == "" {
						continue
					}
					if _, exists := seen[deviceID]; exists {
						continue
					}
					seen[deviceID] = struct{}{}
					backing = append(backing, deviceID)
				}
			}
			ds.BackingDevicesNames = backing
		}
	case *types.VvolDatastoreInfo:
		if t == nil {
			clearVvolDatastoreInfo(ds)
			return
		}
		applyDatastoreInfoProperty(*t, ds)
	}
}

func clearVvolDatastoreInfo(ds *model.Datastore) {
	ds.StorageArrays = nil
	ds.StorageContainerID = ""
	ds.FilesystemType = ""
	ds.FilesystemMajorVersion = 0
	ds.ProtocolEndpointType = ""
	ds.BackingDevicesNames = nil
}

func applyNasDatastoreNfsInfo(info types.NasDatastoreInfo, ds *model.Datastore) {
	if info.Nas == nil {
		return
	}
	ds.FilesystemType = info.Nas.Type
	ds.NasRemoteHost = info.Nas.RemoteHost
	ds.NasRemotePath = info.Nas.RemotePath
	ds.NasRemoteHostNames = append([]string(nil), info.Nas.RemoteHostNames...)
}

func applyIormConfiguration(info *types.StorageIORMInfo, ds *model.Datastore) {
	ds.IORMEnabled = info.Enabled
	// vSphere returns 0 when SIOC is disabled/unconfigured; downstream requires 5-100ms range, default 30ms
	threshold := info.CongestionThreshold
	if threshold < 5 {
		threshold = 30
	} else if threshold > 100 {
		threshold = 100
	}
	ds.IORMCongestionThreshold = threshold
	ds.IORMCongestionThresholdMode = model.IORMThresholdModeAutomatic
	if model.IORMThresholdMode(info.CongestionThresholdMode) == model.IORMThresholdModeManual {
		ds.IORMCongestionThresholdMode = model.IORMThresholdModeManual
	}
	// vSphere returns 0 when SIOC is disabled; valid range 50-100, default 90
	pct := info.PercentOfPeakThroughput
	if pct < 50 {
		pct = 90
	} else if pct > 100 {
		pct = 100
	}
	ds.IORMPercentOfPeakThroughput = pct
}

// VM model adapter.
type VmAdapter struct {
	Base
	// The adapter model.
	model model.VM
}

// The adapter model.
func (v *VmAdapter) Model() model.Model {
	return &v.model
}

// SortNICsByGuestNetworkOrder reorders vm.NICs to match the MAC address order of vm.GuestNetworks.
func SortNICsByGuestNetworkOrder(vm *model.VM) {
	// Create a map from MAC address to its first index in GuestNetworks
	macToDevice := make(map[string]int)
	for _, gn := range vm.GuestNetworks {
		if _, exists := macToDevice[gn.MAC]; !exists {
			macToDevice[gn.MAC], _ = strconv.Atoi(gn.Device)
		}
	}

	// Sort NICs based on the order in GuestNetworks
	sort.SliceStable(vm.NICs, func(i, j int) bool {
		iIdx, iOk := macToDevice[vm.NICs[i].MAC]
		jIdx, jOk := macToDevice[vm.NICs[j].MAC]

		switch {
		case iOk && jOk:
			return iIdx < jIdx
		case iOk:
			return true
		case jOk:
			return false
		default:
			// Fall back to NIC.Index if neither is in GuestNetworks
			return vm.NICs[i].Index < vm.NICs[j].Index
		}
	})
}

// vmCollected reports which aspects of the VM the current update collected;
// uncollected aspects keep their stored values.
type vmCollected struct {
	guest bool // guest data, reported by the guest tools only while they run
}

// collectedForVM reports which aspects of the VM the update collected.
// vCenter retains some tools-reported values (host name, guest id, guest
// disks) after the tools stop, so the collection signal is the tools
// running status — carried by the update, or the stored record when the
// update doesn't carry it.
func (v *VmAdapter) collectedForVM(u types.ObjectUpdate) vmCollected {
	status := v.model.ToolsRunningStatus
	for _, p := range u.ChangeSet {
		// A property collector assignment with no value carries no signal;
		// Sprint(nil) would close the gate with a bogus status.
		if p.Op == Assign && p.Name == fToolsRunningStatus && p.Val != nil {
			status = fmt.Sprint(p.Val)
		}
	}
	// No status signal anywhere means a fresh record: collected guest data
	// applies. A status reporting the tools stopped is what closes the gate.
	return vmCollected{guest: status == "" || toolsReporting(status)}
}

// toolsReporting reports whether the guest tools are reporting; the
// executing-scripts status covers the startup window during which the
// tools already report data.
func toolsReporting(status string) bool {
	return status == string(types.VirtualMachineToolsRunningStatusGuestToolsRunning) ||
		status == string(types.VirtualMachineToolsRunningStatusGuestToolsExecutingScripts)
}

// Apply the update to the model.
func (v *VmAdapter) Apply(u types.ObjectUpdate) {
	// ctkPerDisk map - CBT enabled disks, we need this here to update the model.Disks
	// which on initial state is ready only after the ctkPerDisk update
	ctkPerDisk := map[string]bool{}
	v.Base.Apply(&v.model.Base, u)
	// The stored record is the base; apply only what the update collected.
	c := v.collectedForVM(u)
	for _, p := range u.ChangeSet {
		switch p.Op {
		case Assign:
			switch p.Name {
			case fParent:
				v.model.Folder = v.Ref(p.Val).ID
			case fUUID:
				if s, cast := p.Val.(string); cast {
					v.model.UUID = s
				}
			case fInstanceUUID:
				if s, cast := p.Val.(string); cast {
					v.model.InstanceUUID = s
				}
			case fFirmware:
				if s, cast := p.Val.(string); cast {
					v.model.Firmware = s
				}
			case fAnnotation:
				if s, cast := p.Val.(string); cast {
					v.model.Annotation = s
				}
			case fPowerState:
				if s, cast := p.Val.(types.VirtualMachinePowerState); cast {
					v.model.PowerState = string(s)
				}
			case fConnectionState:
				if s, cast := p.Val.(types.VirtualMachineConnectionState); cast {
					v.model.ConnectionState = string(s)
				}
			case fIsTemplate:
				if b, cast := p.Val.(bool); cast {
					v.model.IsTemplate = b
				}
			case fSnapshot:
				if snapshot, cast := p.Val.(types.VirtualMachineSnapshotInfo); cast {
					ref := snapshot.CurrentSnapshot
					if ref != nil {
						v.model.Snapshot = v.Ref(*ref)
					}
				} else { //Also sync the snapshot status upon deletion
					v.model.Snapshot = model.Ref{}
				}
			case fChangeTracking:
				if b, cast := p.Val.(bool); cast {
					v.model.ChangeTrackingEnabled = b
				}
			case fCpuAffinity:
				if a, cast := p.Val.(types.VirtualMachineAffinityInfo); cast {
					v.model.CpuAffinity = a.AffinitySet
				}
			case fBootOptions:
				if a, cast := p.Val.(types.VirtualMachineBootOptions); cast {
					if a.EfiSecureBootEnabled != nil {
						v.model.SecureBoot = *a.EfiSecureBootEnabled
					}
				}
			case fCpuHotAddEnabled:
				if b, cast := p.Val.(bool); cast {
					v.model.CpuHotAddEnabled = b
				}
			case fCpuHotRemoveEnabled:
				if b, cast := p.Val.(bool); cast {
					v.model.CpuHotRemoveEnabled = b
				}
			case fMemoryHotAddEnabled:
				if b, cast := p.Val.(bool); cast {
					v.model.MemoryHotAddEnabled = b
				}
			case fNumCpu:
				if n, cast := p.Val.(int32); cast {
					v.model.CpuCount = n
				}
			case fNumCoresPerSocket:
				if n, cast := p.Val.(int32); cast {
					v.model.CoresPerSocket = n
				}
			case fMemorySize:
				if n, cast := p.Val.(int32); cast {
					v.model.MemoryMB = n
				}
			case fStorageUsed:
				if n, cast := p.Val.(int64); cast {
					v.model.StorageUsed = n
				}
			case fGuestName:
				if s, cast := p.Val.(string); cast {
					v.model.GuestName = s
				}
			case fGuestNameFromVmwareTools:
				if c.guest {
					if s, cast := p.Val.(string); cast {
						v.model.GuestNameFromVmwareTools = s
					}
				}
			case fHostName:
				if c.guest {
					if s, cast := p.Val.(string); cast {
						v.model.HostName = s
					}
				}
			case fToolsStatus:
				v.model.ToolsStatus = fmt.Sprint(p.Val)
			case fToolsRunningStatus:
				if p.Val != nil {
					v.model.ToolsRunningStatus = fmt.Sprint(p.Val)
				}
			case fToolsVersionStatus:
				v.model.ToolsVersionStatus = fmt.Sprint(p.Val)
			case fTpmPresent:
				if b, cast := p.Val.(bool); cast {
					v.model.TpmEnabled = b
				}
			case fGuestID:
				if c.guest {
					if s, cast := p.Val.(string); cast {
						v.model.GuestID = s
					}
				}
			case fBalloonedMemory:
				if n, cast := p.Val.(int32); cast {
					v.model.BalloonedMemory = n
				}
			case fRuntimeHost:
				v.model.Host = v.Ref(p.Val).ID
			case fVmIpAddress:
				if c.guest {
					if s, cast := p.Val.(string); cast {
						v.model.IpAddress = s
					}
				}
			case fFtInfo:
				if _, cast := p.Val.(types.FaultToleranceConfigInfo); cast {
					v.model.FaultToleranceEnabled = true
				}
			case fNetwork:
				v.model.Networks = v.RefList(p.Val)
			case fExtraConfig:
				if options, cast := p.Val.(types.ArrayOfOptionValue); cast {
					pciBridgeSlots := map[int]int32{}
					pciBridgeFuncs := map[int]int{}
					for _, val := range options.OptionValue {
						opt := val.GetOptionValue()

						if strings.HasPrefix(opt.Key, "pciBridge") {
							parsePciBridgeOption(opt.Key, opt.Value, pciBridgeSlots, pciBridgeFuncs)
							continue
						}

						if opt.Key == "numa.nodeAffinity" {
							if s, cast := opt.Value.(string); cast {
								v.model.NumaNodeAffinity = strings.Split(s, ",")
							}
						} else if strings.EqualFold(opt.Key, CtkEnabledKey) {
							if s, cast := opt.Value.(string); cast {
								boolVal, err := strconv.ParseBool(s)
								if err != nil {
									return
								}
								v.model.ChangeTrackingEnabled = boolVal
							}
						} else if opt.Key == "disk.EnableUUID" {
							if s, cast := opt.Value.(string); cast {
								boolVal, err := strconv.ParseBool(s)
								if err != nil {
									return
								}
								v.model.DiskEnableUuid = boolVal
							}
						} else if opt.Key == "guestinfo.appInfo" {
							if c.guest {
								if s, cast := opt.Value.(string); cast {
									v.model.GuestApps = parseGuestApps(s)
								}
							}
						} else if hasDiskPrefix(opt.Key) && strings.HasSuffix(strings.ToLower(opt.Key), "."+strings.ToLower(CtkEnabledKey)) {
							if s, cast := opt.Value.(string); cast {
								boolVal, err := strconv.ParseBool(s)
								if err != nil {
									return
								}
								if boolVal {
									// Normalize to lowercase so lookup in isCBTEnabledForDisks matches (disk.Bus is lowercase)
									deviceKey := strings.ToLower(strings.Split(opt.Key, ".")[0])
									ctkPerDisk[deviceKey] = true
								}
							}
						}
					}

					v.model.PciBridges = buildPciBridges(pciBridgeSlots, pciBridgeFuncs)
					refreshNICPciAddresses(&v.model)

					//In case of ExtraConfig update, on initial state model.Disks is not ready yet
					if len(v.model.Disks) > 0 {
						isCBTEnabledForDisks(ctkPerDisk, v.model.Disks)
					}
				}
			case fVAppProduct:
				// VMs without a vApp config report the property as unset,
				// in which case the previously collected products are cleared.
				products, cast := p.Val.(types.ArrayOfVAppProductInfo)
				if !cast {
					v.model.VAppProducts = nil
					break
				}
				vAppProducts := []model.VAppProduct{}
				for _, product := range products.VAppProductInfo {
					vAppProducts = append(
						vAppProducts,
						model.VAppProduct{
							Key:         product.Key,
							ClassId:     product.ClassId,
							InstanceId:  product.InstanceId,
							Name:        product.Name,
							Vendor:      product.Vendor,
							Version:     product.Version,
							FullVersion: product.FullVersion,
							VendorUrl:   product.VendorUrl,
							ProductUrl:  product.ProductUrl,
							AppUrl:      product.AppUrl,
						})
				}
				v.model.VAppProducts = vAppProducts
			case fNestedHVEnabled:
				if b, cast := p.Val.(bool); cast {
					v.model.NestedHVEnabled = b
				}
			case fGuestDisk:
				if c.guest {
					if disks, cast := p.Val.(types.ArrayOfGuestDiskInfo); cast {
						var diskMountPoints []model.DiskMountPoint
						for _, info := range disks.GuestDiskInfo {
							// Default to 0 so the policy can flag missing mappings
							guestDiskKey := int32(0)
							if len(info.Mappings) > 0 {
								// VMware guarantees at least one mapping when non-empty
								guestDiskKey = info.Mappings[0].Key
							}
							diskMountPoints = append(diskMountPoints, model.DiskMountPoint{
								DiskPath:       info.DiskPath,
								Capacity:       &info.Capacity,
								FreeSpace:      &info.FreeSpace,
								FilesystemType: info.FilesystemType,
								Key:            guestDiskKey,
							})
						}
						v.model.GuestDisks = diskMountPoints
						// Drive letters derive from guest disk info: a disk
						// without a mapping in the collected report is cleared.
						for i, disk := range v.model.Disks {
							winDriveLetter := ""
							if info := v.getDiskGuestInfo(disk.Key); info != nil {
								winDriveLetter = extractWindowsDriveLetter(info.DiskPath)
							}
							v.model.Disks[i].WinDriveLetter = winDriveLetter
						}
					}
				}
			case fGuestNet:
				if c.guest {
					if nics, cast := p.Val.(types.ArrayOfGuestNicInfo); cast {
						guestNetworksList := []model.GuestNetwork{}
						for index, info := range nics.GuestNicInfo {
							if info.IpConfig == nil {
								continue
							}
							for _, ip := range info.IpConfig.IpAddress {
								var dnsList []string
								if info.DnsConfig != nil {
									dnsList = info.DnsConfig.IpAddress
								}
								guestNetworksList = append(guestNetworksList, model.GuestNetwork{
									MAC:            strings.ToLower(info.MacAddress),
									IP:             ip.IpAddress,
									Origin:         ip.Origin,
									PrefixLength:   ip.PrefixLength,
									DNS:            dnsList,
									Device:         strconv.Itoa(index),
									DeviceConfigId: info.DeviceConfigId,
									Network:        info.Network,
								})
							}
						}
						v.model.GuestNetworks = guestNetworksList

						if len(v.model.NICs) > 0 {
							SortNICsByGuestNetworkOrder(&v.model)
						}
					}
				}
			case fGuestIpStack:
				if c.guest {
					if ipas, cast := p.Val.(types.ArrayOfGuestStackInfo); cast {
						guestIpStackList := []model.GuestIpStack{}
						for _, ipa := range ipas.GuestStackInfo {
							routes := ipa.IpRouteConfig.IpRoute
							for _, route := range routes {
								var dnsList []string
								if ipa.DnsConfig != nil {
									dnsList = ipa.DnsConfig.IpAddress
								}
								if len(route.Gateway.IpAddress) > 0 {
									guestIpStackList = append(guestIpStackList, model.GuestIpStack{
										Device:       route.Gateway.Device,
										Gateway:      route.Gateway.IpAddress,
										Network:      route.Network,
										PrefixLength: route.PrefixLength,
										DNS:          dnsList,
									})
								}
							}
						}
						v.model.GuestIpStacks = guestIpStackList
					}
				}
			case fDevices:
				if devArray, cast := p.Val.(types.ArrayOfVirtualDevice); cast {
					v.model.Devices = v.collectDevices(devArray)
					v.model.NICs = v.collectNICs(devArray)
					v.updateControllers(&devArray)
					v.updateDisks(&devArray)

					if len(ctkPerDisk) > 0 {
						isCBTEnabledForDisks(ctkPerDisk, v.model.Disks)
					}
					if len(v.model.GuestNetworks) > 0 {
						SortNICsByGuestNetworkOrder(&v.model)
					}
				}
			case fCustomValue:
				customValues := []model.CustomFieldValue{}
				switch cv := p.Val.(type) {
				case []types.BaseCustomFieldValue:
					for _, field := range cv {
						if strVal, ok := field.(*types.CustomFieldStringValue); ok {
							customValues = append(customValues, model.CustomFieldValue{
								Key:   strVal.Key,
								Value: strVal.Value,
							})
						}
					}
				case types.ArrayOfCustomFieldValue:
					for _, field := range cv.CustomFieldValue {
						if strVal, ok := field.(*types.CustomFieldStringValue); ok {
							customValues = append(customValues, model.CustomFieldValue{
								Key:   strVal.Key,
								Value: strVal.Value,
							})
						}
					}
				}
				v.model.CustomValues = customValues
			case fConsolidationNeeded:
				if b, cast := p.Val.(bool); cast {
					v.model.ConsolidationNeeded = b
				}
			}
		case types.PropertyChangeOpRemove:
			if p.Name == fAnnotation {
				v.model.Annotation = ""
			}
		}
	}
}

func hasDiskPrefix(key string) bool {
	keyLower := strings.ToLower(key)
	return strings.HasPrefix(keyLower, SCSI) ||
		strings.HasPrefix(keyLower, SATA) ||
		strings.HasPrefix(keyLower, IDE) ||
		strings.HasPrefix(keyLower, NVME)
}

// diskBusAddress returns the vSphere bus address for a disk (e.g. scsi0:0)
// using the controller's BusNumber, which can differ from the device Key.
func diskBusAddress(bus string, busNumber, unitNumber int32) string {
	if bus == "" {
		return ""
	}
	return strings.ToLower(fmt.Sprintf("%s%d:%d", bus, busNumber, unitNumber))
}

func withBusAddress(md model.Disk, busNumber int32) model.Disk {
	md.BusNumber = busNumber
	md.BusAddress = diskBusAddress(md.Bus, busNumber, md.UnitNumber)
	return md
}

func isCBTEnabledForDisks(ctkPerDisk map[string]bool, disks []model.Disk) {
	for i := range disks {
		disk := &disks[i]
		deviceKey := disk.BusAddress
		if deviceKey == "" {
			deviceKey = diskBusAddress(disk.Bus, disk.BusNumber, disk.UnitNumber)
		}

		if ctkPerDisk[deviceKey] {
			disk.ChangeTrackingEnabled = true
		} else {
			disk.ChangeTrackingEnabled = false
		}
	}
}

// extractWindowsDriveLetter extracts the drive letter from a Windows disk path.
// Returns the lowercase drive letter if the path is a Windows path (e.g., "C:\\"),
// otherwise returns an empty string.
func extractWindowsDriveLetter(diskPath string) string {
	// Check if this looks like a Windows drive letter (e.g., "C:\\")
	if len(diskPath) == 3 && diskPath[1] == ':' && (diskPath[2] == '\\' || diskPath[2] == '/') {
		// Extract the drive letter and convert to lowercase
		return strings.ToLower(string(diskPath[0]))
	}
	return ""
}

// parseGuestApps parses the guestinfo.appInfo JSON string
// and returns a list of GuestApp.
func parseGuestApps(s string) []model.GuestApp {
	var appInfo struct {
		Applications []struct {
			A string `json:"a"`
			V string `json:"v"`
		} `json:"applications"`
	}
	if err := json.Unmarshal([]byte(s), &appInfo); err != nil {
		return nil
	}
	apps := make([]model.GuestApp, 0, len(appInfo.Applications))
	for _, a := range appInfo.Applications {
		apps = append(apps, model.GuestApp{
			Name:    a.A,
			Version: a.V,
		})
	}
	return apps
}

// parsePciBridgeOption extracts pciBridge slot numbers and function counts
// from config.extraConfig entries like "pciBridge4.pciSlotNumber" and
// "pciBridge4.functions".
func parsePciBridgeOption(key string, value interface{}, slots map[int]int32, funcs map[int]int) {
	rest := strings.TrimPrefix(key, "pciBridge")
	dot := strings.IndexByte(rest, '.')
	if dot < 1 {
		return
	}
	bridgeNum, err := strconv.Atoi(rest[:dot])
	if err != nil {
		return
	}
	prop := rest[dot+1:]
	s, ok := value.(string)
	if !ok {
		return
	}
	switch prop {
	case "pciSlotNumber":
		if n, err := strconv.ParseInt(s, 10, 32); err == nil {
			slots[bridgeNum] = int32(n)
		}
	case "functions":
		if n, err := strconv.Atoi(s); err == nil {
			funcs[bridgeNum] = n
		}
	}
}

// buildPciBridges assembles PciBridge structs from the parsed extraConfig maps.
func buildPciBridges(slots map[int]int32, funcs map[int]int) []model.PciBridge {
	if len(slots) == 0 {
		return nil
	}
	bridges := make([]model.PciBridge, 0, len(slots))
	for num, slot := range slots {
		f := funcs[num]
		if f == 0 {
			f = pciLegacyBridgeFunctions
		}
		bridges = append(bridges, model.PciBridge{
			Number:     num,
			SlotNumber: slot,
			Functions:  f,
		})
	}
	sort.Slice(bridges, func(i, j int) bool {
		devI := bridges[i].SlotNumber & pciSlotMaskDevice
		devJ := bridges[j].SlotNumber & pciSlotMaskDevice
		return devI < devJ
	})
	return bridges
}

// refreshNICPciAddresses recomputes PciAddress on every NIC using the current
// Devices and PciBridges. Call after PciBridges changes to keep NICs in sync.
func refreshNICPciAddresses(m *model.VM) {
	slotByKey := make(map[int32]int32, len(m.Devices))
	for _, d := range m.Devices {
		slotByKey[d.Key] = d.PciSlotNumber
	}
	for i := range m.NICs {
		m.NICs[i].PciAddress = computePciAddress(slotByKey[m.NICs[i].DeviceKey], m.PciBridges)
	}
}

// pciSlotNumber extracts the PCI slot number from a virtual device's SlotInfo.
// Returns 0 if the device has no PCI slot assigned.
func pciSlotNumber(vd *types.VirtualDevice) int32 {
	if vd.SlotInfo == nil {
		return 0
	}
	if pciInfo, ok := vd.SlotInfo.(*types.VirtualDevicePciBusSlotInfo); ok {
		return pciInfo.PciSlotNumber
	}
	return 0
}

// isPassthroughOrController reports whether the device is a passthrough or
// controller type that is always tracked in the device inventory.
func isPassthroughOrController(dev types.BaseVirtualDevice) bool {
	switch dev.(type) {
	case *types.VirtualSriovEthernetCard,
		*types.VirtualPCIPassthrough,
		*types.VirtualSCSIPassthrough,
		*types.VirtualUSBController:
		return true
	}
	return false
}

// isConnectedNIC reports whether the device is a regular virtual ethernet card
// with a backing (i.e. connected to a network). SR-IOV NICs are excluded
// because they are passthrough devices that require matching physical hardware.
func isConnectedNIC(dev types.BaseVirtualDevice) bool {
	if _, sriov := dev.(*types.VirtualSriovEthernetCard); sriov {
		return false
	}
	ethCard, ok := dev.(types.BaseVirtualEthernetCard)
	return ok && ethCard.GetVirtualEthernetCard().Backing != nil
}

// collectDevices builds the list of tracked virtual devices (passthrough,
// controllers, and NICs with backing) from the VirtualDevice array.
func (v *VmAdapter) collectDevices(devArray types.ArrayOfVirtualDevice) []model.Device {
	var devList []model.Device
	for _, dev := range devArray.VirtualDevice {
		// Skip device types we don't track (e.g. disks, SCSI controllers).
		if !isPassthroughOrController(dev) && !isConnectedNIC(dev) {
			continue
		}

		vd := dev.GetVirtualDevice()
		devList = append(devList, model.Device{
			Kind:          libref.ToKind(dev),
			Key:           vd.Key,
			PciSlotNumber: pciSlotNumber(vd),
		})
	}
	return devList
}

// collectNICs builds the list of NICs with their network and PCI address info
// from the VirtualDevice array.
func (v *VmAdapter) collectNICs(devArray types.ArrayOfVirtualDevice) []model.NIC {
	var nicList []model.NIC
	for _, dev := range devArray.VirtualDevice {
		if !isConnectedNIC(dev) {
			continue
		}

		vd := dev.GetVirtualDevice()
		nic := dev.(types.BaseVirtualEthernetCard).GetVirtualEthernetCard()

		var network string
		switch backing := vd.Backing.(type) {
		case *types.VirtualEthernetCardNetworkBackingInfo:
			if backing.Network != nil {
				network = backing.Network.Value
			}
		case *types.VirtualEthernetCardDistributedVirtualPortBackingInfo:
			network = backing.Port.PortgroupKey
		case *types.VirtualEthernetCardOpaqueNetworkBackingInfo:
			network = backing.OpaqueNetworkId
		}

		var label string
		if vd.DeviceInfo != nil {
			label = vd.DeviceInfo.GetDescription().Label
		}

		var connected *bool
		startConnected := true
		if vd.Connectable != nil {
			connected = &vd.Connectable.Connected
			startConnected = vd.Connectable.StartConnected
		}

		nicList = append(nicList, model.NIC{
			MAC:            strings.ToLower(nic.MacAddress),
			Index:          len(nicList),
			DeviceKey:      nic.Key,
			PciAddress:     computePciAddress(pciSlotNumber(vd), v.model.PciBridges),
			Label:          label,
			Connected:      connected,
			StartConnected: startConnected,
			Network: model.Ref{
				Kind: model.NetKind,
				ID:   network,
			},
		})
	}
	return nicList
}

// Update virtual disk devices.
func (v *VmAdapter) updateControllers(devArray *types.ArrayOfVirtualDevice) {
	diskDevices := make(map[int32]bool)
	for _, dev := range devArray.VirtualDevice {
		if disk, ok := dev.(*types.VirtualDisk); ok {
			diskDevices[disk.Key] = true
		}
	}
	controllers := []model.Controller{}
	for _, dev := range devArray.VirtualDevice {
		var md model.Controller
		switch controller := dev.(type) {
		case *types.VirtualIDEController:
			md = model.Controller{
				Bus:       IDE,
				Disks:     controller.Device,
				Key:       controller.Key,
				BusNumber: controller.BusNumber,
			}
		case *types.VirtualBusLogicController:
			md = model.Controller{
				Type:       "VirtualBusLogicController",
				BusSharing: string(controller.SharedBus),
				Bus:        SCSI,
				Disks:      controller.Device,
				Key:        controller.Key,
				BusNumber:  controller.BusNumber,
			}
		case *types.VirtualLsiLogicController:
			md = model.Controller{
				Type:       "VirtualLsiLogicController",
				BusSharing: string(controller.SharedBus),
				Bus:        SCSI,
				Disks:      controller.Device,
				Key:        controller.Key,
				BusNumber:  controller.BusNumber,
			}
		case *types.VirtualLsiLogicSASController:
			md = model.Controller{
				Type:       "VirtualLsiLogicSASController",
				BusSharing: string(controller.SharedBus),
				Bus:        SCSI,
				Disks:      controller.Device,
				Key:        controller.Key,
				BusNumber:  controller.BusNumber,
			}
		case *types.ParaVirtualSCSIController:
			md = model.Controller{
				Type:       "ParaVirtualSCSIController",
				BusSharing: string(controller.SharedBus),
				Bus:        SCSI,
				Disks:      controller.Device,
				Key:        controller.Key,
				BusNumber:  controller.BusNumber,
			}
		case *types.VirtualAHCIController:
			md = model.Controller{
				Bus:       SATA,
				Disks:     controller.Device,
				Key:       controller.Key,
				BusNumber: controller.BusNumber,
			}
		case *types.VirtualUSBController:
			md = model.Controller{
				Bus:       USB,
				Disks:     controller.Device,
				Key:       controller.Key,
				BusNumber: controller.BusNumber,
			}
		case *types.VirtualNVMEController:
			md = model.Controller{
				Bus:       NVME,
				Disks:     controller.Device,
				Key:       controller.Key,
				BusNumber: controller.BusNumber,
			}
		default:
			continue
		}
		md.DiskKeys = make([]int32, 0)
		for _, key := range md.Disks {
			if diskDevices[key] {
				md.DiskKeys = append(md.DiskKeys, key)
			}
		}
		controllers = append(controllers, md)
	}
	v.model.Controllers = controllers
}

func (v *VmAdapter) getDiskController(key int32) *model.Controller {
	for _, controller := range v.model.Controllers {
		if controller.Key == key {
			return &controller
		}
	}
	return nil
}

// getDiskGuestInfo retrieves the guest disk information for a given device key.
func (v *VmAdapter) getDiskGuestInfo(deviceKey int32) *model.DiskMountPoint {
	for i := range v.model.GuestDisks {
		if v.model.GuestDisks[i].Key == deviceKey {
			return &v.model.GuestDisks[i]
		}
	}

	return nil
}

// Update virtual disk devices.
func (v *VmAdapter) updateDisks(devArray *types.ArrayOfVirtualDevice) {
	// Per-disk CBT and the drive letter come from other properties, not
	// devices: a device-only update keeps them, matched by device key
	// (stable while attached; a bus address is only an attachment slot).
	stored := make(map[int32]model.Disk, len(v.model.Disks))
	for _, d := range v.model.Disks {
		stored[d.Key] = d
	}
	disks := []model.Disk{}
	for _, dev := range devArray.VirtualDevice {
		switch dev.(type) {
		case *types.VirtualDisk:
			disk := dev.(*types.VirtualDisk)
			controller := v.getDiskController(disk.ControllerKey)
			guestDiskInfo := v.getDiskGuestInfo(disk.Key)

			// If controller is not nil, get the disk bus from the controller
			bus := ""
			busNumber := int32(0)
			if controller != nil {
				bus = controller.Bus
				busNumber = controller.BusNumber
			}

			// Try to extract the Windows drive letter from the guest disk info
			winDriveLetter := ""
			if guestDiskInfo != nil {
				winDriveLetter = extractWindowsDriveLetter(guestDiskInfo.DiskPath)
			}

			switch backing := disk.Backing.(type) {
			case *types.VirtualDiskFlatVer1BackingInfo:
				md := model.Disk{
					Key:            disk.Key,
					UnitNumber:     *disk.UnitNumber,
					ControllerKey:  disk.ControllerKey,
					File:           backing.FileName,
					Capacity:       disk.CapacityInBytes,
					Mode:           backing.DiskMode,
					Bus:            bus,
					WinDriveLetter: winDriveLetter,
				}
				if backing.Datastore != nil {
					datastoreId, _ := sanitize(backing.Datastore.Value)
					md.Datastore = model.Ref{
						Kind: model.DsKind,
						ID:   datastoreId,
					}
				}
				if backing.Parent != nil {
					md.ParentFile = backing.Parent.FileName
				}
				disks = append(disks, withBusAddress(md, busNumber))
			case *types.VirtualDiskFlatVer2BackingInfo:
				md := model.Disk{
					ThinProvisioned: backing.ThinProvisioned,
					EagerlyScrub:    backing.EagerlyScrub,
					Key:             disk.Key,
					UnitNumber:      *disk.UnitNumber,
					ControllerKey:   disk.ControllerKey,
					File:            backing.FileName,
					Capacity:        disk.CapacityInBytes,
					Shared:          backing.Sharing != "sharingNone" && backing.Sharing != "",
					Mode:            backing.DiskMode,
					Bus:             bus,
					Serial:          backing.Uuid,
					WinDriveLetter:  winDriveLetter,
					VVolID:          backing.BackingObjectId,
				}
				if backing.Parent != nil {
					md.ParentFile = backing.Parent.FileName
				}
				if backing.Datastore != nil {
					datastoreId, _ := sanitize(backing.Datastore.Value)
					md.Datastore = model.Ref{
						Kind: model.DsKind,
						ID:   datastoreId,
					}
				}
				disks = append(disks, withBusAddress(md, busNumber))
			case *types.VirtualDiskRawDiskMappingVer1BackingInfo:
				md := model.Disk{
					CompatibilityMode: backing.CompatibilityMode,
					BackingUUID:       backing.Uuid,
					Key:               disk.Key,
					UnitNumber:        *disk.UnitNumber,
					ControllerKey:     disk.ControllerKey,
					File:              backing.FileName,
					Capacity:          disk.CapacityInBytes,
					Shared:            backing.Sharing != "sharingNone" && backing.Sharing != "",
					Mode:              backing.DiskMode,
					RDM:               true,
					PhysicalMode:      backing.CompatibilityMode == string(types.VirtualDiskCompatibilityModePhysicalMode),
					Bus:               bus,
					Serial:            backing.Uuid,
					WinDriveLetter:    winDriveLetter,
					DeviceName:        backing.DeviceName,
					LunUuid:           backing.LunUuid,
				}
				if backing.Datastore != nil {
					datastoreId, _ := sanitize(backing.Datastore.Value)
					md.Datastore = model.Ref{
						Kind: model.DsKind,
						ID:   datastoreId,
					}
				}
				disks = append(disks, withBusAddress(md, busNumber))
			case *types.VirtualDiskRawDiskVer2BackingInfo:
				md := model.Disk{
					CompatibilityMode: string(types.VirtualDiskCompatibilityModePhysicalMode),
					BackingUUID:       backing.Uuid,
					Key:               disk.Key,
					UnitNumber:        *disk.UnitNumber,
					ControllerKey:     disk.ControllerKey,
					File:              backing.DescriptorFileName,
					Capacity:          disk.CapacityInBytes,
					Shared:            backing.Sharing != "sharingNone" && backing.Sharing != "",
					RDM:               true,
					// VirtualDiskRawDiskVer2BackingInfo represents direct pass-through
					// to a physical device without SCSI virtualization, so it is
					// always treated as physical mode.
					PhysicalMode:   true,
					Bus:            bus,
					WinDriveLetter: winDriveLetter,
					DeviceName:     backing.DeviceName,
				}
				disks = append(disks, withBusAddress(md, busNumber))
			}
		}
	}

	for i := range disks {
		if d, ok := stored[disks[i].Key]; ok {
			disks[i].ChangeTrackingEnabled = d.ChangeTrackingEnabled
			// Guest disk info is only reported while the VM runs: with
			// none for this disk, keep the stored drive letter.
			if v.getDiskGuestInfo(disks[i].Key) == nil {
				disks[i].WinDriveLetter = d.WinDriveLetter
			}
		}
	}

	v.model.Disks = disks
}

func hostTeamingPolicy(network *types.HostNetworkPolicy) *model.TeamingPolicy {
	if network == nil || network.NicTeaming == nil {
		return nil
	}
	policy := network.NicTeaming
	result := &model.TeamingPolicy{Policy: policy.Policy}
	if policy.NicOrder != nil {
		active := append([]string{}, policy.NicOrder.ActiveNic...)
		standby := append([]string{}, policy.NicOrder.StandbyNic...)
		result.ActiveUplinks = &active
		result.StandbyUplinks = &standby
	}
	return result
}

func distributedTeamingPolicy(policy *types.VmwareUplinkPortTeamingPolicy) model.TeamingPolicy {
	if policy == nil {
		return model.TeamingPolicy{}
	}
	result := model.TeamingPolicy{Inherited: &policy.Inherited}
	if policy.Policy != nil {
		result.Policy = policy.Policy.Value
		result.PolicyInherited = &policy.Policy.Inherited
	}
	if policy.UplinkPortOrder != nil {
		order := policy.UplinkPortOrder
		result.UplinkOrderInherited = &order.Inherited
		active := append([]string{}, order.ActiveUplinkPort...)
		standby := append([]string{}, order.StandbyUplinkPort...)
		result.ActiveUplinks = &active
		result.StandbyUplinks = &standby
	}
	return result
}
