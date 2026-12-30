package vsphere

import (
	"strconv"

	"github.com/kubev2v/forklift/pkg/controller/provider/model/base"
	libmodel "github.com/kubev2v/forklift/pkg/lib/inventory/model"
)

type ProtocolType string
type IORMThresholdMode string

// Variants.
const (
	// Network.
	NetStandard    = "Standard"
	NetDvPortGroup = "DvPortGroup"
	OpaqueNetwork  = "OpaqueNetwork"
	NetDvSwitch    = "DvSwitch"
	// Cluster.
	ComputeResource = "ComputeResource"
	// ResourcePool.
	VirtualApp = "VirtualApp"
	// Storage Protocol Type
	ProtocolUnknown      ProtocolType = "Unknown"      // Unrecognized or unsupported
	ProtocolFibreChannel ProtocolType = "FibreChannel" // High-speed network tech
	ProtocolFCoE         ProtocolType = "FCoE"         // Fibre Channel over Ethernet
	ProtocolISCSI        ProtocolType = "iSCSI"        // Internet Small Computer Systems Interface
	ProtocolSCSI         ProtocolType = "ParallelSCSI" // Legacy parallel SCSI interface
	ProtocolSAS          ProtocolType = "SAS"          // Serial Attached SCSI
	ProtocolPCIe         ProtocolType = "PCIe"         // PCI Express storage interface
	ProtocolRDMA         ProtocolType = "RDMA"         // Remote Direct Memory Access
	ProtocolTCP          ProtocolType = "TCP"          // Generic TCP-based adapter
	// IORM Congestion Threshold Mode
	IORMThresholdModeAutomatic IORMThresholdMode = "automatic"
	IORMThresholdModeManual    IORMThresholdMode = "manual"
)

// Bus types
const (
	NVME = "nvme"
	USB  = "usb"
	SATA = "sata"
	SCSI = "scsi"
	IDE  = "ide"
)

// Errors
var NotFound = libmodel.NotFound

type InvalidRefError = base.InvalidRefError

const (
	MaxDetail = base.MaxDetail
)

// Types
type ListOptions = base.ListOptions
type Concern = base.Concern
type Ref = base.Ref

// Model.
type Model interface {
	base.Model
	GetParent() Ref
	GetName() string
}

// Base VMWare model.
type Base struct {
	// Managed object ID.
	ID string `sql:"pk"`
	// Variant
	Variant string `sql:"d0,index(variant)"`
	// Name
	Name string `sql:"d0,index(name)"`
	// Parent
	Parent Ref `sql:"d0,index(parent)"`
	// Revision
	Revision int64 `sql:"incremented,d0,index(revision)"`
}

// Get the PK.
func (m *Base) Pk() string {
	return m.ID
}

// String representation.
func (m *Base) String() string {
	return m.ID
}

// Get labels.
func (m *Base) Labels() libmodel.Labels {
	return nil
}

func (m *Base) Equals(other libmodel.Model) bool {
	if vm, cast := other.(*VM); cast {
		return m.ID == vm.ID
	}

	return false
}

// Populate PK using the ref.
func (m *Base) WithRef(ref Ref) {
	m.ID = ref.ID
}

// Parent.
func (m *Base) GetParent() Ref {
	return m.Parent
}

// Name.
func (m *Base) GetName() string {
	return m.Name
}

type About struct {
	Base
	APIVersion   string `sql:""`
	Product      string `sql:""`
	InstanceUuid string `sql:""`
}

type Folder struct {
	Base
	Datacenter string `sql:"d0,index(datacenter)"`
	Folder     string `sql:"d0,index(folder)"`
	Children   []Ref  `sql:""`
}

type Datacenter struct {
	Base
	// ScopeParentPath is the path above a scoped datacenter, outside the collected inventory.
	ScopeParentPath string `sql:"d0"`
	Clusters        Ref    `sql:""`
	Networks        Ref    `sql:""`
	Datastores      Ref    `sql:""`
	Vms             Ref    `sql:""`
}

