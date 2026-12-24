package hyperv

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	model "github.com/kubev2v/forklift/pkg/controller/provider/model/hyperv"
	"github.com/kubev2v/forklift/pkg/controller/provider/model/hyperv/types"
	"github.com/kubev2v/forklift/pkg/lib/hyperv/driver"
	ps "github.com/kubev2v/forklift/pkg/lib/hyperv/powershell"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// mockDriver implements driver.HyperVDriver for unit tests.
type mockDriver struct {
	clusterData       *driver.ClusterData
	clusterNodes      []driver.ClusterNodeData
	clusterVMs        []driver.ClusterGroupData
	networks          []driver.Network
	computerInfo      *driver.ComputerInfoData
	computerInfoFn    func() (*driver.ComputerInfoData, error)
	runOnNodeFn       func(command, computerName string) (string, error)
	listAllDomainsFn  func() ([]driver.Domain, error)
	listAllNetworksFn func() ([]driver.Network, error)
}

func (m *mockDriver) Connect() error                                  { return nil }
func (m *mockDriver) Close() error                                    { return nil }
func (m *mockDriver) IsAlive() (bool, error)                          { return true, nil }
func (m *mockDriver) ListAllClusterDomains() ([]driver.Domain, error) { return nil, nil }
func (m *mockDriver) ListAllDomains() ([]driver.Domain, error) {
	if m.listAllDomainsFn != nil {
		return m.listAllDomainsFn()
	}
	return nil, nil
}
func (m *mockDriver) LookupDomainByName(string) (driver.Domain, error)       { return nil, nil } //nolint:nilnil
func (m *mockDriver) LookupDomainByUUIDString(string) (driver.Domain, error) { return nil, nil } //nolint:nilnil
func (m *mockDriver) ListAllNetworks() ([]driver.Network, error) {
	if m.listAllNetworksFn != nil {
		return m.listAllNetworksFn()
	}
	return m.networks, nil
}
func (m *mockDriver) LookupNetworkByUUIDString(string) (driver.Network, error) { return nil, nil } //nolint:nilnil
func (m *mockDriver) ExecuteCommand(string) (string, error)                    { return "", nil }
func (m *mockDriver) ExecuteCommandWithTimeout(cmd string, _ time.Duration) (string, error) {
	return m.ExecuteCommand(cmd)
}
func (m *mockDriver) GetCluster() (*driver.ClusterData, error)           { return m.clusterData, nil }
func (m *mockDriver) GetClusterNodes() ([]driver.ClusterNodeData, error) { return m.clusterNodes, nil }
func (m *mockDriver) GetClusterInfo() (*driver.ClusterInfoData, error) {
	if m.clusterData == nil {
		return nil, fmt.Errorf("no cluster data")
	}
	return &driver.ClusterInfoData{Cluster: *m.clusterData, Nodes: m.clusterNodes}, nil
}

func (m *mockDriver) GetComputerInfo() (*driver.ComputerInfoData, error) {
	if m.computerInfoFn != nil {
		return m.computerInfoFn()
	}
	if m.computerInfo != nil {
		return m.computerInfo, nil
	}
	return nil, nil //nolint:nilnil
}
func (m *mockDriver) GetClusterVMGroups() ([]driver.ClusterGroupData, error) {
	return m.clusterVMs, nil
}
func (m *mockDriver) RunOnNode(command, computerName string) (string, error) {
	if m.runOnNodeFn != nil {
		return m.runOnNodeFn(command, computerName)
	}
	return "", nil
}
func (m *mockDriver) RunOnNodeWithTimeout(command, computerName string, _ time.Duration) (string, error) {
	return m.RunOnNode(command, computerName)
}

func newClusterProvider() *api.Provider {
	pt := api.HyperV
	return &api.Provider{
		ObjectMeta: v1.ObjectMeta{Name: "test-provider"},
		Spec: api.ProviderSpec{
			Type:     &pt,
			Settings: map[string]string{api.ManagementType: api.HyperVCluster},
		},
	}
}

func newStandaloneProvider() *api.Provider {
	pt := api.HyperV
	return &api.Provider{
		ObjectMeta: v1.ObjectMeta{Name: "test-provider"},
		Spec: api.ProviderSpec{
			Type:     &pt,
			Settings: map[string]string{api.ManagementType: api.HyperVStandalone},
		},
	}
}

// testLogger returns a LevelLogger suitable for unit tests.
func testLogger() logging.LevelLogger {
	return logging.WithName("test")
}

func TestParseBatchVMDetails(t *testing.T) {
	payload := `{
		"vm-linux-01": {
			"Security": {"TpmEnabled": false, "SecureBoot": false},
			"HasCheckpoint": true,
			"Disks": [
				{"Path": "C:\\VMs\\vm-linux-01\\disk0.vhdx", "Capacity": 42949672960, "RCTEnabled": true},
				{"Path": "C:\\VMs\\vm-linux-01\\disk1.vhdx", "Capacity": 10737418240, "RCTEnabled": false}
			],
			"GuestOS": "Red Hat Enterprise Linux 9",
			"GuestNetworks": [
				{"MAC": "00155D010101", "IPs": ["192.168.1.10"], "Subnets": ["255.255.255.0"], "DHCP": false, "GW": ["192.168.1.1"], "DNS": ["8.8.8.8"]}
			]
		},
		"vm-win-02": {
			"Security": {"TpmEnabled": true, "SecureBoot": true},
			"HasCheckpoint": false,
			"Disks": [
				{"Path": "C:\\VMs\\vm-win-02\\os.vhdx", "Capacity": 107374182400, "RCTEnabled": true}
			],
			"GuestOS": "Microsoft Windows Server 2022 Standard"
		}
	}`

	var result map[string]*batchVMDetail
	if err := json.Unmarshal([]byte(payload), &result); err != nil {
		t.Fatalf("Failed to parse batch payload: %v", err)
	}

	if len(result) != 2 {
		t.Fatalf("Expected 2 VMs, got %d", len(result))
	}

	linux := result["vm-linux-01"]
	if linux == nil {
		t.Fatal("vm-linux-01 not found in results")
	}
	if linux.Security.TpmEnabled {
		t.Error("Expected TpmEnabled=false for vm-linux-01")
	}
	if !linux.HasCheckpoint {
		t.Error("Expected HasCheckpoint=true for vm-linux-01")
	}
	if len(linux.Disks) != 2 {
		t.Fatalf("Expected 2 disks for vm-linux-01, got %d", len(linux.Disks))
	}
	if linux.Disks[0].Capacity != 42949672960 {
		t.Errorf("Expected disk0 capacity 42949672960, got %d", linux.Disks[0].Capacity)
	}
	if !linux.Disks[0].RCTEnabled {
		t.Error("Expected disk0 RCTEnabled=true")
	}
	if linux.GuestOS != "Red Hat Enterprise Linux 9" {
		t.Errorf("Expected GuestOS 'Red Hat Enterprise Linux 9', got '%s'", linux.GuestOS)
	}
	if len(linux.GuestNetworks) != 1 {
		t.Fatalf("Expected 1 guest network, got %d", len(linux.GuestNetworks))
	}
	if linux.GuestNetworks[0].MAC != "00155D010101" {
		t.Errorf("Expected MAC '00155D010101', got '%s'", linux.GuestNetworks[0].MAC)
	}

	win := result["vm-win-02"]
	if win == nil {
		t.Fatal("vm-win-02 not found in results")
	}
	if !win.Security.TpmEnabled || !win.Security.SecureBoot {
		t.Error("Expected TPM and SecureBoot enabled for vm-win-02")
	}
	if win.HasCheckpoint {
		t.Error("Expected HasCheckpoint=false for vm-win-02")
	}
	if len(win.Disks) != 1 {
		t.Errorf("Expected 1 disk for vm-win-02, got %d", len(win.Disks))
	}
}

