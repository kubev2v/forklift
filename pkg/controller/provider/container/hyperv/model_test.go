package hyperv

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kubev2v/forklift/pkg/lib/hyperv/driver"
	libmodel "github.com/kubev2v/forklift/pkg/lib/inventory/model"

	model "github.com/kubev2v/forklift/pkg/controller/provider/model/hyperv"
	types "github.com/kubev2v/forklift/pkg/controller/provider/model/hyperv/types"
)

func staticIPGuestNetworks() []model.GuestNetwork {
	return []model.GuestNetwork{{
		MAC:          "00:15:5d:01:01:01",
		IP:           "192.168.1.10",
		DeviceIndex:  0,
		Origin:       model.OriginManual,
		PrefixLength: 24,
		DNS:          []string{"8.8.8.8"},
		Gateway:      "192.168.1.1",
	}}
}

func storedVM() *model.VM {
	return &model.VM{
		Base:          model.Base{ID: "vm-1", Name: "old-name"},
		UUID:          "vm-1",
		PowerState:    "off",
		CpuCount:      2,
		MemoryMB:      4096,
		Firmware:      "uefi",
		GuestOS:       "Red Hat Enterprise Linux 9",
		GuestNetworks: staticIPGuestNetworks(),
		TpmEnabled:    true,
		SecureBoot:    true,
		HasCheckpoint: true,
		Host:          "node-a",
		NICs: []model.NIC{{
			Name:        "nic-1",
			MAC:         "00:15:5d:01:01:01",
			DeviceIndex: 0,
			Network:     model.Ref{Kind: "Network", ID: "net-1"},
		}},
		Networks: []model.Ref{{Kind: "Network", ID: "net-1"}},
		Disks: []model.Disk{
			{Base: model.Base{ID: "disk-1"}, Capacity: 107374182400, RCTEnabled: true},
		},
	}
}

// A powered-off VM reports no KVP data on any cycle; the stored guest data
// must survive (MTV-7051: it feeds V2V static IP preservation).
func TestApplyVMTo_GuestDataNotCollectedKeepsStored(t *testing.T) {
	m := storedVM()
	r := &types.VM{UUID: "vm-1", Name: "test-vm", GuestOS: "", GuestNetworks: nil,
		DisksCollected: true, NICsCollected: true, CheckpointCollected: true, SecurityCollected: true}

	applyVMTo(r, m)

	if m.GuestOS != "Red Hat Enterprise Linux 9" {
		t.Errorf("GuestOS should be preserved, got %q", m.GuestOS)
	}
	if !reflect.DeepEqual(m.GuestNetworks, staticIPGuestNetworks()) {
		t.Errorf("GuestNetworks should be preserved, got %+v", m.GuestNetworks)
	}
}

func TestApplyVMTo_GuestDataCollectedOverwrites(t *testing.T) {
	m := storedVM()
	fresh := []types.GuestNetwork{{MAC: "00:15:5d:02:02:02", IP: "192.168.1.20"}}
	r := &types.VM{UUID: "vm-1", Name: "test-vm", GuestOS: "Microsoft Windows Server 2022", GuestNetworks: fresh,
		DisksCollected: true, NICsCollected: true, CheckpointCollected: true, SecurityCollected: true}

	applyVMTo(r, m)

	if m.GuestOS != "Microsoft Windows Server 2022" {
		t.Errorf("GuestOS should be refreshed, got %q", m.GuestOS)
	}
	if !reflect.DeepEqual(m.GuestNetworks, []model.GuestNetwork{{MAC: "00:15:5d:02:02:02", IP: "192.168.1.20"}}) {
		t.Errorf("GuestNetworks should be refreshed, got %+v", m.GuestNetworks)
	}
}

// KVP reports GuestOS and GuestNetworks in separate queries: a running VM
// can report one without the other, and the unreported one must be kept.
func TestApplyVMTo_PartialGuestDataKeepsUnreportedField(t *testing.T) {
	t.Run("GuestOS reported, GuestNetworks not", func(t *testing.T) {
		m := storedVM()
		r := &types.VM{UUID: "vm-1", Name: "test-vm", GuestOS: "Microsoft Windows Server 2022",
			DisksCollected: true, NICsCollected: true, CheckpointCollected: true, SecurityCollected: true}

		applyVMTo(r, m)

		if m.GuestOS != "Microsoft Windows Server 2022" {
			t.Errorf("GuestOS should be refreshed, got %q", m.GuestOS)
		}
		if !reflect.DeepEqual(m.GuestNetworks, staticIPGuestNetworks()) {
			t.Errorf("GuestNetworks should be preserved, got %+v", m.GuestNetworks)
		}
	})
	t.Run("GuestNetworks reported, GuestOS not", func(t *testing.T) {
		m := storedVM()
		r := &types.VM{UUID: "vm-1", Name: "test-vm", GuestNetworks: []types.GuestNetwork{{MAC: "00:15:5d:03:03:03"}},
			DisksCollected: true, NICsCollected: true, CheckpointCollected: true, SecurityCollected: true}

		applyVMTo(r, m)

		if m.GuestOS != "Red Hat Enterprise Linux 9" {
			t.Errorf("GuestOS should be preserved, got %q", m.GuestOS)
		}
		if !reflect.DeepEqual(m.GuestNetworks, []model.GuestNetwork{{MAC: "00:15:5d:03:03:03"}}) {
			t.Errorf("GuestNetworks should be refreshed, got %+v", m.GuestNetworks)
		}
	})
}