type Cluster struct {
	Base
	Folder      string `sql:"d0,index(folder)"`
	Hosts       []Ref  `sql:""`
	Networks    []Ref  `sql:""`
	Datastores  []Ref  `sql:""`
	DasEnabled  bool   `sql:""`
	DasVms      []Ref  `sql:""`
	DrsEnabled  bool   `sql:""`
	DrsBehavior string `sql:""`
	DrsVms      []Ref  `sql:""`
}

type ResourcePool struct {
	Base
}

type Host struct {
	Base
	Cluster                 string             `sql:"d0,index(cluster)"`
	Status                  string             `sql:""`
	InMaintenanceMode       bool               `sql:""`
	ManagementServerIp      string             `sql:""`
	ManagementIPs           []string           `sql:""`
	Thumbprint              string             `sql:""`
	Timezone                string             `sql:""`
	CpuSockets              int16              `sql:""`
	CpuCores                int16              `sql:""`
	CpuModel                string             `sql:""`
	SerialNumber            string             `sql:""`
	ServiceTag              string             `sql:""`
	MemoryBytes             int64              `sql:""`
	ProductName             string             `sql:""`
	ProductVersion          string             `sql:""`
	Model                   string             `sql:""`
	Vendor                  string             `sql:""`
	Network                 HostNetwork        `sql:""`
	Networks                []Ref              `sql:""`
	Datastores              []Ref              `sql:""`
	HostScsiDisks           []HostScsiDisk     `sql:""`
	PciDevices              []HostPciDevice    `sql:""`
	HostMultipathInfo       []HostMultipathLun `sql:""`
	HostNvmeTopology        []HostNvmeTopology `sql:""`
	AdvancedOptions         Ref                `sql:""`
	HbaDiskInfo             []HbaDiskInfo      `sql:""`
	HostScsiTopology        []HostScsiTopology `sql:""`
	VMotionSupported        bool               `sql:""`
	StorageVMotionSupported bool               `sql:""`
}

type HostScsiDisk struct {
	// Source ScsiLun UUID, distinct from the canonical NAA name and key.
	UUID string `json:"uuid,omitempty"`
	// Canonical name of the SCSI logical unit.
	//
	// Disk partition or extent identifiers refer to this name when
	// referring to a disk. Use this property to correlate a partition
	// or extent to a specific SCSI disk.
	CanonicalName string `json:"canonicalName"`
	// The vendor of the SCSI device.
	Vendor string `json:"vendor"`
	// The model of the scsi device
	Model string `json:"model"`
	// The key of the scsi device
	Key string `json:"key"`
}

type HbaDiskInfo struct {
	Type   string `json:"type,omitempty"`
	Pci    string `json:"pci,omitempty"`
	Vendor string `json:"vendor,omitempty"`
	// FC/FCoE source speed in bits/second; nil for adapters without a source.
	SpeedBitsPerSecond *int64 `json:"speedBitsPerSecond,omitempty"`
	// The device name of host bus adapter.
	Device string `json:"hbaDevice"`
	// The supported protocol by this device
	Protocol string `json:"protocol"`
	// The model name of the host bus adapter.
	Model string `json:"model"`
	// The driver name of the host bus adapter.
	Driver string `json:"driver,omitempty"`
	// The Fibre Channel node and port WWNs, when provided by the host.
	NodeWorldWideName string `json:"nodeWorldWideName,omitempty"`
	PortWorldWideName string `json:"portWorldWideName,omitempty"`
	// The linkable identifier.
	Key string `json:"key"`
}

type HostScsiTopology struct {
	// The identifier for the SCSI interface (HBA)
	HbaKey string `json:"key"`
	// List of identifiers for the SCSI targets
	ScsiDiskKeys []string `json:"scsiDiskKeys"`
}

// HostPciDevice retains hardware identity across independently ordered host updates.
type HostPciDevice struct {
	ID         string `json:"id"`
	VendorName string `json:"vendorName,omitempty"`
	DeviceName string `json:"deviceName,omitempty"`
}