func TestApplyBatchDetails(t *testing.T) {
	vms := []types.VM{
		{
			Name:      "vm-linux-01",
			Firmware:  "bios",
			OwnerNode: "node1",
			Disks: []types.Disk{
				{WindowsPath: `C:\VMs\vm-linux-01\disk0.vhdx`},
				{WindowsPath: `C:\VMs\vm-linux-01\disk1.vhdx`},
			},
			NICs: []types.NIC{
				{Name: "nic-0", MAC: "00:15:5D:01:01:01", DeviceIndex: 0},
			},
		},
		{
			Name:      "vm-win-02",
			Firmware:  "uefi",
			OwnerNode: "node1",
			Disks: []types.Disk{
				{WindowsPath: `C:\VMs\vm-win-02\os.vhdx`},
			},
		},
	}

	batchMap := map[string]*batchVMDetail{
		"vm-linux-01": {
			HasCheckpoint: true,
			Disks: []struct {
				Path           string `json:"Path"`
				Root           string `json:"Root"`
				Capacity       int64  `json:"Capacity"`
				RCTEnabled     bool   `json:"RCTEnabled"`
				ControllerType int    `json:"CT"`
				ControllerNum  int    `json:"CN"`
				ControllerLoc  int    `json:"CL"`
			}{
				{Path: `C:\VMs\vm-linux-01\disk0.vhdx`, Capacity: 42949672960, RCTEnabled: true, ControllerType: 1},
				{Path: `C:\VMs\vm-linux-01\disk1.vhdx`, Capacity: 10737418240, RCTEnabled: false, ControllerType: 1},
			},
			GuestOS: "Red Hat Enterprise Linux 9",
			GuestNetworks: []struct {
				MAC     string   `json:"MAC"`
				IPs     []string `json:"IPs"`
				Subnets []string `json:"Subnets"`
				DHCP    bool     `json:"DHCP"`
				GW      []string `json:"GW"`
				DNS     []string `json:"DNS"`
			}{
				{
					MAC:     "00155D010101",
					IPs:     []string{"192.168.1.10"},
					Subnets: []string{"255.255.255.0"},
					DHCP:    false,
					GW:      []string{"192.168.1.1"},
					DNS:     []string{"8.8.8.8"},
				},
			},
		},
		"vm-win-02": {
			Disks: []struct {
				Path           string `json:"Path"`
				Root           string `json:"Root"`
				Capacity       int64  `json:"Capacity"`
				RCTEnabled     bool   `json:"RCTEnabled"`
				ControllerType int    `json:"CT"`
				ControllerNum  int    `json:"CN"`
				ControllerLoc  int    `json:"CL"`
			}{
				{Path: `C:\VMs\vm-win-02\os.vhdx`, Capacity: 107374182400, RCTEnabled: true, ControllerType: 1},
			},
		},
	}
	batchMap["vm-win-02"].Security.TpmEnabled = true
	batchMap["vm-win-02"].Security.SecureBoot = true

	client := &Client{}
	allIndices := []int{0, 1}
	client.applyBatchDetails(vms, allIndices, batchMap, true, nil)

	// Verify vm-linux-01
	if !vms[0].HasCheckpoint {
		t.Error("vm-linux-01: expected HasCheckpoint=true")
	}
	if vms[0].GuestOS != "Red Hat Enterprise Linux 9" {
		t.Errorf("vm-linux-01: expected GuestOS 'Red Hat Enterprise Linux 9', got '%s'", vms[0].GuestOS)
	}
	if vms[0].Disks[0].Capacity != 42949672960 {
		t.Errorf("vm-linux-01 disk0: expected capacity 42949672960, got %d", vms[0].Disks[0].Capacity)
	}
	if !vms[0].Disks[0].RCTEnabled {
		t.Error("vm-linux-01 disk0: expected RCTEnabled=true")
	}
	if vms[0].Disks[1].Capacity != 10737418240 {
		t.Errorf("vm-linux-01 disk1: expected capacity 10737418240, got %d", vms[0].Disks[1].Capacity)
	}
	if vms[0].Disks[1].RCTEnabled {
		t.Error("vm-linux-01 disk1: expected RCTEnabled=false")
	}
	if len(vms[0].GuestNetworks) != 1 {
		t.Fatalf("vm-linux-01: expected 1 guest network, got %d", len(vms[0].GuestNetworks))
	}
	if vms[0].GuestNetworks[0].IP != "192.168.1.10" {
		t.Errorf("vm-linux-01: expected guest IP '192.168.1.10', got '%s'", vms[0].GuestNetworks[0].IP)
	}
	if vms[0].GuestNetworks[0].PrefixLength != 24 {
		t.Errorf("vm-linux-01: expected prefix length 24, got %d", vms[0].GuestNetworks[0].PrefixLength)
	}
	// MAC should be normalized to colon-separated format
	expectedMAC := "00:15:5d:01:01:01"
	if vms[0].GuestNetworks[0].MAC != expectedMAC {
		t.Errorf("vm-linux-01: expected MAC '%s', got '%s'", expectedMAC, vms[0].GuestNetworks[0].MAC)
	}

	// Verify vm-win-02
	if !vms[1].TpmEnabled {
		t.Error("vm-win-02: expected TpmEnabled=true")
	}
	if !vms[1].SecureBoot {
		t.Error("vm-win-02: expected SecureBoot=true")
	}
	if vms[1].Disks[0].Capacity != 107374182400 {
		t.Errorf("vm-win-02 disk0: expected capacity 107374182400, got %d", vms[1].Disks[0].Capacity)
	}
	if !vms[1].Disks[0].RCTEnabled {
		t.Error("vm-win-02 disk0: expected RCTEnabled=true")
	}
}

func TestApplyBatchDetails_DiskPathNormalization(t *testing.T) {
	vms := []types.VM{
		{
			Name: "test-vm",
			Disks: []types.Disk{
				{WindowsPath: `C:\VMs\test\disk.vhdx`},
			},
		},
	}

	batchMap := map[string]*batchVMDetail{
		"test-vm": {
			Disks: []struct {
				Path           string `json:"Path"`
				Root           string `json:"Root"`
				Capacity       int64  `json:"Capacity"`
				RCTEnabled     bool   `json:"RCTEnabled"`
				ControllerType int    `json:"CT"`
				ControllerNum  int    `json:"CN"`
				ControllerLoc  int    `json:"CL"`
			}{
				// Path uses forward slashes — should still match
				{Path: "C:/VMs/test/disk.vhdx", Capacity: 5368709120, RCTEnabled: true},
			},
		},
	}

	client := &Client{}
	client.applyBatchDetails(vms, []int{0}, batchMap, true, nil)

	if vms[0].Disks[0].Capacity != 5368709120 {
		t.Errorf("Expected capacity 5368709120, got %d (path normalization failed)", vms[0].Disks[0].Capacity)
	}
}

func TestApplyBatchDetails_ClusterModeBuildDisksAndNICs(t *testing.T) {
	networks := []types.Network{
		{UUID: "switch-uuid-1", Name: "External Switch"},
	}
	// Cluster mode: VMs have no disks/NICs pre-populated
	vms := []types.VM{
		{Name: "vm-cluster-01", UUID: "uuid-01"},
	}

	batchMap := map[string]*batchVMDetail{
		"vm-cluster-01": {
			Disks: []struct {
				Path           string `json:"Path"`
				Root           string `json:"Root"`
				Capacity       int64  `json:"Capacity"`
				RCTEnabled     bool   `json:"RCTEnabled"`
				ControllerType int    `json:"CT"`
				ControllerNum  int    `json:"CN"`
				ControllerLoc  int    `json:"CL"`
			}{
				{Path: `C:\VMs\vm-cluster-01\os.vhdx`, Capacity: 42949672960, RCTEnabled: true, ControllerType: 1, ControllerNum: 0, ControllerLoc: 0},
				{Path: `C:\VMs\vm-cluster-01\data.vhd`, Capacity: 10737418240, RCTEnabled: false, ControllerType: 1, ControllerNum: 0, ControllerLoc: 1},
			},
			NICs: []struct {
				Name       string `json:"Name"`
				MACAddress string `json:"MAC"`
				SwitchName string `json:"Switch"`
				VlanId     int    `json:"Vlan"`
			}{
				{Name: "Network Adapter", MACAddress: "00155D010101", SwitchName: "External Switch", VlanId: 100},
			},
		},
	}

	client := &Client{Log: testLogger()}
	client.applyBatchDetails(vms, []int{0}, batchMap, true, networks)

	for _, collected := range []bool{
		vms[0].DisksCollected, vms[0].NICsCollected, vms[0].CheckpointCollected,
		vms[0].SecurityCollected,
	} {
		if !collected {
			t.Error("Expected every aspect collected for VM found in batch")
		}
	}
	if !vms[0].Disks[0].VHDCollected {
		t.Error("Expected the batch-read capacity to mark the disk VHDCollected")
	}
	if len(vms[0].Disks) != 2 {
		t.Fatalf("Expected 2 disks, got %d", len(vms[0].Disks))
	}
	if !strings.HasPrefix(vms[0].Disks[0].ID, "uuid-01-disk-") {
		t.Errorf("Expected path-derived disk ID with 'uuid-01-disk-' prefix, got '%s'", vms[0].Disks[0].ID)
	}
	if vms[0].Disks[0].ID == vms[0].Disks[1].ID {
		t.Errorf("Distinct paths must produce distinct disk IDs, got '%s' twice", vms[0].Disks[0].ID)
	}
	if vms[0].Disks[0].Capacity != 42949672960 {
		t.Errorf("Expected capacity 42949672960, got %d", vms[0].Disks[0].Capacity)
	}
	if !vms[0].Disks[0].RCTEnabled {
		t.Error("Expected RCTEnabled=true for disk 0")
	}
	if vms[0].Disks[0].Format != "vhdx" {
		t.Errorf("Expected format 'vhdx', got '%s'", vms[0].Disks[0].Format)
	}
	if vms[0].Disks[1].Format != "vhd" {
		t.Errorf("Expected format 'vhd' for .vhd file, got '%s'", vms[0].Disks[1].Format)
	}

	if len(vms[0].NICs) != 1 {
		t.Fatalf("Expected 1 NIC, got %d", len(vms[0].NICs))
	}
	if vms[0].NICs[0].MAC != "00:15:5d:01:01:01" {
		t.Errorf("Expected normalized MAC '00:15:5d:01:01:01', got '%s'", vms[0].NICs[0].MAC)
	}
	if vms[0].NICs[0].NetworkUUID != "switch-uuid-1" {
		t.Errorf("Expected NetworkUUID 'switch-uuid-1', got '%s'", vms[0].NICs[0].NetworkUUID)
	}
	if vms[0].NICs[0].VlanId != 100 {
		t.Errorf("Expected VlanId 100, got %d", vms[0].NICs[0].VlanId)
	}
}

