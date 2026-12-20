package nutanix

import (
	"strings"

	model "github.com/kubev2v/forklift/pkg/controller/provider/model/nutanix"
	libclient "github.com/kubev2v/forklift/pkg/lib/client/nutanix"
)

// vmPowerStateOn is the v3 power_state of a running VM.
const vmPowerStateOn = "ON"

// vmEntity is a v3 VM wire entity mapped into inventory.
type vmEntity libclient.VM

func (e vmEntity) id() string {
	return e.Metadata.UUID
}

func (e vmEntity) mergedResources() libclient.VMResources {
	spec := e.Spec.Resources
	status := e.Status.Resources
	out := spec

	if out.PowerState == "" {
		out.PowerState = status.PowerState
	}
	// Merge ip_endpoint_list from status into spec NICs.
	// Spec has the NIC configuration (subnet, MAC, type);
	// status has the runtime IP data reported by NGT.
	if len(out.NICList) > 0 && len(status.NICList) > 0 {
		statusByMAC := make(map[string]libclient.VMNIC, len(status.NICList))
		for _, nic := range status.NICList {
			statusByMAC[nic.MACAddress] = nic
		}
		for i := range out.NICList {
			if statusNIC, ok := statusByMAC[out.NICList[i].MACAddress]; ok {
				out.NICList[i].IPEndpointList = statusNIC.IPEndpointList
			}
		}
	} else if len(out.NICList) == 0 {
		out.NICList = status.NICList
	}
	if len(out.DiskList) == 0 {
		out.DiskList = status.DiskList
	}
	return out
}

func (e *vmEntity) ApplyTo(m *model.VM) {
	resources := e.mergedResources()

	m.ID = e.id()
	m.UUID = e.id()
	m.Name = libclient.Coalesce(e.Spec.Name, e.Metadata.Name)
	m.Categories = e.Metadata.Categories
	m.Cluster = e.Spec.ClusterReference.UUID
	m.Host = e.Status.Resources.HostReference.UUID
	m.ClusterName = e.Spec.ClusterReference.Name
	m.HostName = e.Status.Resources.HostReference.Name
	m.Description = e.Spec.Description
	m.PowerState = resources.PowerState
	m.NumSockets = resources.NumSockets
	m.NumVcpusPerSocket = resources.NumVcpusPerSocket
	m.NumThreadsPerCore = resources.NumThreadsPerCore
	m.MemorySizeMiB = resources.MemorySizeMiB
	m.BootType = resources.BootConfig.BootType
	m.BootDeviceOrder = strings.Join(resources.BootConfig.BootDeviceOrderList, ",")
	m.MachineType = resources.MachineType
	m.HardwareClockTZ = resources.HardwareClockTZ
	m.VGAConsoleEnabled = resources.VGAConsoleEnabled
	m.HypervisorType = e.Status.Resources.HypervisorType
	m.GuestOSID = libclient.Coalesce(e.Spec.Resources.GuestOSID, e.Status.Resources.GuestOSID)

	m.SerialPorts = applySerialPorts(resources.SerialPortList)
	m.NICs = applyNICs(resources.NICList)
	m.Disks = applyDisks(resources.DiskList)
	mergeGuestTools(e.Spec.Resources.GuestTools, e.Status.Resources.GuestTools, m)
}

// keepLastKnownIPs copies IP addresses from the previous inventory record to
// NICs that report none while the VM is not running. Prism stops reporting
// addresses learned from guest traffic once a VM is powered off, but a cold
// migration builds the conversion pod after powering the VM off and needs
// them to match each NIC to its DHCP lease or static configuration in the
// guest. Any state other than ON counts as not running, so addresses dropped
// during a shutdown are kept too. Addresses reported for a running VM always
// replace the previous ones.
func keepLastKnownIPs(m *model.VM, previous *model.VM) {
	if m.PowerState == vmPowerStateOn {
		return
	}
	previousIPs := make(map[string][]string, len(previous.NICs))
	for _, nic := range previous.NICs {
		if len(nic.IPAddresses) > 0 {
			previousIPs[nic.MACAddress] = nic.IPAddresses
		}
	}
	for i := range m.NICs {
		nic := &m.NICs[i]
		if len(nic.IPAddresses) > 0 {
			continue
		}
		if ips, found := previousIPs[nic.MACAddress]; found {
			nic.IPAddresses = ips
		}
	}
}

func applySerialPorts(ports []libclient.VMSerialPort) []model.SerialPort {
	result := make([]model.SerialPort, 0, len(ports))
	for _, port := range ports {
		result = append(result, model.SerialPort{
			Index:       port.Index,
			IsConnected: port.IsConnected,
		})
	}
	return result
}