// HostMultipathLun retains source references, not inferred disk placement.
// The number of reported paths is len(Paths), including non-working paths;
// adapter associations must not be counted as paths.
type HostMultipathLun struct {
	Key                    string              `json:"key"`
	ID                     string              `json:"id"`
	Lun                    string              `json:"lun"`
	Policy                 string              `json:"policy,omitempty"`
	PreferredPath          string              `json:"preferredPath,omitempty"`
	StorageArrayTypePolicy string              `json:"storageArrayTypePolicy,omitempty"`
	Paths                  []HostMultipathPath `json:"paths,omitempty"`
}

type HostMultipathPath struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Adapter string `json:"adapter"`
	Lun     string `json:"lun"`
	// Keep both vSphere state fields: they have distinct source semantics.
	PathState     string             `json:"pathState,omitempty"`
	State         string             `json:"state,omitempty"`
	IsWorkingPath *bool              `json:"isWorkingPath,omitempty"`
	Transport     *HostStorageTarget `json:"transport,omitempty"`
}

type HostStorageTarget struct {
	Type              string   `json:"type"`
	Protocol          string   `json:"protocol"`
	NodeWorldWideName string   `json:"nodeWorldWideName,omitempty"`
	PortWorldWideName string   `json:"portWorldWideName,omitempty"`
	ISCSIName         string   `json:"iscsiName,omitempty"`
	ISCSIAlias        string   `json:"iscsiAlias,omitempty"`
	Addresses         []string `json:"addresses,omitempty"`
	VnportMAC         string   `json:"vnportMac,omitempty"`
	FcfMAC            string   `json:"fcfMac,omitempty"`
	VLANID            *int32   `json:"vlanId,omitempty"`
}

type HostNvmeTopology struct {
	Key                 string               `json:"key"`
	Adapter             string               `json:"adapter"`
	ConnectedController []HostNvmeController `json:"connectedController,omitempty"`
}

type HostNvmeController struct {
	Key               string `json:"key"`
	ControllerNumber  int32  `json:"controllerNumber"`
	Subnqn            string `json:"subnqn"`
	Name              string `json:"name"`
	AssociatedAdapter string `json:"associatedAdapter"`
	// Raw HostNvmeTransportType: fibreChannel/tcp/rdma are fabric transports;
	// pcie/loopback/unsupported or future values must not be inferred as fabrics.
	TransportType     string              `json:"transportType"`
	VendorID          string              `json:"vendorId,omitempty"`
	Model             string              `json:"model,omitempty"`
	SerialNumber      string              `json:"serialNumber,omitempty"`
	FirmwareVersion   string              `json:"firmwareVersion,omitempty"`
	AttachedNamespace []HostNvmeNamespace `json:"attachedNamespace,omitempty"`
}

type HostNvmeNamespace struct {
	Key              string `json:"key"`
	Name             string `json:"name"`
	ID               int32  `json:"id"`
	BlockSize        int32  `json:"blockSize"`
	CapacityInBlocks int64  `json:"capacityInBlocks"`
}

type HostNetwork struct {
	PNICs      []PNIC      `json:"pNICs"`
	VNICs      []VNIC      `json:"vNICs"`
	PortGroups []PortGroup `json:"portGroups"`
	Switches   []Switch    `json:"switches"`
}

func (n *HostNetwork) Switch(key string) (vSwitch *Switch, found bool) {
	for _, object := range n.Switches {
		if key == object.Key {
			vSwitch = &object
			found = true
			break
		}
	}

	return
}
func (n *HostNetwork) PortGroup(name string) (portGroup *PortGroup, found bool) {
	for _, object := range n.PortGroups {
		if name == object.Name {
			portGroup = &object
			found = true
			break
		}
	}

	return
}

func (n *HostNetwork) PNIC(key string) (nic *PNIC, found bool) {
	for _, object := range n.PNICs {
		if key == object.Key {
			nic = &object
			found = true
			break
		}
	}

	return
}

type PNIC struct {
	Key       string `json:"key"`
	Device    string `json:"device,omitempty"`
	LinkSpeed int32  `json:"linkSpeed"`
	Pci       string `json:"pci,omitempty"`
	Make      string `json:"make,omitempty"`
	Model     string `json:"model,omitempty"`
}