func TestApplyBatchDetails_EmptyBatch(t *testing.T) {
	vms := []types.VM{
		{Name: "orphan-vm", Disks: []types.Disk{{WindowsPath: `D:\vhd\x.vhdx`}}},
	}

	batchMap := map[string]*batchVMDetail{}

	client := &Client{}
	client.applyBatchDetails(vms, []int{0}, batchMap, true, nil)

	if vms[0].Disks[0].Capacity != 0 {
		t.Error("Expected no change for VM not in batch")
	}
	for _, collected := range []bool{
		vms[0].DisksCollected, vms[0].NICsCollected, vms[0].CheckpointCollected,
		vms[0].SecurityCollected,
	} {
		if collected {
			t.Error("Expected no aspect collected for VM missing from a successful batch")
		}
	}
}

// A UEFI VM whose security read fails must leave SecurityCollected=false;
// every aspect the fallback did collect must still be reported and applied.
func TestFallbackPerVMDetails_SecurityFailureUncollected(t *testing.T) {
	drv := &mockDriver{}
	drv.runOnNodeFn = func(command, _ string) (string, error) {
		switch {
		case strings.Contains(command, "Get-VMHardDiskDrive"):
			return `[{"Path":"C:\\vms\\os.vhdx","Root":"C:\\vms\\os.vhdx","ControllerType":0,"ControllerNumber":0,"ControllerLocation":0}]`, nil
		case strings.Contains(command, "Get-VMNetworkAdapter"):
			return `[{"Name":"NIC 1","MacAddress":"00155D000100","SwitchName":"S","VlanId":0}]`, nil
		case strings.Contains(command, "Get-VMSecurity"):
			return "", fmt.Errorf("winrm: transient failure")
		case strings.Contains(command, "Get-VMSnapshot"):
			return "False", nil
		}
		return "0", nil
	}
	vms := []types.VM{{Name: "vm-1", UUID: "uuid-1", Firmware: "uefi", PowerState: "Off"}}

	(&Client{Log: testLogger(), driver: drv}).fallbackPerVMDetails(vms, []int{0}, nil)

	if vms[0].SecurityCollected {
		t.Fatal("a failed security read must leave security uncollected")
	}
	for _, collected := range []bool{
		vms[0].DisksCollected, vms[0].NICsCollected, vms[0].CheckpointCollected,
	} {
		if !collected {
			t.Fatal("the successfully collected aspects must be reported as collected")
		}
	}
	if len(vms[0].Disks) == 0 || len(vms[0].NICs) == 0 {
		t.Fatal("disks and NICs should still be populated on the failed cycle")
	}
}

// A UEFI VM whose security read succeeds must be reported collected so
// applyVMTo applies the fresh TPM/secure-boot values.
func TestFallbackPerVMDetails_UEFISecuritySuccess(t *testing.T) {
	drv := &mockDriver{}
	drv.runOnNodeFn = func(command, _ string) (string, error) {
		switch {
		case strings.Contains(command, "Get-VMSecurity"):
			return `{"TpmEnabled":true,"SecureBoot":true}`, nil
		}
		return "", nil
	}
	vms := []types.VM{{Name: "vm-1", UUID: "uuid-1", Firmware: "uefi", PowerState: "Off"}}

	(&Client{Log: testLogger(), driver: drv}).fallbackPerVMDetails(vms, []int{0}, nil)

	if !vms[0].SecurityCollected {
		t.Fatal("a successful security read must report security collected")
	}
	if !vms[0].TpmEnabled || !vms[0].SecureBoot {
		t.Error("collected security values must be stored on the VM")
	}
}

// Disk IDs derive from the VHD path: removing another disk must not shift a
// surviving disk's ID (and with it the stored capacity/RCT it merges with).
func TestDiskID_StableAcrossRemovalAndReorder(t *testing.T) {
	before := []string{
		`C:\VMs\vm-1\os.vhdx`,
		`C:\VMs\vm-1\data.vhdx`,
	}
	// First disk removed, survivor now at index 0.
	afterRemoval := []string{before[1]}
	if diskID("uuid-1", "", before[1]) != diskID("uuid-1", "", afterRemoval[0]) {
		t.Errorf("disk ID must not depend on list position: %s vs %s",
			diskID("uuid-1", "", before[1]), diskID("uuid-1", "", afterRemoval[0]))
	}
	// Case differences in the path must not fork the identity.
	if diskID("uuid-1", "", before[0]) != diskID("uuid-1", "", `c:\vms\VM-1\OS.VHDX`) {
		t.Errorf("disk ID must be case-insensitive: %s vs %s",
			diskID("uuid-1", "", before[0]), diskID("uuid-1", "", `c:\vms\VM-1\OS.VHDX`))
	}
	// Distinct paths that a lossy sanitization would conflate.
	if diskID("uuid-1", "", `C:\a\b.vhdx`) == diskID("uuid-1", "", `C:\a-b.vhdx`) {
		t.Error("distinct paths must not collide on the same disk ID")
	}
}

// Warm-migration checkpoints stack and swap the active path to an .avhdx
// delta; the ID must stay anchored to the chain root so lookups against
// inventory (PVC AnnDiskSource, recorded deltas) keep matching.
func TestDiskID_AnchoredToChainRoot(t *testing.T) {
	base := `C:\ClusterStorage\vol1\vm-1\disk.vhdx`
	delta := `C:\ClusterStorage\vol1\vm-1\vm-1_A9C4E6F3-83D1-4BE7-8C6D-2F0A1B3C5D4E.avhdx`
	if diskID("uuid-1", base, delta) != diskID("uuid-1", "", base) {
		t.Errorf("checkpointed disk must keep the root-anchored ID: %s vs %s",
			diskID("uuid-1", base, delta), diskID("uuid-1", "", base))
	}
	if diskID("uuid-1", base, delta) == diskID("uuid-1", "", delta) {
		t.Error("ID must not follow the active delta path")
	}
	// Sibling differencing disks share a parent VHD; the guard peels only
	// checkpoint layers (.avhdx), so each keeps its own path as identity.
	if diskID("uuid-1", `C:\s\child-a.vhdx`, `C:\s\child-a.vhdx`) == diskID("uuid-1", `C:\s\child-b.vhdx`, `C:\s\child-b.vhdx`) {
		t.Error("sibling differencing disks must not share an ID")
	}
}

// The batch wire data carries the active path and the chain root:
// identity derives from the root, access paths from the active disk.
func TestApplyBatchDetails_DiskIDAnchoredToRoot(t *testing.T) {
	base := `C:\ClusterStorage\vol1\vm-1\disk.vhdx`
	delta := `C:\ClusterStorage\vol1\vm-1\vm-1_A9C4E6F3.avhdx`
	vms := []types.VM{{Name: "vm-1", UUID: "uuid-1"}}
	batchMap := map[string]*batchVMDetail{
		"vm-1": {
			Disks: []struct {
				Path           string `json:"Path"`
				Root           string `json:"Root"`
				Capacity       int64  `json:"Capacity"`
				RCTEnabled     bool   `json:"RCTEnabled"`
				ControllerType int    `json:"CT"`
				ControllerNum  int    `json:"CN"`
				ControllerLoc  int    `json:"CL"`
			}{
				{Path: delta, Root: base, Capacity: 10737418240},
			},
		},
	}

	(&Client{Log: testLogger()}).applyBatchDetails(vms, []int{0}, batchMap, true, nil)

	if got, want := vms[0].Disks[0].ID, diskID("uuid-1", "", base); got != want {
		t.Errorf("disk ID = %s, want root-anchored %s", got, want)
	}
	if vms[0].Disks[0].WindowsPath != delta {
		t.Errorf("access path = %q, want the active %q", vms[0].Disks[0].WindowsPath, delta)
	}
}

// Full and light batches carry the same Root anchor (the light script walks
// the chain too), so alternating cycles cannot rotate the ID of a
// checkpointed disk.
func TestApplyBatchDetails_RootAnchorStableAcrossFullAndLight(t *testing.T) {
	base := `C:\ClusterStorage\vol1\vm-1\disk.vhdx`
	delta := `C:\ClusterStorage\vol1\vm-1\vm-1_A9C4E6F3.avhdx`
	batch := func(path, root string) map[string]*batchVMDetail {
		return map[string]*batchVMDetail{
			"vm-1": {Disks: []struct {
				Path           string `json:"Path"`
				Root           string `json:"Root"`
				Capacity       int64  `json:"Capacity"`
				RCTEnabled     bool   `json:"RCTEnabled"`
				ControllerType int    `json:"CT"`
				ControllerNum  int    `json:"CN"`
				ControllerLoc  int    `json:"CL"`
			}{{Path: path, Root: root}}},
		}
	}
	apply := func(batchMap map[string]*batchVMDetail) string {
		vms := []types.VM{{Name: "vm-1", UUID: "uuid-1"}}
		(&Client{Log: testLogger()}).applyBatchDetails(vms, []int{0}, batchMap, true, nil)
		return vms[0].Disks[0].ID
	}

	// Full cycle, no checkpoint: the disk's own base is the anchor.
	id := apply(batch(base, base))
	// Checkpoint stacked — light and full cycles both report the active
	// delta with the same root anchor (the light script's walk adds Root).
	if got := apply(batch(delta, base)); got != id {
		t.Errorf("cycle after checkpoint stacking rotated the disk ID: %s vs %s", got, id)
	}
}