func applyNICs(nics []libclient.VMNIC) []model.NIC {
	result := make([]model.NIC, 0, len(nics))
	for _, nic := range nics {
		addresses := make([]string, 0, len(nic.IPEndpointList))
		var staticConfigs []model.StaticIPConfig
		// The v3 list response can report an address twice, once as
		// ASSIGNED by Nutanix IPAM and once as LEARNED from guest traffic.
		seenAddresses := map[string]bool{}
		seenStaticConfigs := map[model.StaticIPConfig]bool{}
		for _, endpoint := range nic.IPEndpointList {
			if endpoint.IP == "" {
				continue
			}
			if !seenAddresses[endpoint.IP] {
				seenAddresses[endpoint.IP] = true
				addresses = append(addresses, endpoint.IP)
			}
			if endpoint.IPType == "STATIC" && endpoint.PrefixLength > 0 {
				gateway := ""
				if len(endpoint.GatewayAddressList) > 0 {
					gateway = endpoint.GatewayAddressList[0]
				}
				config := model.StaticIPConfig{
					IP:      endpoint.IP,
					Prefix:  endpoint.PrefixLength,
					Gateway: gateway,
				}
				if !seenStaticConfigs[config] {
					seenStaticConfigs[config] = true
					staticConfigs = append(staticConfigs, config)
				}
			}
		}

		result = append(result, model.NIC{
			IPAddresses:     addresses,
			StaticIPConfigs: staticConfigs,
			IsConnected:     nic.IsConnected,
			MACAddress:      nic.MACAddress,
			Model:           nic.Model,
			NicType:         nic.NicType,
			SubnetName:      nic.SubnetReference.Name,
			SubnetUUID:      nic.SubnetReference.UUID,
			UUID:            nic.UUID,
			VlanMode:        nic.VlanMode,
		})
	}
	return result
}

func applyDisks(disks []libclient.VMDisk) []model.Disk {
	result := make([]model.Disk, 0, len(disks))
	for i := range disks {
		result = append(result, applyDisk(&disks[i]))
	}
	return result
}

func applyDisk(d *libclient.VMDisk) model.Disk {
	disk := model.Disk{
		AdapterType:     d.DeviceProperties.DiskAddress.AdapterType,
		DeviceIndex:     d.DeviceProperties.DiskAddress.DeviceIndex,
		DeviceType:      d.DeviceProperties.DeviceType,
		DiskSizeMiB:     d.DiskSizeMiB,
		FlashMode:       libclient.NutanixBool(d.StorageConfig.FlashMode),
		IsCdrom:         d.DeviceProperties.DeviceType == "CDROM",
		SourceImageUUID: d.DataSourceReference.UUID,
		UUID:            d.UUID,
	}

	if d.DiskSizeMiB > 0 {
		disk.DiskSizeBytes = d.DiskSizeMiB * 1024 * 1024
	}
	if d.DiskSizeBytes > 0 {
		disk.DiskSizeBytes = d.DiskSizeBytes
	}

	container := d.StorageConfig.StorageContainerReference
	if container.UUID == "" {
		container = d.StorageContainerReference
	}
	disk.StorageContainerUUID = container.UUID
	disk.StorageContainerName = container.Name

	return disk
}

func mergeGuestTools(spec, status libclient.VMGuestTools, m *model.VM) {
	for _, tools := range []libclient.VMGuestTools{spec, status} {
		ngt := tools.NutanixGuestTools
		if ngt.Enabled {
			m.GuestToolsEnabled = ngt.Enabled
		}
		if ngt.Version != "" {
			m.GuestToolsVersion = ngt.Version
		}
		if ngt.IsReachable {
			m.GuestToolsReachable = ngt.IsReachable
		}
		if ngt.ISOMountState != "" {
			m.GuestToolsMounted = ngt.ISOMountState == "MOUNTED"
		}
		if ngt.GuestOSVersion != "" {
			m.GuestOSVersion = ngt.GuestOSVersion
		}
	}
}

func enrichVM(m *model.VM, storageNames, networkNames, clusterNames, hostNames map[string]string) {

	if m.ClusterName == "" && m.Cluster != "" {
		m.ClusterName = clusterNames[m.Cluster]
	}
	if m.HostName == "" && m.Host != "" {
		m.HostName = hostNames[m.Host]
	}

	for i := range m.Disks {
		if m.Disks[i].StorageContainerName == "" && m.Disks[i].StorageContainerUUID != "" {
			m.Disks[i].StorageContainerName = storageNames[m.Disks[i].StorageContainerUUID]
		}
	}
	for i := range m.NICs {
		if m.NICs[i].SubnetName == "" && m.NICs[i].SubnetUUID != "" {
			m.NICs[i].SubnetName = networkNames[m.NICs[i].SubnetUUID]
		}
	}
}