type VNIC struct {
	Key         string   `json:"key"`
	Device      string   `json:"device"`
	PortGroup   string   `json:"portGroup"`
	DPortGroup  string   `json:"dPortGroup"`
	IpAddress   string   `json:"ipAddress"`
	IpV6Address []string `json:"ipV6Address"`
	SubnetMask  string   `json:"subnetMask"`
	MTU         int32    `json:"mtu"`
}

type PortGroup struct {
	Key     string         `json:"key"`
	Name    string         `json:"name"`
	Switch  string         `json:"vSwitch"`
	VlanId  int32          `json:"vlanId"`
	Teaming *TeamingPolicy `json:"teaming,omitempty"`
}

type Switch struct {
	Key        string         `json:"key"`
	Name       string         `json:"name"`
	MTU        int32          `json:"mtu"`
	PortGroups []string       `json:"portGroups"`
	PNICs      []string       `json:"pNICs"`
	Teaming    *TeamingPolicy `json:"teaming,omitempty"`
}

type TeamingPolicy struct {
	Policy               string    `json:"policy,omitempty"`
	Inherited            *bool     `json:"inherited,omitempty"`
	PolicyInherited      *bool     `json:"policyInherited,omitempty"`
	UplinkOrderInherited *bool     `json:"uplinkOrderInherited,omitempty"`
	ActiveUplinks        *[]string `json:"activeUplinks,omitempty"`
	StandbyUplinks       *[]string `json:"standbyUplinks,omitempty"`
}

type LACPGroup struct {
	Name                 string `json:"name"`
	Mode                 string `json:"mode"`
	LoadBalanceAlgorithm string `json:"loadBalanceAlgorithm"`
}

type PNICLink struct {
	Device             string `json:"device"`
	UplinkPortKey      string `json:"uplinkPortKey,omitempty"`
	UplinkPortGroupKey string `json:"uplinkPortGroupKey,omitempty"`
}

type Network struct {
	Base
	Tag      string        `sql:""`
	DVSwitch Ref           `sql:""`
	Key      string        `sql:""`
	Host     []DVSHost     `sql:""`
	VlanId   string        `sql:""`
	MaxMTU   int32         `sql:""`
	Teaming  TeamingPolicy `sql:""`
	LACP     []LACPGroup   `sql:""`
}

type DVSHost struct {
	Host      Ref
	PNIC      []string
	PNICLinks []PNICLink `json:"pNICLinks,omitempty"`
}

type Datastore struct {
	Base
	StorageArrays               []StorageArray    `sql:""`
	StorageContainerID          string            `sql:""`
	Type                        string            `sql:""`
	FilesystemType              string            `sql:""`
	FilesystemMajorVersion      int32             `sql:""`
	ProtocolEndpointType        string            `sql:""`
	Capacity                    int64             `sql:""`
	Free                        int64             `sql:""`
	Accessible                  bool              `sql:""`
	MaintenanceMode             string            `sql:""`
	BackingDevicesNames         []string          `sql:""`
	NasRemoteHost               string            `sql:""`
	NasRemotePath               string            `sql:""`
	NasRemoteHostNames          []string          `sql:""`
	StorageIORMSupported        bool              `sql:""`
	IORMEnabled                 bool              `sql:""`
	IORMCongestionThreshold     int32             `sql:""`
	IORMCongestionThresholdMode IORMThresholdMode `sql:""`
	IORMPercentOfPeakThroughput int32             `sql:""`
}

// StorageArray is an authoritative VASA array associated with a vVol datastore.
// VendorID/ModelID are source strings, not SCSI inquiry vendor/model values.
type StorageArray struct {
	UUID     string `json:"uuid,omitempty"`
	Name     string `json:"name,omitempty"`
	VendorID string `json:"vendorId,omitempty"`
	ModelID  string `json:"modelId,omitempty"`
}