// A batch that returns fewer disks must report what the surviving disk
// collected under its unchanged identity.
func TestApplyBatchDetails_DiskRemovalKeepsSurvivorID(t *testing.T) {
	buildBatch := func(paths ...string) map[string]*batchVMDetail {
		disks := make([]struct {
			Path           string `json:"Path"`
			Root           string `json:"Root"`
			Capacity       int64  `json:"Capacity"`
			RCTEnabled     bool   `json:"RCTEnabled"`
			ControllerType int    `json:"CT"`
			ControllerNum  int    `json:"CN"`
			ControllerLoc  int    `json:"CL"`
		}, len(paths))
		for i, p := range paths {
			disks[i].Path = p
			disks[i].Capacity = int64(1000 + i)
		}
		return map[string]*batchVMDetail{
			"vm-1": {Disks: disks},
		}
	}

	vms := []types.VM{{Name: "vm-1", UUID: "uuid-1"}}
	(&Client{Log: testLogger()}).applyBatchDetails(vms, []int{0}, buildBatch(`C:\VMs\vm-1\os.vhdx`, `C:\VMs\vm-1\data.vhdx`), true, nil)
	survivorID := vms[0].Disks[1].ID

	vms = []types.VM{{Name: "vm-1", UUID: "uuid-1"}}
	(&Client{Log: testLogger()}).applyBatchDetails(vms, []int{0}, buildBatch(`C:\VMs\vm-1\data.vhdx`), true, nil)
	if len(vms[0].Disks) != 1 {
		t.Fatalf("Expected 1 disk after removal, got %d", len(vms[0].Disks))
	}
	if vms[0].Disks[0].ID != survivorID {
		t.Errorf("Surviving disk ID changed after removal: %s vs %s",
			vms[0].Disks[0].ID, survivorID)
	}
}

func TestBatchVMDetailsJSON_RealFormat(t *testing.T) {
	// Simulates the actual PowerShell ConvertTo-Json output format
	payload := `{"vm-01":{"Security":{"TpmEnabled":false,"SecureBoot":false},"HasCheckpoint":false,"Disks":[],"GuestOS":"","GuestNetworks":null}}`

	var result map[string]*batchVMDetail
	if err := json.Unmarshal([]byte(payload), &result); err != nil {
		t.Fatalf("Failed to parse: %v", err)
	}
	if result["vm-01"] == nil {
		t.Fatal("vm-01 not found")
	}
	if result["vm-01"].HasCheckpoint {
		t.Error("Expected HasCheckpoint=false")
	}
	if len(result["vm-01"].Disks) != 0 {
		t.Error("Expected empty disk array")
	}
}

func TestMapWindowsPathToSMB(t *testing.T) {
	client := &Client{
		smbMountPath: "/mnt/smb/hyperv-share",
		Log:          testLogger(),
	}

	tests := []struct {
		name             string
		windowsPath      string
		smbWindowsPrefix string
		expected         string
	}{
		{
			name:             "standard path mapping",
			windowsPath:      `C:\ClusterStorage\VMs\test\disk.vhdx`,
			smbWindowsPrefix: `C:\ClusterStorage\VMs`,
			expected:         "/mnt/smb/hyperv-share/test/disk.vhdx",
		},
		{
			name:             "case insensitive prefix matching",
			windowsPath:      `c:\clusterstorage\vms\test\disk.vhdx`,
			smbWindowsPrefix: `C:\ClusterStorage\VMs`,
			expected:         "/mnt/smb/hyperv-share/test/disk.vhdx",
		},
		{
			name:             "no match returns empty",
			windowsPath:      `D:\Other\disk.vhdx`,
			smbWindowsPrefix: `C:\ClusterStorage\VMs`,
			expected:         "",
		},
		{
			name:             "empty prefix returns empty",
			windowsPath:      `C:\VMs\disk.vhdx`,
			smbWindowsPrefix: "",
			expected:         "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := client.mapWindowsPathToSMB(tc.windowsPath, tc.smbWindowsPrefix)
			if result != tc.expected {
				t.Errorf("Expected '%s', got '%s'", tc.expected, result)
			}
		})
	}
}

func TestMapWindowsPathToSMB_UNC(t *testing.T) {
	client := &Client{
		smbMountPath: "/mnt/smb/hyperv-share",
		smbUrl:       "//10.0.0.1/VMShare",
		Log:          testLogger(),
	}

	localPrefix := `C:\Hyper-V\Virtual_Hard_Disks`

	tests := []struct {
		name             string
		windowsPath      string
		smbWindowsPrefix string
		expected         string
	}{
		{
			name:             "UNC backslash path matching share name",
			windowsPath:      `\\WIN-SERVER\VMShare\vm1.vhdx`,
			smbWindowsPrefix: localPrefix,
			expected:         "/mnt/smb/hyperv-share/vm1.vhdx",
		},
		{
			name:             "UNC forward slash path matching share name",
			windowsPath:      "//WIN-SERVER/VMShare/subdir/disk.vhdx",
			smbWindowsPrefix: localPrefix,
			expected:         "/mnt/smb/hyperv-share/subdir/disk.vhdx",
		},
		{
			name:             "UNC case insensitive share name match",
			windowsPath:      `\\SERVER\vmshare\disk.vhdx`,
			smbWindowsPrefix: localPrefix,
			expected:         "/mnt/smb/hyperv-share/disk.vhdx",
		},
		{
			name:             "UNC different share name falls through to local",
			windowsPath:      `\\SERVER\OtherShare\disk.vhdx`,
			smbWindowsPrefix: localPrefix,
			expected:         "",
		},
		{
			name:             "UNC share root without trailing file",
			windowsPath:      `\\SERVER\VMShare`,
			smbWindowsPrefix: localPrefix,
			expected:         "/mnt/smb/hyperv-share/",
		},
		{
			name:             "local path still works when smbUrl is set",
			windowsPath:      `C:\Hyper-V\Virtual_Hard_Disks\vm2.vhdx`,
			smbWindowsPrefix: localPrefix,
			expected:         "/mnt/smb/hyperv-share/vm2.vhdx",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := client.mapWindowsPathToSMB(tc.windowsPath, tc.smbWindowsPrefix)
			if result != tc.expected {
				t.Errorf("Expected '%s', got '%s'", tc.expected, result)
			}
		})
	}
}

func TestFormatMAC(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"00155D010101", "00:15:5d:01:01:01"},
		{"00-15-5D-01-01-01", "00:15:5d:01:01:01"},
		{"00:15:5D:01:01:01", "00:15:5d:01:01:01"},
		{"short", "short"},
	}

	for _, tc := range tests {
		result := formatMAC(tc.input)
		if result != tc.expected {
			t.Errorf("formatMAC(%q) = %q, want %q", tc.input, result, tc.expected)
		}
	}
}

func TestListCluster_ClusterMode(t *testing.T) {
	md := &mockDriver{
		clusterData: &driver.ClusterData{Name: "cluster01", Domain: "lab.local"},
		clusterNodes: []driver.ClusterNodeData{
			{Name: "node-a", State: 0, Id: "id-a"},
			{Name: "node-b", State: 0, Id: "id-b"},
		},
	}
	client := &Client{driver: md, provider: newClusterProvider(), Log: testLogger()}

	cluster, err := client.ListCluster()
	if err != nil {
		t.Fatalf("ListCluster error: %v", err)
	}
	if cluster == nil {
		t.Fatal("Expected non-nil cluster")
	}
	if cluster.Name != "cluster01" {
		t.Errorf("Expected cluster name 'cluster01', got '%s'", cluster.Name)
	}
	if cluster.Domain != "lab.local" {
		t.Errorf("Expected domain 'lab.local', got '%s'", cluster.Domain)
	}
	if len(cluster.Nodes) != 2 {
		t.Fatalf("Expected 2 nodes, got %d", len(cluster.Nodes))
	}
	if cluster.Nodes[0] != "node-a" || cluster.Nodes[1] != "node-b" {
		t.Errorf("Unexpected node names: %v", cluster.Nodes)
	}
}

func TestListCluster_StandaloneReturnsNil(t *testing.T) {
	client := &Client{provider: newStandaloneProvider(), Log: testLogger()}

	cluster, err := client.ListCluster()
	if err != nil {
		t.Fatalf("ListCluster error: %v", err)
	}
	if cluster != nil {
		t.Error("Expected nil cluster for standalone provider")
	}
}

func TestListHosts_ClusterMode(t *testing.T) {
	computerInfoJSON := `{"CsDNSHostName":"node-a","CsDomain":"lab.local","CsNumberOfProcessors":2,"CsNumberOfLogicalProcessors":8,"OsTotalVisibleMemorySize":16777216}`
	md := &mockDriver{
		clusterData: &driver.ClusterData{Name: "cluster01", Domain: "lab.local"},
		clusterNodes: []driver.ClusterNodeData{
			{Name: "node-a", State: 0, Id: "id-a"},
		},
		runOnNodeFn: func(command, computerName string) (string, error) {
			return computerInfoJSON, nil
		},
	}
	client := &Client{driver: md, provider: newClusterProvider(), Log: testLogger()}

	hosts, err := client.ListHosts()
	if err != nil {
		t.Fatalf("ListHosts error: %v", err)
	}
	if len(hosts) != 1 {
		t.Fatalf("Expected 1 host, got %d", len(hosts))
	}
	if hosts[0].Name != "node-a" {
		t.Errorf("Expected host name 'node-a', got '%s'", hosts[0].Name)
	}
	if hosts[0].State != "Up" {
		t.Errorf("Expected state 'Up', got '%s'", hosts[0].State)
	}
	if hosts[0].CpuCount != 2 {
		t.Errorf("Expected 2 CPU sockets, got %d", hosts[0].CpuCount)
	}
	if hosts[0].CpuCores != 8 {
		t.Errorf("Expected 8 logical processors, got %d", hosts[0].CpuCores)
	}
	if hosts[0].MemoryMB != 16384 {
		t.Errorf("Expected 16384 MB memory, got %d", hosts[0].MemoryMB)
	}
	if hosts[0].ClusterName != "cluster01" {
		t.Errorf("Expected cluster 'cluster01', got '%s'", hosts[0].ClusterName)
	}
}