// The light script hardcodes placeholder security and per-disk capacity/RCT;
// unreported values keep the stored values of the disk matched by ID.
func TestApplyVMTo_LightCycleKeepsSecurityAndDiskVHDData(t *testing.T) {
	m := storedVM()
	m.Disks = []model.Disk{
		{Base: model.Base{ID: "disk-1"}, Capacity: 107374182400, RCTEnabled: true},
		{Base: model.Base{ID: "disk-2"}, Capacity: 214748364800, RCTEnabled: false},
	}
	// Incoming order is reversed relative to stored: preservation must
	// match by ID, not by position.
	r := &types.VM{
		UUID: "vm-1", Name: "test-vm",
		TpmEnabled: false, SecureBoot: false,
		DisksCollected: true, NICsCollected: true, CheckpointCollected: true,
		Disks: []types.Disk{
			{ID: "disk-2", WindowsPath: `C:\VMs\disk-2.vhdx`, Capacity: 0, RCTEnabled: false},
			{ID: "disk-1", WindowsPath: `C:\VMs\disk-1.vhdx`, Capacity: 0, RCTEnabled: false},
			{ID: "disk-3", WindowsPath: `C:\VMs\disk-3.vhdx`, Capacity: 0, RCTEnabled: false},
		},
	}

	applyVMTo(r, m)

	if !m.TpmEnabled || !m.SecureBoot {
		t.Error("TpmEnabled/SecureBoot should be preserved on a light cycle")
	}
	if len(m.Disks) != 3 {
		t.Fatalf("expected 3 disks, got %d", len(m.Disks))
	}
	if m.Disks[0].ID != "disk-2" || m.Disks[0].Capacity != 214748364800 {
		t.Errorf("disk-2 should keep its stored capacity via ID matching, got %+v", m.Disks[0])
	}
	if m.Disks[1].ID != "disk-1" || m.Disks[1].Capacity != 107374182400 || !m.Disks[1].RCTEnabled {
		t.Errorf("disk-1 should keep its stored VHD data via ID matching, got %+v", m.Disks[1])
	}
	if m.Disks[2].Capacity != 0 || m.Disks[2].RCTEnabled {
		t.Errorf("disk-3 has no stored match, should stay as collected, got %+v", m.Disks[2])
	}
	if m.Disks[0].WindowsPath != `C:\VMs\disk-2.vhdx` {
		t.Error("disk list (paths) should be refreshed on a light cycle")
	}
}

// Disk list membership is authoritative even when VHD data was not collected.
func TestApplyVMTo_LightCycleDiskRemovalIsAuthoritative(t *testing.T) {
	m := storedVM()
	m.Disks = []model.Disk{
		{Base: model.Base{ID: "disk-1"}, Capacity: 107374182400, RCTEnabled: true},
		{Base: model.Base{ID: "disk-2"}, Capacity: 214748364800, RCTEnabled: false},
	}
	r := &types.VM{
		UUID: "vm-1", Name: "test-vm",
		DisksCollected: true, NICsCollected: true, CheckpointCollected: true,
		Disks: []types.Disk{
			{ID: "disk-1", WindowsPath: `C:\VMs\disk-1.vhdx`, Capacity: 0, RCTEnabled: false},
		},
	}

	applyVMTo(r, m)

	if len(m.Disks) != 1 || m.Disks[0].ID != "disk-1" {
		t.Fatalf("disk-2 should be removed from the list, got %+v", m.Disks)
	}
	if m.Disks[0].Capacity != 107374182400 || !m.Disks[0].RCTEnabled {
		t.Errorf("disk-1 should keep its stored VHD data, got %+v", m.Disks[0])
	}
}