type VM struct {
	Base
	Folder                   string             `sql:"d0,index(folder)"`
	Host                     string             `sql:"d0,index(host)"`
	RevisionValidated        int64              `sql:"d0,index(revisionValidated)"`
	PolicyVersion            int                `sql:"d0,index(policyVersion)"`
	UUID                     string             `sql:""`
	HardwareVersion          string             `sql:""`
	InstanceUUID             string             `sql:""`
	Firmware                 string             `sql:""`
	Annotation               string             `sql:""`
	PowerState               string             `sql:""`
	ConnectionState          string             `sql:""`
	CpuAffinity              []int32            `sql:""`
	CpuHotAddEnabled         bool               `sql:""`
	CpuHotRemoveEnabled      bool               `sql:""`
	MemoryHotAddEnabled      bool               `sql:""`
	FaultToleranceEnabled    bool               `sql:""`
	CpuCount                 int32              `sql:""`
	CoresPerSocket           int32              `sql:""`
	MemoryMB                 int32              `sql:""`
	GuestName                string             `sql:""`
	GuestNameFromVmwareTools string             `sql:""`
	HostName                 string             `sql:""`
	GuestID                  string             `sql:""`
	BalloonedMemory          int32              `sql:""`
	IpAddress                string             `sql:""`
	NumaNodeAffinity         []string           `sql:""`
	StorageUsed              int64              `sql:""`
	Snapshot                 Ref                `sql:""`
	IsTemplate               bool               `sql:""`
	ChangeTrackingEnabled    bool               `sql:""`
	TpmEnabled               bool               `sql:""`
	Devices                  []Device           `sql:""`
	PciBridges               []PciBridge        `sql:""`
	NICs                     []NIC              `sql:""`
	Disks                    []Disk             `sql:""`
	Controllers              []Controller       `sql:""`
	Networks                 []Ref              `sql:""`
	Concerns                 []Concern          `sql:""`
	GuestNetworks            []GuestNetwork     `sql:""`
	GuestDisks               []DiskMountPoint   `sql:""`
	GuestIpStacks            []GuestIpStack     `sql:""`
	GuestApps                []GuestApp         `sql:""`
	VAppProducts             []VAppProduct      `sql:""`
	SecureBoot               bool               `sql:""`
	ToolsStatus              string             `sql:""`
	ToolsRunningStatus       string             `sql:""`
	ToolsVersionStatus       string             `sql:""`
	DiskEnableUuid           bool               `sql:""`
	NestedHVEnabled          bool               `sql:""`
	CustomValues             []CustomFieldValue `sql:""`
	Tags                     []Tag              `sql:""`
	ConsolidationNeeded      bool               `sql:""`
}

// Determine if current revision has been validated.
func (m *VM) Validated() bool {
	return m.RevisionValidated == m.Revision
}

// Guest application.
type GuestApp struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// vApp product information (config.vAppConfig.product).
type VAppProduct struct {
	Key         int32  `json:"key"`
	ClassId     string `json:"classId,omitempty"`
	InstanceId  string `json:"instanceId,omitempty"`
	Name        string `json:"name,omitempty"`
	Vendor      string `json:"vendor,omitempty"`
	Version     string `json:"version,omitempty"`
	FullVersion string `json:"fullVersion,omitempty"`
	VendorUrl   string `json:"vendorUrl,omitempty"`
	ProductUrl  string `json:"productUrl,omitempty"`
	AppUrl      string `json:"appUrl,omitempty"`
}

// Virtual Controller.
type Controller struct {
	Type       string  `json:"type,omitempty"`
	BusSharing string  `json:"busSharing,omitempty"`
	Key        int32   `json:"key"`
	BusNumber  int32   `json:"busNumber"`
	Bus        string  `json:"bus"`
	Disks      []int32 `sql:""`
	// DiskKeys excludes non-disk devices in Disks; nil identifies historical records.
	DiskKeys []int32 `json:"diskKeys"`
}