func TestListHosts_StandaloneReturnsNil(t *testing.T) {
	client := &Client{provider: newStandaloneProvider(), Log: testLogger()}

	hosts, err := client.ListHosts()
	if err != nil {
		t.Fatalf("ListHosts error: %v", err)
	}
	if hosts != nil {
		t.Error("Expected nil hosts for standalone provider")
	}
}

func TestGetClusterCache_Caching(t *testing.T) {
	callCount := 0
	md := &mockDriver{
		clusterData:  &driver.ClusterData{Name: "c1"},
		clusterNodes: []driver.ClusterNodeData{{Name: "n1", State: 0, Id: "1"}},
	}
	origGetCluster := md.GetCluster
	_ = origGetCluster
	client := &Client{driver: md, provider: newClusterProvider(), Log: testLogger()}

	// Wrap to count calls
	md2 := &countingMockDriver{mockDriver: md, getClusterCalls: &callCount}
	client.driver = md2

	cc1, err := client.getClusterCache()
	if err != nil {
		t.Fatal(err)
	}
	cc2, err := client.getClusterCache()
	if err != nil {
		t.Fatal(err)
	}
	if cc1 != cc2 {
		t.Error("Expected same cache object on second call")
	}
	if callCount != 1 {
		t.Errorf("Expected 1 GetClusterInfo call (cached), got %d", callCount)
	}

	client.InvalidateCycleCache()
	_, err = client.getClusterCache()
	if err != nil {
		t.Fatal(err)
	}
	if callCount != 2 {
		t.Errorf("Expected 2 GetClusterInfo calls after invalidation, got %d", callCount)
	}
}

// TestGetLocalComputerInfo_ConcurrentSafe calls getLocalComputerInfo from many
// goroutines simultaneously to verify there is no data race. Run with -race.
func TestGetLocalComputerInfo_ConcurrentSafe(t *testing.T) {
	var calls atomic.Int32
	expected := &driver.ComputerInfoData{DNSHostName: "HOST-01"}
	md := &mockDriver{
		computerInfoFn: func() (*driver.ComputerInfoData, error) {
			calls.Add(1)
			return expected, nil
		},
	}
	client := &Client{driver: md, Log: testLogger()}

	const goroutines = 20
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			info, err := client.getLocalComputerInfo()
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			if info == nil || info.DNSHostName != "HOST-01" {
				t.Errorf("unexpected info: %v", info)
			}
		}()
	}
	wg.Wait()

	if c := calls.Load(); c != 1 {
		t.Errorf("GetComputerInfo should be called exactly once, got %d", c)
	}

	// After InvalidateCycleCache, the next call should re-fetch.
	client.InvalidateCycleCache()
	info, err := client.getLocalComputerInfo()
	if err != nil {
		t.Fatalf("unexpected error after invalidation: %v", err)
	}
	if info.DNSHostName != "HOST-01" {
		t.Errorf("wrong hostname after invalidation: %s", info.DNSHostName)
	}
	if c := calls.Load(); c != 2 {
		t.Errorf("Expected 2 total GetComputerInfo calls after invalidation, got %d", c)
	}
}

func TestListVMs_Caching(t *testing.T) {
	domainCalls := 0
	md := &mockDriver{
		listAllDomainsFn: func() ([]driver.Domain, error) {
			domainCalls++
			return nil, nil
		},
	}
	client := &Client{driver: md, provider: newStandaloneProvider(), Log: testLogger()}

	_, err := client.ListVMs()
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.ListVMs()
	if err != nil {
		t.Fatal(err)
	}
	if domainCalls != 1 {
		t.Errorf("Expected 1 ListAllDomains call (cached), got %d", domainCalls)
	}

	client.InvalidateCycleCache()
	_, err = client.ListVMs()
	if err != nil {
		t.Fatal(err)
	}
	if domainCalls != 2 {
		t.Errorf("Expected 2 ListAllDomains calls after invalidation, got %d", domainCalls)
	}
}

func TestListNetworks_Caching(t *testing.T) {
	networkCalls := 0
	md := &mockDriver{
		listAllNetworksFn: func() ([]driver.Network, error) {
			networkCalls++
			return nil, nil
		},
	}
	client := &Client{driver: md, Log: testLogger()}

	_, err := client.ListNetworks()
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.ListNetworks()
	if err != nil {
		t.Fatal(err)
	}
	if networkCalls != 1 {
		t.Errorf("Expected 1 ListAllNetworks call (cached), got %d", networkCalls)
	}

	client.InvalidateCycleCache()
	_, err = client.ListNetworks()
	if err != nil {
		t.Fatal(err)
	}
	if networkCalls != 2 {
		t.Errorf("Expected 2 ListAllNetworks calls after invalidation, got %d", networkCalls)
	}
}

type countingMockDriver struct {
	*mockDriver
	getClusterCalls *int
}

func (c *countingMockDriver) GetClusterInfo() (*driver.ClusterInfoData, error) {
	*c.getClusterCalls++
	return c.mockDriver.GetClusterInfo()
}

func TestEnrichVMsWithOwnerNode(t *testing.T) {
	md := &mockDriver{
		clusterVMs: []driver.ClusterGroupData{
			{Name: "vm-web", OwnerNode: "node-a", State: 0, Id: "g1"},
			{Name: "vm-db", OwnerNode: "node-b", State: 0, Id: "g2"},
		},
	}
	client := &Client{driver: md, Log: testLogger()}

	vms := []types.VM{
		{Name: "vm-web"},
		{Name: "vm-db"},
		{Name: "vm-orphan"},
	}
	client.enrichVMsWithOwnerNode(vms)

	if vms[0].OwnerNode != "node-a" {
		t.Errorf("vm-web: expected OwnerNode 'node-a', got '%s'", vms[0].OwnerNode)
	}
	if !vms[0].IsClusterRole {
		t.Error("vm-web: expected IsClusterRole=true")
	}
	if vms[1].OwnerNode != "node-b" {
		t.Errorf("vm-db: expected OwnerNode 'node-b', got '%s'", vms[1].OwnerNode)
	}
	if !vms[1].IsClusterRole {
		t.Error("vm-db: expected IsClusterRole=true")
	}
	if vms[2].OwnerNode != "" {
		t.Errorf("vm-orphan: expected empty OwnerNode, got '%s'", vms[2].OwnerNode)
	}
	if vms[2].IsClusterRole {
		t.Error("vm-orphan: expected IsClusterRole=false")
	}
}

func TestCollectBatchVMDetails_MergedScript(t *testing.T) {
	// The merged BatchGetVMDetails returns HW + guest data in one call.
	mergedJSON := `{"vm-01":{"Security":{"TpmEnabled":true,"SecureBoot":true},"HasCheckpoint":false,"Disks":[{"Path":"C:\\disk.vhdx","Capacity":1000,"RCTEnabled":true}],"GuestOS":"RHEL 9","GuestNetworks":[{"MAC":"00155D010101","IPs":["10.0.0.1"],"Subnets":["255.255.255.0"],"DHCP":false,"GW":["10.0.0.1"],"DNS":["8.8.8.8"]}]}}`
	md := &mockDriver{
		runOnNodeFn: func(command, computerName string) (string, error) {
			return mergedJSON, nil
		},
	}
	client := &Client{driver: md, Log: testLogger()}

	result, vhdCollected, err := client.collectBatchVMDetails("node-a")
	if err != nil {
		t.Fatalf("collectBatchVMDetails error: %v", err)
	}
	if !vhdCollected {
		t.Error("real hardware values were read, expected vhdCollected=true")
	}
	vm, found := result["vm-01"]
	if !found {
		t.Fatal("vm-01 not found")
	}
	if !vm.Security.TpmEnabled {
		t.Error("Expected TpmEnabled=true")
	}
	if vm.GuestOS != "RHEL 9" {
		t.Errorf("Expected GuestOS 'RHEL 9', got '%s'", vm.GuestOS)
	}
	if len(vm.Disks) != 1 || vm.Disks[0].Capacity != 1000 {
		t.Error("Disk data not preserved")
	}
	if len(vm.GuestNetworks) != 1 || vm.GuestNetworks[0].MAC != "00155D010101" {
		t.Error("Guest network data not present")
	}
}