// A full cycle is authoritative: real changes must overwrite stored values.
func TestApplyVMTo_FullCycleOverwritesSecurityAndDiskVHDData(t *testing.T) {
	m := storedVM()
	r := &types.VM{
		UUID: "vm-1", Name: "test-vm",
		TpmEnabled: false, SecureBoot: false,
		DisksCollected: true, NICsCollected: true, CheckpointCollected: true, SecurityCollected: true,
		Disks: []types.Disk{
			{ID: "disk-1", WindowsPath: `C:\VMs\disk-1.vhdx`, Capacity: 214748364800, RCTEnabled: false, VHDCollected: true},
		},
	}

	applyVMTo(r, m)

	if m.TpmEnabled || m.SecureBoot {
		t.Error("TpmEnabled/SecureBoot should reflect the full-cycle values")
	}
	if m.HasCheckpoint {
		t.Error("HasCheckpoint should reflect the full-cycle value")
	}
	if m.Disks[0].Capacity != 214748364800 || m.Disks[0].RCTEnabled {
		t.Errorf("disk VHD data should reflect the full-cycle values, got %+v", m.Disks[0])
	}
}

// A cycle that collected only some aspects applies what it has: disks and
// NICs collected during a fallback whose checkpoint query failed must reach
// a fresh record, while uncollected aspects keep stored values.
func TestApplyVMTo_PartialAspectsApplyIndependently(t *testing.T) {
	r := &types.VM{
		UUID:           "vm-1",
		Name:           "test-vm",
		Disks:          []types.Disk{{ID: "vm-1-disk-aa", WindowsPath: `C:\vms\os.vhdx`, VHDCollected: true}},
		NICs:           []types.NIC{{Name: "nic-1", MAC: "00155D000100"}},
		DisksCollected: true, NICsCollected: true,
	}
	m := &model.VM{}

	applyVMTo(r, m)

	if len(m.Disks) != 1 || m.Disks[0].ID != "vm-1-disk-aa" {
		t.Errorf("collected disks must apply to a fresh record, got %+v", m.Disks)
	}
	if len(m.NICs) != 1 || m.NICs[0].MAC != "00155D000100" {
		t.Errorf("collected NICs must apply to a fresh record, got %+v", m.NICs)
	}

	m = storedVM()
	applyVMTo(r, m)
	if !m.HasCheckpoint {
		t.Error("uncollected checkpoint must keep the stored value")
	}
}

// A node in circuit-breaker cooldown reports no details: everything
// detail-derived keeps the stored values, base fields still refresh.
func TestApplyVMTo_SkippedNodeKeepsDetailsButUpdatesBase(t *testing.T) {
	m := storedVM()
	r := &types.VM{
		UUID: "vm-1", Name: "test-vm", PowerState: "running",
		CpuCount: 4, MemoryMB: 8192, Firmware: "bios", OwnerNode: "node-b",
	}

	applyVMTo(r, m)

	if m.Name != "test-vm" || m.PowerState != "running" || m.CpuCount != 4 ||
		m.MemoryMB != 8192 || m.Firmware != "bios" || m.Host != "node-b" {
		t.Errorf("base fields should be refreshed, got %+v", m)
	}
	if !m.HasCheckpoint {
		t.Error("HasCheckpoint should be preserved when details were not collected")
	}
	if !reflect.DeepEqual(m.NICs, storedVM().NICs) {
		t.Errorf("NICs should be preserved when details were not collected, got %+v", m.NICs)
	}
	if !reflect.DeepEqual(m.Networks, storedVM().Networks) {
		t.Errorf("Networks should be preserved when details were not collected, got %+v", m.Networks)
	}
	if !reflect.DeepEqual(m.Disks, storedVM().Disks) {
		t.Errorf("Disks should be preserved when details were not collected, got %+v", m.Disks)
	}
}

type mockVMDomain struct {
	uuid string
	name string
}

func (d *mockVMDomain) GetName() (string, error)       { return d.name, nil }
func (d *mockVMDomain) GetUUIDString() (string, error) { return d.uuid, nil }
func (d *mockVMDomain) GetState() (driver.DomainState, int, error) {
	return driver.DOMAIN_SHUTOFF, 0, nil
}
func (d *mockVMDomain) GetInfo() (*driver.DomainInfo, error) {
	return &driver.DomainInfo{State: driver.DOMAIN_SHUTOFF, NrVirtCpu: 2, Memory: 4 * 1024 * 1024}, nil
}
func (d *mockVMDomain) GetGeneration() (int, error)          { return 1, nil }
func (d *mockVMDomain) GetDisks() ([]driver.DiskInfo, error) { return nil, nil }
func (d *mockVMDomain) GetNICs() ([]driver.NICInfo, error)   { return nil, nil }
func (d *mockVMDomain) GetComputerName() string              { return "" }
func (d *mockVMDomain) Shutdown(ctx context.Context) error   { return nil }
func (d *mockVMDomain) Free() error                          { return nil }