// Virtual Disk.
type Disk struct {
	// Absent compatibilityMode stays unknown in historical snapshots.
	CompatibilityMode string `json:"compatibilityMode,omitempty"`
	// UUID of the concrete raw backing, never a host LUN identifier.
	BackingUUID           string `json:"backingUuid,omitempty"`
	ThinProvisioned       *bool  `json:"thinProvisioned,omitempty"`
	EagerlyScrub          *bool  `json:"eagerlyScrub,omitempty"`
	Key                   int32  `json:"key"`
	UnitNumber            int32  `json:"unitNumber"`
	ControllerKey         int32  `json:"controllerKey"`
	BusNumber             int32  `json:"busNumber"`
	File                  string `json:"file"`
	Datastore             Ref    `json:"datastore"`
	Capacity              int64  `json:"capacity"`
	Shared                bool   `json:"shared"`
	RDM                   bool   `json:"rdm"`
	PhysicalMode          bool   `json:"physicalMode,omitempty"`
	Bus                   string `json:"bus"`
	BusAddress            string `json:"busAddress,omitempty"` // e.g. scsi0:0
	Mode                  string `json:"mode,omitempty"`
	Serial                string `json:"serial,omitempty"`
	WinDriveLetter        string `json:"winDriveLetter,omitempty"`
	ChangeTrackingEnabled bool   `json:"changeTrackingEnabled"`
	ParentFile            string `json:"parent"`
	DeviceName            string `json:"deviceName,omitempty"`
	VVolID                string `json:"vvolId,omitempty"`
	LunUuid               string `json:"lunUuid,omitempty"`
}

// Virtual Device.
type Device struct {
	Kind          string `json:"kind"`
	Key           int32  `json:"key"`
	PciSlotNumber int32  `json:"pciSlotNumber"`
}

// PciBridge represents a virtual PCI bridge from the VM's extraConfig.
// Used to compute guest-visible PCI addresses from persistent slot numbers.
type PciBridge struct {
	Number     int   `json:"number"`
	SlotNumber int32 `json:"slotNumber"`
	Functions  int   `json:"functions"`
}

// Virtual ethernet card.
type NIC struct {
	Network        Ref    `json:"network"`
	MAC            string `json:"mac"`
	Index          int    `json:"order"`
	DeviceKey      int32  `json:"deviceKey"`
	PciAddress     string `json:"pciAddress"`
	Label          string `json:"label,omitempty"`
	Connected      *bool  `json:"connected,omitempty"`
	StartConnected bool   `json:"startConnected"`
}

// Guest network.
type GuestNetwork struct {
	Device         string   `json:"device"`
	DeviceConfigId int32    `json:"deviceConfigId"`
	MAC            string   `json:"mac"`
	IP             string   `json:"ip"`
	Origin         string   `json:"origin"`
	PrefixLength   int32    `json:"prefix"`
	DNS            []string `json:"dns"`
	Network        string   `json:"network"`
}

// Guest ipStack
type GuestIpStack struct {
	Device       string   `json:"device"`
	Gateway      string   `json:"gateway"`
	Network      string   `json:"network"`
	PrefixLength int32    `json:"prefix"`
	DNS          []string `json:"dns"`
}

// Guest disk.
type DiskMountPoint struct {
	// The key of the VirtualDevice.
	//
	// `VirtualDevice.key`
	Key int32 `xml:"key" json:"key"`

	// Name of the virtual disk in the guest operating system.
	//
	// For example: C:\\ ( in linux it can by a path like /home ).
	DiskPath string `xml:"diskPath,omitempty" json:"diskPath,omitempty"`
	// Total capacity of the disk, in bytes.
	//
	// This is part of the virtual machine configuration.
	Capacity *int64 `xml:"capacity,omitempty" json:"capacity,omitempty"`
	// Free space on the disk, in bytes.
	//
	// This is retrieved by VMware Tools.
	FreeSpace *int64 `xml:"freeSpace,omitempty" json:"freeSpace,omitempty"`
	// Filesystem type, if known.
	//
	// For example NTFS or ext3.
	FilesystemType string `xml:"filesystemType,omitempty" json:"filesystemType,omitempty"`
}

type CustomFieldDef struct {
	Name              string `json:"name"`
	Key               int32  `json:"key" sql:"pk"`
	ManagedObjectType string `json:"managedObjectType,omitempty"`
}

// Get the primary key.
func (m *CustomFieldDef) Pk() string {
	return strconv.Itoa(int(m.Key))
}

type CustomFieldValue struct {
	Key   int32  `json:"key"`
	Value string `json:"value"`
}

type Tag struct {
	ID          string   `json:"id"`
	Description string   `json:"description"`
	Name        string   `json:"name"`
	CategoryID  string   `json:"categoryID"`
	UsedBy      []string `json:"usedBy"`
}