func TestCollectBatchVMDetails_FallbackToSplit(t *testing.T) {
	// If the merged script fails, fall back to split HW+Guest calls.
	// vm-02 exists only in the guest result: the hardware script skipped it,
	// so it must not be resurrected as a guest-only entry.
	hwJSON := `{"vm-01":{"Security":{"TpmEnabled":true,"SecureBoot":true},"HasCheckpoint":false,"Disks":[{"Path":"C:\\disk.vhdx","Capacity":1000,"RCTEnabled":true}]}}`
	guestJSON := `{"vm-01":{"GuestOS":"RHEL 9","GuestNetworks":[{"MAC":"00155D010101","IPs":["10.0.0.1"],"Subnets":["255.255.255.0"],"DHCP":false,"GW":["10.0.0.1"],"DNS":["8.8.8.8"]}]},"vm-02":{"GuestOS":"Microsoft Windows Server 2022"}}`
	callNum := 0
	md := &mockDriver{
		runOnNodeFn: func(command, computerName string) (string, error) {
			callNum++
			if callNum == 1 {
				return "", fmt.Errorf("merged script too large")
			}
			if callNum == 2 {
				return hwJSON, nil
			}
			return guestJSON, nil
		},
	}
	client := &Client{driver: md, Log: testLogger()}

	result, vhdCollected, err := client.collectBatchVMDetails("node-a")
	if err != nil {
		t.Fatalf("collectBatchVMDetails error: %v", err)
	}
	if !vhdCollected {
		t.Error("real hardware values were read, expected vhdCollected=true")
	}
	if result["vm-02"] != nil {
		t.Fatal("a VM absent from the hardware result must not be resurrected as guest-only")
	}
	vm := result["vm-01"]
	if !vm.Security.TpmEnabled {
		t.Error("Expected TpmEnabled=true from split fallback")
	}
	if vm.GuestOS != "RHEL 9" {
		t.Errorf("Expected GuestOS 'RHEL 9', got '%s'", vm.GuestOS)
	}
}

func TestCollectBatchVMDetails_SplitFallback_GuestFailure(t *testing.T) {
	// When merged fails and split HW succeeds but guest fails,
	// hardware data should still be returned.
	hwJSON := `{"vm-01":{"Security":{"TpmEnabled":false,"SecureBoot":false},"HasCheckpoint":true,"Disks":[]}}`
	callNum := 0
	md := &mockDriver{
		runOnNodeFn: func(command, computerName string) (string, error) {
			callNum++
			if callNum == 1 {
				return "", fmt.Errorf("merged script failed")
			}
			if callNum == 2 {
				return hwJSON, nil
			}
			return "", fmt.Errorf("WinRM timeout")
		},
	}
	client := &Client{driver: md, Log: testLogger()}

	result, vhdCollected, err := client.collectBatchVMDetails("")
	if err != nil {
		t.Fatalf("Expected no error when guest fails: %v", err)
	}
	if !vhdCollected {
		t.Error("the split hardware script reads real capacity/RCT, expected vhdCollected=true")
	}
	if result["vm-01"] == nil {
		t.Fatal("Expected hardware data even though guest failed")
	}
	if !result["vm-01"].HasCheckpoint {
		t.Error("Expected HasCheckpoint=true from hardware data")
	}
}

// The light script's security/capacity are placeholders: the cycle must
// report them as not collected.
func TestCollectBatchVMDetails_LightModeReportsPlaceholders(t *testing.T) {
	var ran string
	md := &mockDriver{
		runOnNodeFn: func(command, computerName string) (string, error) {
			ran = command
			return "{}", nil
		},
	}
	client := &Client{driver: md, Log: testLogger(), LightMode: true}

	_, vhdCollected, err := client.collectBatchVMDetails("")
	if err != nil {
		t.Fatalf("collectBatchVMDetails error: %v", err)
	}
	if !strings.Contains(ran, "Capacity=0") {
		t.Errorf("LightMode must run the light script (Capacity=0 marker), got %q", ran)
	}
	if vhdCollected {
		t.Error("light placeholders are not collected values, expected vhdCollected=false")
	}
}

func TestBuildGuestNetworks(t *testing.T) {
	cfgs := []guestNetCfg{
		{
			MAC:     "00155D010101",
			IPs:     []string{"192.168.1.10", "fe80::1"},
			Subnets: []string{"255.255.255.0", "64"},
			DHCP:    true,
			GW:      []string{"192.168.1.1", "fe80::gw"},
			DNS:     []string{"8.8.8.8", "2001:4860:4860::8888"},
		},
	}
	nics := []types.NIC{
		{Name: "nic-0", MAC: "00:15:5D:01:01:01", DeviceIndex: 0},
	}

	result := buildGuestNetworks(cfgs, nics)

	if len(result) != 2 {
		t.Fatalf("Expected 2 guest networks (one per IP), got %d", len(result))
	}

	ipv4 := result[0]
	if ipv4.IP != "192.168.1.10" {
		t.Errorf("Expected IPv4 '192.168.1.10', got '%s'", ipv4.IP)
	}
	if ipv4.MAC != "00:15:5d:01:01:01" {
		t.Errorf("Expected normalized MAC, got '%s'", ipv4.MAC)
	}
	if ipv4.Origin != "Dhcp" {
		t.Errorf("Expected origin 'Dhcp', got '%s'", ipv4.Origin)
	}
	if ipv4.PrefixLength != 24 {
		t.Errorf("Expected prefix 24, got %d", ipv4.PrefixLength)
	}
	if ipv4.Gateway != "192.168.1.1" {
		t.Errorf("Expected gateway '192.168.1.1', got '%s'", ipv4.Gateway)
	}
	if len(ipv4.DNS) != 1 || ipv4.DNS[0] != "8.8.8.8" {
		t.Errorf("Expected IPv4 DNS [8.8.8.8], got %v", ipv4.DNS)
	}

	ipv6 := result[1]
	if ipv6.IP != "fe80::1" {
		t.Errorf("Expected IPv6 'fe80::1', got '%s'", ipv6.IP)
	}
	if ipv6.PrefixLength != 64 {
		t.Errorf("Expected prefix 64, got %d", ipv6.PrefixLength)
	}
}

func TestBuildGuestNetworks_DashedMAC(t *testing.T) {
	cfgs := []guestNetCfg{
		{MAC: "00-15-5D-01-01-01", IPs: []string{"10.0.0.1"}, Subnets: []string{"255.255.255.0"}},
	}
	result := buildGuestNetworks(cfgs, nil)
	if len(result) != 1 {
		t.Fatalf("Expected 1 result, got %d", len(result))
	}
	if result[0].MAC != "00:15:5d:01:01:01" {
		t.Errorf("Expected colon-separated MAC from dashed input, got '%s'", result[0].MAC)
	}
}

func TestBuildGuestNetworks_Empty(t *testing.T) {
	result := buildGuestNetworks(nil, nil)
	if len(result) != 0 {
		t.Errorf("Expected empty result, got %d entries", len(result))
	}
}

func TestApplyClusterTo(t *testing.T) {
	cluster := &types.Cluster{
		Name:   "cluster01",
		Domain: "lab.local",
		Nodes:  []string{"node-a", "node-b"},
	}
	m := &model.Cluster{}
	applyClusterTo(cluster, m)

	if m.ID != "cluster01" || m.Name != "cluster01" {
		t.Errorf("Expected ID/Name 'cluster01', got '%s'/'%s'", m.ID, m.Name)
	}
	if m.Domain != "lab.local" {
		t.Errorf("Expected Domain 'lab.local', got '%s'", m.Domain)
	}
	if len(m.Nodes) != 2 {
		t.Fatalf("Expected 2 node refs, got %d", len(m.Nodes))
	}
	if m.Nodes[0].Kind != model.HostKind || m.Nodes[0].ID != "node-a" {
		t.Errorf("Node[0] = %+v, want Kind=%s ID=node-a", m.Nodes[0], model.HostKind)
	}
	if m.Nodes[1].ID != "node-b" {
		t.Errorf("Node[1].ID = '%s', want 'node-b'", m.Nodes[1].ID)
	}
}

func TestApplyHostTo(t *testing.T) {
	host := &types.Host{
		ID:          "id-a",
		Name:        "node-a",
		State:       "Up",
		ClusterName: "cluster01",
		CpuCount:    2,
		CpuCores:    16,
		MemoryMB:    32768,
	}
	m := &model.Host{}
	applyHostTo(host, m)

	if m.ID != "node-a" || m.Name != "node-a" {
		t.Errorf("Expected ID/Name 'node-a', got '%s'/'%s'", m.ID, m.Name)
	}
	if m.State != "Up" {
		t.Errorf("Expected State 'Up', got '%s'", m.State)
	}
	if m.Cluster != "cluster01" {
		t.Errorf("Expected Cluster 'cluster01', got '%s'", m.Cluster)
	}
	if m.CpuSockets != 2 {
		t.Errorf("Expected CpuSockets 2, got %d", m.CpuSockets)
	}
	if m.CpuCores != 16 {
		t.Errorf("Expected CpuCores 16, got %d", m.CpuCores)
	}
	expectedMemBytes := int64(32768) * 1024 * 1024
	if m.MemoryBytes != expectedMemBytes {
		t.Errorf("Expected MemoryBytes %d, got %d", expectedMemBytes, m.MemoryBytes)
	}
}

// mockNetwork implements driver.Network for tests.
type mockNetwork struct {
	uuid       string
	name       string
	switchType string
}