func newTestHyperVDB(t *testing.T) libmodel.DB {
	t.Helper()
	db := libmodel.New(filepath.Join(t.TempDir(), "test.db"), &model.VM{})
	if err := db.Open(true); err != nil {
		t.Fatalf("Open returned error: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(true) })
	return db
}

// End-to-end regression (MTV-7051): a full non-LightMode cycle for a
// powered-off VM must keep the stored guest data.
func TestVMAdapter_GetUpdates_PreservesGuestDataOutsideLightMode(t *testing.T) {
	const vmUUID = "11111111-1111-1111-1111-111111111111"

	db := newTestHyperVDB(t)

	existingGuestNetworks := staticIPGuestNetworks()
	seed := &model.VM{
		Base:          model.Base{ID: vmUUID, Name: "test-vm"},
		UUID:          vmUUID,
		GuestOS:       "Red Hat Enterprise Linux 9",
		GuestNetworks: existingGuestNetworks,
	}
	if err := db.Insert(seed); err != nil {
		t.Fatalf("failed to seed VM record: %v", err)
	}

	batchJSON := `{"test-vm":{"Security":{"TpmEnabled":false,"SecureBoot":false},"HasCheckpoint":false,"Disks":[],"GuestOS":"","GuestNetworks":null}}`
	md := &mockDriver{
		listAllDomainsFn: func() ([]driver.Domain, error) {
			return []driver.Domain{&mockVMDomain{uuid: vmUUID, name: "test-vm"}}, nil
		},
		runOnNodeFn: func(command, computerName string) (string, error) {
			return batchJSON, nil
		},
	}
	client := &Client{
		driver:    md,
		provider:  newStandaloneProvider(),
		Log:       testLogger(),
		LightMode: false,
	}

	ctx := &Context{client: client, db: db, log: testLogger(), ctx: context.Background()}
	adapter := &VMAdapter{}

	updates, err := adapter.GetUpdates(ctx)
	if err != nil {
		t.Fatalf("GetUpdates returned error: %v", err)
	}
	if len(updates) != 1 {
		t.Fatalf("expected 1 updater, got %d", len(updates))
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("db.Begin returned error: %v", err)
	}
	for _, u := range updates {
		if err := u(tx); err != nil {
			t.Fatalf("updater returned error: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("tx.Commit returned error: %v", err)
	}

	got := &model.VM{Base: model.Base{ID: vmUUID}}
	if err := db.Get(got); err != nil {
		t.Fatalf("db.Get returned error: %v", err)
	}

	if got.GuestOS != seed.GuestOS {
		t.Errorf("GuestOS should be preserved end-to-end, got %q, want %q", got.GuestOS, seed.GuestOS)
	}
	if !reflect.DeepEqual(got.GuestNetworks, existingGuestNetworks) {
		t.Errorf("GuestNetworks should be preserved end-to-end, got %+v, want %+v", got.GuestNetworks, existingGuestNetworks)
	}
}

// End-to-end regression for the light split fallback: when the light batch
// script fails and the split hardware script reads real capacity/RCT
// (LightMode initial staging), those values must reach the standalone disk
// records — the light script's placeholders are what LightMode gates out.
func TestDiskAdapter_LightSplitFallbackAppliesRealVHDValues(t *testing.T) {
	const vmUUID = "22222222-2222-2222-2222-222222222222"

	hardwareJSON := `{"test-vm":{"Security":{"TpmEnabled":false,"SecureBoot":false},"HasCheckpoint":false,"Disks":[{"Path":"C:\\\\VMs\\\\test-vm\\\\os.vhdx","Root":"C:\\\\VMs\\\\test-vm\\\\os.vhdx","Capacity":107374182400,"RCTEnabled":true,"CT":0,"CN":0,"CL":0}],"NICs":[]}}`
	md := &mockDriver{
		listAllDomainsFn: func() ([]driver.Domain, error) {
			return []driver.Domain{&mockVMDomain{uuid: vmUUID, name: "test-vm"}}, nil
		},
		runOnNodeFn: func(command, computerName string) (string, error) {
			switch {
			case strings.Contains(command, "Capacity=0"):
				// BatchGetVMDetailsLight: force the split fallback.
				return "", fmt.Errorf("light script failed")
			case strings.Contains(command, "Get-VMFirmware"):
				return hardwareJSON, nil
			}
			return "", nil
		},
	}
	client := &Client{
		driver:    md,
		provider:  newStandaloneProvider(),
		Log:       testLogger(),
		LightMode: true,
	}
	ctx := &Context{client: client, log: testLogger(), ctx: context.Background()}

	itr, err := (&DiskAdapter{}).List(ctx, nil)
	if err != nil {
		t.Fatalf("DiskAdapter.List returned error: %v", err)
	}
	object, hasNext := itr.Next()
	if !hasNext {
		t.Fatal("expected the disk record")
	}
	disk, ok := object.(*model.Disk)
	if !ok {
		t.Fatalf("expected *model.Disk, got %T", object)
	}
	if disk.Capacity != 107374182400 || !disk.RCTEnabled {
		t.Errorf("split-fallback hardware values must reach the disk record despite LightMode, got %+v", disk)
	}
}