func (n *mockNetwork) GetName() (string, error)       { return n.name, nil }
func (n *mockNetwork) GetUUIDString() (string, error) { return n.uuid, nil }
func (n *mockNetwork) GetSwitchType() (string, error) { return n.switchType, nil }
func (n *mockNetwork) Free() error                    { return nil }

func TestListNetworks_ClusterCollectsRemoteSwitches(t *testing.T) {
	localSwitch := &mockNetwork{uuid: "local-uuid-1", name: "Lab-External", switchType: "External"}
	remoteJSON := `[{"Id":"remote-uuid-1","Name":"LabSwitch","SwitchType":1}]`

	md := &mockDriver{
		networks: []driver.Network{localSwitch},
		computerInfo: &driver.ComputerInfoData{
			DNSHostName: "WIN-LOCAL",
		},
		clusterData: &driver.ClusterData{Name: "cluster01"},
		clusterNodes: []driver.ClusterNodeData{
			{Name: "WIN-LOCAL", State: driver.ClusterNodeStateUp, Id: "1"},
			{Name: "HV-NODE02", State: driver.ClusterNodeStateUp, Id: "2"},
		},
		runOnNodeFn: func(command, computerName string) (string, error) {
			if computerName == "HV-NODE02" {
				return remoteJSON, nil
			}
			return "", nil
		},
	}

	client := &Client{driver: md, provider: newClusterProvider(), Log: testLogger()}
	networks, err := client.ListNetworks()
	if err != nil {
		t.Fatalf("ListNetworks error: %v", err)
	}

	if len(networks) != 2 {
		t.Fatalf("Expected 2 networks (local + remote), got %d", len(networks))
	}

	found := false
	for _, n := range networks {
		if n.UUID == "remote-uuid-1" && n.Name == "LabSwitch" {
			found = true
			if n.SwitchType != "Internal" {
				t.Errorf("Expected SwitchType 'Internal', got '%s'", n.SwitchType)
			}
		}
	}
	if !found {
		t.Error("Remote LabSwitch not found in combined network list")
	}
}

func TestListNetworks_ClusterDeduplicatesSharedSwitches(t *testing.T) {
	localSwitch := &mockNetwork{uuid: "shared-uuid", name: "Lab-External", switchType: "External"}
	// Remote node has the same switch (same UUID)
	remoteJSON := `[{"Id":"shared-uuid","Name":"Lab-External","SwitchType":2}]`

	md := &mockDriver{
		networks:     []driver.Network{localSwitch},
		computerInfo: &driver.ComputerInfoData{DNSHostName: "WIN-LOCAL"},
		clusterData:  &driver.ClusterData{Name: "cluster01"},
		clusterNodes: []driver.ClusterNodeData{
			{Name: "WIN-LOCAL", State: driver.ClusterNodeStateUp, Id: "1"},
			{Name: "HV-NODE02", State: driver.ClusterNodeStateUp, Id: "2"},
		},
		runOnNodeFn: func(command, computerName string) (string, error) {
			return remoteJSON, nil
		},
	}

	client := &Client{driver: md, provider: newClusterProvider(), Log: testLogger()}
	networks, err := client.ListNetworks()
	if err != nil {
		t.Fatalf("ListNetworks error: %v", err)
	}

	if len(networks) != 1 {
		t.Fatalf("Expected 1 network (deduped), got %d", len(networks))
	}
}

func TestListNetworks_StandaloneSkipsRemoteCollection(t *testing.T) {
	localSwitch := &mockNetwork{uuid: "local-uuid-1", name: "Default Switch", switchType: "Private"}

	md := &mockDriver{
		networks: []driver.Network{localSwitch},
		runOnNodeFn: func(command, computerName string) (string, error) {
			t.Error("RunOnNode should not be called in standalone mode")
			return "", nil
		},
	}

	client := &Client{driver: md, provider: newStandaloneProvider(), Log: testLogger()}
	networks, err := client.ListNetworks()
	if err != nil {
		t.Fatalf("ListNetworks error: %v", err)
	}

	if len(networks) != 1 {
		t.Fatalf("Expected 1 network, got %d", len(networks))
	}
}

func TestResolveNetworkUUID(t *testing.T) {
	networks := []types.Network{
		{UUID: "uuid-1", Name: "Lab-External"},
		{UUID: "uuid-2", Name: "LabSwitch"},
	}

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"exact match", "Lab-External", "uuid-1"},
		{"case insensitive", "lab-external", "uuid-1"},
		{"empty name returns empty", "", ""},
		{"not found returns empty", "NonExistent", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := resolveNetworkUUID(tc.input, "", networks)
			if result != tc.expected {
				t.Errorf("resolveNetworkUUID(%q) = %q, want %q", tc.input, result, tc.expected)
			}
		})
	}
}

func TestResolveNetworkUUID_NodeScoped(t *testing.T) {
	// Two nodes each have a switch named "LabSwitch" with different UUIDs.
	// "Lab-External" has the same UUID on both nodes (shared switch).
	networks := []types.Network{
		{UUID: "local-uuid", Name: "LabSwitch", OwnerNodes: []string{"NODE-01"}},
		{UUID: "remote-uuid", Name: "LabSwitch", OwnerNodes: []string{"NODE-02"}},
		{UUID: "shared-uuid", Name: "Lab-External", OwnerNodes: []string{"NODE-01", "NODE-02"}},
	}

	tests := []struct {
		name        string
		switchName  string
		vmOwnerNode string
		expected    string
	}{
		{
			name:        "VM on NODE-01 gets local UUID",
			switchName:  "LabSwitch",
			vmOwnerNode: "NODE-01",
			expected:    "local-uuid",
		},
		{
			name:        "VM on NODE-02 gets remote UUID",
			switchName:  "LabSwitch",
			vmOwnerNode: "NODE-02",
			expected:    "remote-uuid",
		},
		{
			name:        "node match is case-insensitive",
			switchName:  "LabSwitch",
			vmOwnerNode: "node-02",
			expected:    "remote-uuid",
		},
		{
			name:        "no node hint falls back to first name match",
			switchName:  "LabSwitch",
			vmOwnerNode: "",
			expected:    "local-uuid",
		},
		{
			name:        "VM on unknown node returns empty not wrong UUID",
			switchName:  "LabSwitch",
			vmOwnerNode: "NODE-99",
			expected:    "",
		},
		{
			name:        "shared switch resolves for VM on NODE-01",
			switchName:  "Lab-External",
			vmOwnerNode: "NODE-01",
			expected:    "shared-uuid",
		},
		{
			name:        "shared switch resolves for VM on NODE-02",
			switchName:  "Lab-External",
			vmOwnerNode: "NODE-02",
			expected:    "shared-uuid",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := resolveNetworkUUID(tc.switchName, tc.vmOwnerNode, networks)
			if result != tc.expected {
				t.Errorf("resolveNetworkUUID(%q, %q) = %q, want %q",
					tc.switchName, tc.vmOwnerNode, result, tc.expected)
			}
		})
	}
}

func TestResolveNetworkUUID_UnscopedFallback(t *testing.T) {
	// Simulates GetComputerInfo() failure: networks have empty OwnerNodes
	// but VMs still have OwnerNode from GetClusterVMGroups.
	networks := []types.Network{
		{UUID: "uuid-1", Name: "LabSwitch"},
		{UUID: "uuid-2", Name: "Lab-External"},
	}

	tests := []struct {
		name        string
		switchName  string
		vmOwnerNode string
		expected    string
	}{
		{
			name:        "unscoped network resolves even with known VM node",
			switchName:  "LabSwitch",
			vmOwnerNode: "NODE-01",
			expected:    "uuid-1",
		},
		{
			name:        "unscoped network resolves with unknown VM node",
			switchName:  "Lab-External",
			vmOwnerNode: "",
			expected:    "uuid-2",
		},
		{
			name:        "not found still returns empty",
			switchName:  "NoSuchSwitch",
			vmOwnerNode: "NODE-01",
			expected:    "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := resolveNetworkUUID(tc.switchName, tc.vmOwnerNode, networks)
			if result != tc.expected {
				t.Errorf("resolveNetworkUUID(%q, %q) = %q, want %q",
					tc.switchName, tc.vmOwnerNode, result, tc.expected)
			}
		})
	}
}

func TestMapSwitchType(t *testing.T) {
	tests := []struct {
		input    int
		expected string
	}{
		{0, "External"},
		{1, "Internal"},
		{2, "Private"},
		{99, "Unknown"},
	}
	for _, tc := range tests {
		result := mapSwitchType(tc.input)
		if result != tc.expected {
			t.Errorf("mapSwitchType(%d) = %q, want %q", tc.input, result, tc.expected)
		}
	}
}

func TestRefreshDispatch_FirstRefreshUsesSerial(t *testing.T) {
	c := &Collector{
		provider: newClusterProvider(),
	}
	// Before first refresh, firstRefreshDone should be false.
	if c.firstRefreshDone {
		t.Fatal("firstRefreshDone should start as false")
	}
	// After Reset(), flag should be cleared.
	c.firstRefreshDone = true
	c.Reset()
	if c.firstRefreshDone {
		t.Fatal("Reset() should clear firstRefreshDone")
	}
}

func TestDiskAdapter_PreservesCapacityInLightMode(t *testing.T) {
	// LightMode skips the per-disk capacity/RCT read: applyDiskTo keeps
	// the stored Capacity/RCT when the cycle reports them uncollected.
	existing := &model.Disk{
		Base:       model.Base{ID: "disk-1"},
		Capacity:   107374182400, // 100 GiB from full refresh
		RCTEnabled: true,
	}
	incoming := &types.Disk{
		ID:           "disk-1",
		WindowsPath:  `C:\VMs\disk-1.vhdx`,
		Capacity:     0,     // light placeholder
		RCTEnabled:   false, // light placeholder
		VHDCollected: false,
	}
	applyDiskTo(incoming, existing)

	if existing.Capacity != 107374182400 {
		t.Errorf("Capacity should be preserved, got %d", existing.Capacity)
	}
	if !existing.RCTEnabled {
		t.Error("RCTEnabled should be preserved")
	}
	if existing.WindowsPath != incoming.WindowsPath {
		t.Error("WindowsPath should be refreshed")
	}
}

func TestDiskAdapter_OverwritesWhenFullRefresh(t *testing.T) {
	existing := &model.Disk{
		Base:       model.Base{ID: "disk-1"},
		Capacity:   107374182400,
		RCTEnabled: true,
	}
	incoming := &types.Disk{
		ID:           "disk-1",
		WindowsPath:  `C:\VMs\disk-1.vhdx`,
		Capacity:     214748364800, // New capacity from Get-VHD
		RCTEnabled:   false,        // Changed
		VHDCollected: true,
	}
	applyDiskTo(incoming, existing)

	// Full refresh provides real values and is authoritative.
	if existing.Capacity != 214748364800 {
		t.Errorf("Capacity should be updated to new value, got %d", existing.Capacity)
	}
	if existing.RCTEnabled {
		t.Error("RCTEnabled should be updated to the collected value")
	}
}

// TestEnrichDiskCapacityFallbackMissingUNCDisk tests that missing UNC disks
// use the fallback host for capacity queries.
func TestEnrichDiskCapacityFallbackMissingUNCDisk(t *testing.T) {
	// Setup: Create a client with a mock driver that responds to fallback queries.
	client := &Client{
		driver: &mockDriver{
			computerInfo: &driver.ComputerInfoData{DNSHostName: "hyperv-host"},
			runOnNodeFn: func(command, computerName string) (string, error) {
				// Fallback query on hyperv-host should return the capacity
				if computerName == "hyperv-host" && strings.Contains(command, "Get-VHD") {
					return "1099511627776", nil // 1 TB
				}
				return "", nil
			},
		},
		vmCache: []types.VM{
			{
				UUID: "test-vm-uuid",
				Disks: []types.Disk{
					{
						WindowsPath: "\\\\smb-server\\share\\disk1.vhdx",
						Capacity:    0, // Missing from per-node batch
					},
				},
			},
		},
		vmCached: true,
		Log:      testLogger(),
	}

	// Act: EnrichDiskCapacity should query the fallback host for the missing UNC disk
	err := client.EnrichDiskCapacity()
	if err != nil {
		t.Fatalf("EnrichDiskCapacity failed: %v", err)
	}

	// Assert: The disk capacity should be populated from the fallback host
	if client.vmCache[0].Disks[0].Capacity != 1099511627776 {
		t.Errorf("Expected capacity 1099511627776, got %d", client.vmCache[0].Disks[0].Capacity)
	}
}

// TestEnrichDiskCapacityFallbackZeroCapacity tests that UNC disks with zero
// capacity from the per-node batch are retried through the fallback host.
func TestEnrichDiskCapacityFallbackZeroCapacity(t *testing.T) {
	fallbackHostQueried := false
	diskPath := "\\\\smb-server\\share\\disk1.vhdx"

	client := &Client{
		driver: &mockDriver{
			computerInfo: &driver.ComputerInfoData{DNSHostName: "hyperv-host"},
			runOnNodeFn: func(command, computerName string) (string, error) {
				// Simulate per-node batch returning the disk with zero capacity
				if command == ps.BatchGetVHDCapacity {
					batchResult := map[string]vhdCapacity{
						diskPath: {Size: 0, RCTEnabled: false},
					}
					data, err := json.Marshal(batchResult)
					if err != nil {
						return "", err
					}
					return string(data), nil
				}

				// Track if fallback host (hyperv-host) is queried for disk capacity
				if computerName == "hyperv-host" && strings.Contains(command, "Get-VHD") {
					fallbackHostQueried = true
					return "2199023255552", nil // 2 TB from fallback
				}
				return "", nil
			},
		},
		vmCache: []types.VM{
			{
				UUID:      "test-vm-uuid",
				OwnerNode: "node-a",
				Disks: []types.Disk{
					{
						WindowsPath: diskPath,
						Capacity:    0, // Will be populated by batch with zero, then retried by fallback
					},
				},
			},
		},
		vmCached: true,
		Log:      testLogger(),
	}

	err := client.EnrichDiskCapacity()
	if err != nil {
		t.Fatalf("EnrichDiskCapacity failed: %v", err)
	}

	// Verify fallback host was queried for the zero-capacity disk
	if !fallbackHostQueried {
		t.Error("Expected fallback host to be queried for zero-capacity disk")
	}

	// Verify capacity was updated from fallback response (not the batch's zero value)
	if client.vmCache[0].Disks[0].Capacity != 2199023255552 {
		t.Errorf("Expected capacity 2199023255552 from fallback, got %d", client.vmCache[0].Disks[0].Capacity)
	}
}

// TestEnrichDiskCapacitySkipsNonUNCDisk tests that missing non-UNC disks
// are not retried via the fallback host.
func TestEnrichDiskCapacitySkipsNonUNCDisk(t *testing.T) {
	fallbackCalled := false
	client := &Client{
		driver: &mockDriver{
			computerInfo: &driver.ComputerInfoData{DNSHostName: "hyperv-host"},
			runOnNodeFn: func(command, computerName string) (string, error) {
				// Track if fallback host is queried
				if computerName == "hyperv-host" {
					fallbackCalled = true
					return "1099511627776", nil
				}
				return "", nil
			},
		},
		vmCache: []types.VM{
			{
				UUID: "test-vm-uuid",
				Disks: []types.Disk{
					{
						WindowsPath: "C:\\Hyper-V\\Virtual Hard Disks\\disk1.vhdx", // Local path, not UNC
						Capacity:    0,
					},
				},
			},
		},
		vmCached: true,
		Log:      testLogger(),
	}

	err := client.EnrichDiskCapacity()
	if err != nil {
		t.Fatalf("EnrichDiskCapacity failed: %v", err)
	}

	// Fallback should NOT be called for non-UNC paths
	if fallbackCalled {
		t.Error("Fallback should not be used for non-UNC disk paths")
	}
	// Capacity should remain 0 (unchanged)
	if client.vmCache[0].Disks[0].Capacity != 0 {
		t.Errorf("Non-UNC disk capacity should remain 0, got %d", client.vmCache[0].Disks[0].Capacity)
	}
}

// TestEnrichDiskCapacitySkipsMissingDNSHostName tests that the fallback is
// skipped when DNSHostName cannot be determined.
func TestEnrichDiskCapacitySkipsMissingDNSHostName(t *testing.T) {
	client := &Client{
		driver: &mockDriver{
			computerInfo: &driver.ComputerInfoData{DNSHostName: ""}, // Empty hostname
		},
		vmCache: []types.VM{
			{
				UUID: "test-vm-uuid",
				Disks: []types.Disk{
					{
						WindowsPath: "\\\\smb-server\\share\\disk1.vhdx",
						Capacity:    0,
					},
				},
			},
		},
		vmCached: true,
		Log:      testLogger(),
	}

	err := client.EnrichDiskCapacity()
	if err != nil {
		t.Fatalf("EnrichDiskCapacity failed: %v", err)
	}

	// Capacity should remain 0 when fallback is skipped
	if client.vmCache[0].Disks[0].Capacity != 0 {
		t.Errorf("Capacity should remain 0 when fallback is skipped, got %d", client.vmCache[0].Disks[0].Capacity)
	}
}

// EnrichGuestInfo must keep GuestOS from healthy nodes when another node fails,
// so collectors can persist the partial cache.
func TestEnrichGuestInfoKeepsPartialSuccess(t *testing.T) {
	md := &mockDriver{
		runOnNodeFn: func(_, computerName string) (string, error) {
			switch computerName {
			case "node-ok":
				return `{"vm-ok":{"GuestOS":"Windows Server 2019"}}`, nil
			case "node-bad":
				return "", fmt.Errorf("winrm timeout")
			default:
				return "", fmt.Errorf("unexpected node %s", computerName)
			}
		},
	}
	client := &Client{
		driver:   md,
		provider: newClusterProvider(),
		vmCache: []types.VM{
			{Name: "vm-ok", UUID: "u1", PowerState: "On", OwnerNode: "node-ok"},
			{Name: "vm-bad", UUID: "u2", PowerState: "On", OwnerNode: "node-bad"},
		},
		vmCached: true,
		Log:      testLogger(),
	}

	err := client.EnrichGuestInfo()
	if err == nil {
		t.Fatal("expected error from failed node")
	}
	if client.vmCache[0].GuestOS != "Windows Server 2019" {
		t.Fatalf("healthy node GuestOS not kept in cache: got %q", client.vmCache[0].GuestOS)
	}
	if client.vmCache[1].GuestOS != "" {
		t.Fatalf("failed node should leave GuestOS empty, got %q", client.vmCache[1].GuestOS)
	}
}
