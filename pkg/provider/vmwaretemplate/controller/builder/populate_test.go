package builder

import (
	"fmt"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	"github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/provider/web/base"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

const (
	pvcAnnDiskSource      = "forklift.konveyor.io/disk-source"
	pvcAnnDiskIndex       = "forklift.konveyor.io/disk-index"
	snapshotSuffixFixture = "[ds] vm/disk-000001.vmdk"
)

func testPlan(mut ...func(*api.Plan)) *api.Plan {
	p := &api.Plan{
		ObjectMeta: meta.ObjectMeta{Name: "plan-1"},
		Spec: api.PlanSpec{
			TargetNamespace: "target-ns",
			TargetLabels:    map[string]string{"env": "prod"},
			TargetNodeSelector: map[string]string{
				"disktype": "ssd",
			},
			VMs: []plan.VM{
				{Ref: ref.Ref{ID: "vm-1", Name: "source-name"}},
			},
		},
		Status: api.PlanStatus{},
	}
	for _, m := range mut {
		m(p)
	}
	return p
}

func testVM() *model.VM {
	return &model.VM{
		VM1: model.VM1{
			VM0: model.VM0{
				ID:   "vm-1",
				Name: "source-name",
			},
			IsTemplate: true,
			Host:       "host-1",
			Disks: []vsphere.Disk{
				{Key: 2000, File: "[ds] vm/root.vmdk", Capacity: 10 << 30, Bus: vsphere.SCSI, ControllerKey: 100, UnitNumber: 0},
				{Key: 2001, File: "[ds] vm/data.vmdk", Capacity: 20 << 30, Bus: vsphere.SATA, ControllerKey: 101, UnitNumber: 0},
			},
		},
		Firmware:       "efi",
		SecureBoot:     true,
		TpmEnabled:     true,
		CpuCount:       4,
		CoresPerSocket: 2,
		MemoryMB:       8192,
		GuestName:      "Red Hat Enterprise Linux 9 (64-bit)",
		GuestID:        "rhel9_64Guest",
		NICs: []vsphere.NIC{
			{Network: vsphere.Ref{Kind: "Network", ID: "net-src-1"}, MAC: "00:50:56:aa:bb:cc", DeviceKey: 4000, StartConnected: true},
		},
		GuestNetworks: []vsphere.GuestNetwork{},
		Tags: []vsphere.Tag{
			{ID: "tag-1", Name: "linux", Description: "Linux machines", CategoryID: "cat"},
		},
	}
}

func testPVCs() []*core.PersistentVolumeClaim {
	mk := func(name, source string, index int) *core.PersistentVolumeClaim {
		return &core.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{
				Name:      name,
				Namespace: "target-ns",
				Annotations: map[string]string{
					pvcAnnDiskSource: source,
					pvcAnnDiskIndex:  fmt.Sprintf("%d", index),
				},
			},
		}
	}
	return []*core.PersistentVolumeClaim{
		mk("pvc-root", "[ds] vm/root.vmdk", 0),
		mk("pvc-data", "[ds] vm/data.vmdk", 1),
	}
}

func testStatus() *plan.VMStatus {
	return &plan.VMStatus{
		VM: plan.VM{
			Ref: ref.Ref{ID: "vm-1", Name: "source-name"},
		},
	}
}

func TestPopulate_Basic(t *testing.T) {
	info, err := Populate(testVM(), testStatus(), testPlan(), testPVCs(), Options{MigrationUID: "mig-1"})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}

	if info.Name != "source-name" {
		t.Errorf("name = %q, want source-name", info.Name)
	}
	if info.Namespace != "target-ns" {
		t.Errorf("namespace = %q, want target-ns", info.Namespace)
	}
	if info.SourceKind != "template" {
		t.Errorf("sourceKind = %q, want template", info.SourceKind)
	}
	if info.SourceProvider != "vsphere" {
		t.Errorf("sourceProvider = %q, want vsphere", info.SourceProvider)
	}
	if info.Migration != "mig-1" {
		t.Errorf("migration = %q, want mig-1", info.Migration)
	}
	if info.Firmware != "uefi" || !info.SecureBoot {
		t.Errorf("firmware=%q secureBoot=%v, want uefi/true", info.Firmware, info.SecureBoot)
	}
	if !info.TPM {
		t.Error("TPM not propagated")
	}
	if info.VCPUs != 4 || info.CoresPerSocket != 2 || info.Sockets != 2 || info.MemoryMiB != 8192 {
		t.Errorf("cpu/memory = %d/%d/%d/%d, want 4/2/2/8192", info.VCPUs, info.CoresPerSocket, info.Sockets, info.MemoryMiB)
	}
	if info.GuestOS != "Red Hat Enterprise Linux 9 (64-bit)" || info.GuestID != "rhel9_64Guest" {
		t.Errorf("guest = %q/%q", info.GuestOS, info.GuestID)
	}
}

func TestPopulate_DisksAndBootOrder(t *testing.T) {
	info, err := Populate(testVM(), testStatus(), testPlan(), testPVCs(), Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if len(info.Disks) != 2 {
		t.Fatalf("disks = %d, want 2", len(info.Disks))
	}
	// SortedDisksAsVmware: SATA before SCSI.
	if info.Disks[0].PVCName != "pvc-data" || info.Disks[1].PVCName != "pvc-root" {
		t.Errorf("pvc mapping = %q, %q", info.Disks[0].PVCName, info.Disks[1].PVCName)
	}
	// Boot disk defaults to first disk in the sorted order (index 0).
	if info.Disks[0].BootOrder != 1 {
		t.Errorf("boot disk = %+v, want bootOrder 1", info.Disks[0])
	}
	if info.Disks[1].BootOrder != 0 {
		t.Errorf("non-boot disk = %+v, want bootOrder 0", info.Disks[1])
	}
	if len(info.BootOrder) != 1 || info.BootOrder[0].Name != info.Disks[0].Name {
		t.Errorf("bootOrder = %+v", info.BootOrder)
	}
	if info.PVCNames[0] != info.Disks[0].PVCName || info.PVCNames[1] != info.Disks[1].PVCName {
		t.Errorf("pvcNames = %v", info.PVCNames)
	}
}

func TestPopulate_StorageClassCarriedToDataVolumes(t *testing.T) {
	pvcs := testPVCs()
	pvcs[0].Spec.StorageClassName = ptr.To("mapped-class")
	pvcs[1].Spec.StorageClassName = ptr.To("")

	info, err := Populate(testVM(), testStatus(), testPlan(func(p *api.Plan) {
		p.Spec.Type = api.MigrationTemplate
	}), pvcs, Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if len(info.DataVolumes) != 2 {
		t.Fatalf("dataVolumes = %d, want 2", len(info.DataVolumes))
	}
	for _, dv := range info.DataVolumes {
		if dv.SourcePVC == "pvc-root" && dv.StorageClass != "mapped-class" {
			t.Errorf("storageClass = %q, want mapped-class", dv.StorageClass)
		}
		if dv.SourcePVC == "pvc-data" && dv.StorageClass != "" {
			t.Errorf("storageClass = %q, want empty", dv.StorageClass)
		}
	}
}

func TestPopulate_DiskCapacityRoundUp(t *testing.T) {
	vm := testVM()
	vm.Disks = []vsphere.Disk{
		{Key: 1, File: "[ds] vm/only.vmdk", Capacity: (3 << 30) + 1, Bus: vsphere.SCSI, ControllerKey: 100, UnitNumber: 0},
	}
	pvcs := []*core.PersistentVolumeClaim{
		{ObjectMeta: meta.ObjectMeta{Name: "pvc-only", Annotations: map[string]string{pvcAnnDiskSource: "[ds] vm/only.vmdk"}}},
	}
	info, err := Populate(vm, testStatus(), testPlan(), pvcs, Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if info.Disks[0].SizeGiB != 4 {
		t.Errorf("sizeGiB = %d, want 4 (ceil of 3GiB+1B)", info.Disks[0].SizeGiB)
	}
}

func TestPopulate_SnapshotSuffixTrimmedForPVCMatch(t *testing.T) {
	vm := testVM()
	vm.Disks = []vsphere.Disk{
		{Key: 1, File: snapshotSuffixFixture, Capacity: 1 << 30, Bus: vsphere.SCSI, ControllerKey: 100, UnitNumber: 0},
	}
	pvcs := []*core.PersistentVolumeClaim{
		{ObjectMeta: meta.ObjectMeta{Name: "pvc-src", Annotations: map[string]string{pvcAnnDiskSource: "[ds] vm/disk.vmdk"}}},
	}
	info, err := Populate(vm, testStatus(), testPlan(), pvcs, Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if info.Disks[0].PVCName != "pvc-src" {
		t.Errorf("pvc = %q, want pvc-src (snapshot suffix trimmed)", info.Disks[0].PVCName)
	}
}

func TestPopulate_MissingPVC(t *testing.T) {
	vm := testVM()
	vm.Disks = []vsphere.Disk{
		{Key: 1, File: "[ds] vm/orphan.vmdk", Capacity: 1 << 30, Bus: vsphere.SCSI, ControllerKey: 100, UnitNumber: 0},
	}
	if _, err := Populate(vm, testStatus(), testPlan(), nil, Options{}); err == nil {
		t.Fatal("expected error for unmappable disk")
	}
}

func TestPopulate_RootDiskFromPlan(t *testing.T) {
	p := testPlan(func(p *api.Plan) {
		p.Spec.VMs[0].RootDisk = "sda"
	})
	status := testStatus()
	info, err := Populate(testVM(), status, p, testPVCs(), Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	// Sorted order: data (sata, idx 0), root (scsi, idx 1). "sda" → idx 0.
	if info.Disks[0].BootOrder != 1 {
		t.Errorf("boot disk = %+v, want sorted[0] bootable (sda)", info.Disks[0])
	}
}

func TestPopulate_DetectedBootDisk(t *testing.T) {
	status := testStatus()
	detected := 1
	status.DetectedBootDisk = &detected
	info, err := Populate(testVM(), status, testPlan(), testPVCs(), Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if info.Disks[1].BootOrder != 1 {
		t.Errorf("boot disk = %+v, want sorted[1] with bootOrder 1", info.Disks[1])
	}
}

func TestPopulate_LabelsFromTags(t *testing.T) {
	info, err := Populate(testVM(), testStatus(), testPlan(), testPVCs(), Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	want := "vsphere.forklift.konveyor.io/linux"
	if info.Labels[want] != "Linux_machines" {
		t.Errorf("labels[%q] = %q, want %q", want, info.Labels[want], "Linux_machines")
	}
}

func TestPopulate_TagMappingDisabled(t *testing.T) {
	p := testPlan(func(p *api.Plan) {
		p.Spec.TagMapping = &api.TagMapping{Disabled: true}
	})
	info, err := Populate(testVM(), testStatus(), p, testPVCs(), Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if len(info.Labels) != 0 {
		t.Errorf("labels = %v, want empty when tag mapping disabled", info.Labels)
	}
}

func TestPopulate_TargetNameRename(t *testing.T) {
	status := testStatus()
	status.NewName = "renamed-template"
	info, err := Populate(testVM(), status, testPlan(), testPVCs(), Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if info.Name != "renamed-template" {
		t.Errorf("name = %q, want renamed-template", info.Name)
	}
	if info.Annotations[AnnDisplayName] != "source-name" {
		t.Errorf("display-name annotation = %q, want source-name", info.Annotations[AnnDisplayName])
	}
}

func TestPopulate_TagsInvalidValueSanitized(t *testing.T) {
	vm := testVM()
	vm.Tags = []vsphere.Tag{
		{Name: "bad tag!", Description: "a value with spaces and punctuation!!!"},
	}
	info, err := Populate(vm, testStatus(), testPlan(), testPVCs(), Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	for k, v := range info.Labels {
		if len(k) > 63 || len(v) > 63 {
			t.Errorf("unsanitized label %q=%q", k, v)
		}
	}
	want := "vsphere.forklift.konveyor.io/bad_tag"
	if _, ok := info.Labels[want]; !ok {
		t.Errorf("labels = %v, want key %q", info.Labels, want)
	}
}

func TestPopulate_AllCompatibilityBus(t *testing.T) {
	p := testPlan(func(p *api.Plan) {
		p.Spec.SkipGuestConversion = true
		p.Spec.UseCompatibilityMode = true
	})
	info, err := Populate(testVM(), testStatus(), p, testPVCs(), Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	for _, d := range info.Disks {
		if d.Bus != "sata" {
			t.Errorf("disk bus = %q, want sata in compatibility mode", d.Bus)
		}
	}
	for _, n := range info.NICs {
		if n.Model != "e1000e" {
			t.Errorf("nic model = %q, want e1000e in compatibility mode", n.Model)
		}
	}
	if info.Inputs[0].Bus != "usb" {
		t.Errorf("input bus = %q, want usb in compatibility mode", info.Inputs[0].Bus)
	}
}

func TestPopulate_TemplateStripsMacs(t *testing.T) {
	info, err := Populate(testVM(), testStatus(), testPlan(func(p *api.Plan) {
		p.Spec.Type = api.MigrationTemplate
	}), testPVCs(), Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if len(info.NICs) == 0 {
		t.Fatal("no NICs populated")
	}
	for _, nic := range info.NICs {
		if nic.Mac != "" {
			t.Errorf("nic %q carries source MAC %q; a template must not preserve it", nic.Name, nic.Mac)
		}
	}
}

func TestPopulate_NoNetworkMapDefaultsToPod(t *testing.T) {
	info, err := Populate(testVM(), testStatus(), testPlan(), testPVCs(), Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if len(info.NICs) != 1 || info.NICs[0].Network != "pod" {
		t.Errorf("nics = %+v, want single pod NIC", info.NICs)
	}
}

func TestPopulate_NetworkMapMultusAndIgnored(t *testing.T) {
	vm := testVM()
	vm.NICs = append(vm.NICs,
		vsphere.NIC{Network: vsphere.Ref{Kind: "Network", ID: "net-src-2"}, MAC: "00:50:56:dd:ee:ff", DeviceKey: 4001, StartConnected: true},
		vsphere.NIC{Network: vsphere.Ref{Kind: "Network", ID: "net-src-ignored"}, MAC: "00:50:56:11:22:33", DeviceKey: 4002, StartConnected: true},
	)
	p := testPlan(func(p *api.Plan) {
		p.Map.Network = &api.NetworkMap{
			Spec: api.NetworkMapSpec{
				Map: []api.NetworkPair{
					{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-src-1"}}, Destination: api.DestinationNetwork{Type: "pod"}},
					{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-src-2"}}, Destination: api.DestinationNetwork{Type: "multus", Namespace: "ns", Name: "nad"}},
					{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-src-ignored"}}, Destination: api.DestinationNetwork{Type: "ignored"}},
				},
			},
		}
	})
	vm.GuestNetworks = nil
	info, err := Populate(vm, testStatus(), p, testPVCs(), Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if len(info.NICs) != 2 {
		t.Fatalf("nics = %+v, want 2 (ignored skipped)", info.NICs)
	}
	if info.NICs[0].Network != "pod" {
		t.Errorf("nics[0].network = %q, want pod", info.NICs[0].Network)
	}
	if info.NICs[1].Network != "ns/nad" {
		t.Errorf("nics[1].network = %q, want ns/nad", info.NICs[1].Network)
	}
}

func TestPopulate_NilInventoryWithNetworkMap(t *testing.T) {
	p := testPlan(func(p *api.Plan) {
		p.Map.Network = &api.NetworkMap{
			Spec: api.NetworkMapSpec{
				Map: []api.NetworkPair{
					{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-src-1"}}, Destination: api.DestinationNetwork{Type: "pod"}},
				},
			},
		}
	})
	info, err := Populate(testVM(), testStatus(), p, testPVCs(), Options{})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if len(info.NICs) != 1 || info.NICs[0].Network != "pod" {
		t.Errorf("nics = %+v, want pod via direct ID match", info.NICs)
	}
}

func TestPopulate_MissingInventoryNetworkLookupFails(t *testing.T) {
	p := testPlan(func(p *api.Plan) {
		p.Map.Network = &api.NetworkMap{
			Spec: api.NetworkMapSpec{
				Map: []api.NetworkPair{
					{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-src-1"}}, Destination: api.DestinationNetwork{Type: "pod"}},
				},
			},
		}
	})
	_, err := Populate(testVM(), testStatus(), p, testPVCs(), Options{Inventory: &fakeInventory{err: base.NotFoundError{}}})
	if err == nil {
		t.Fatal("expected error when source network lookup fails")
	}
}

type fakeInventory struct {
	networks map[string]model.Network
	err      error
}

func (f *fakeInventory) Find(resource interface{}, r ref.Ref) error {
	if f.err != nil {
		return f.err
	}
	switch res := resource.(type) {
	case *model.Network:
		if n, ok := f.networks[r.ID]; ok {
			*res = n
			return nil
		}
		return base.NotFoundError{}
	default:
		return base.NotFoundError{}
	}
}

func (f *fakeInventory) Finder() base.Finder { return nil }
func (f *fakeInventory) Get(resource interface{}, id string) error {
	return base.NotFoundError{}
}
func (f *fakeInventory) List(list interface{}, param ...base.Param) error {
	return base.NotFoundError{}
}
func (f *fakeInventory) Watch(resource interface{}, h base.EventHandler) (*base.Watch, error) {
	return nil, base.NotFoundError{}
}
func (f *fakeInventory) VM(ref *base.Ref) (interface{}, error) {
	return nil, base.NotFoundError{}
}
func (f *fakeInventory) Workload(ref *base.Ref) (interface{}, error) {
	return nil, base.NotFoundError{}
}
func (f *fakeInventory) Network(ref *base.Ref) (interface{}, error) {
	return nil, base.NotFoundError{}
}
func (f *fakeInventory) Storage(ref *base.Ref) (interface{}, error) {
	return nil, base.NotFoundError{}
}
func (f *fakeInventory) Host(ref *base.Ref) (interface{}, error) {
	return nil, base.NotFoundError{}
}

var _ = plan.VMStatus{}

func TestPopulate_TemplateDataVolumes(t *testing.T) {
	info, err := Populate(testVM(), testStatus(), testPlan(func(p *api.Plan) {
		p.Spec.Type = api.MigrationTemplate
	}), testPVCs(), Options{MigrationUID: "mig-1"})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if len(info.DataVolumes) != 2 {
		t.Fatalf("dataVolumes = %d, want 2", len(info.DataVolumes))
	}
	for i, dv := range info.DataVolumes {
		if dv.Name != "${NAME}-"+info.Disks[i].Name {
			t.Errorf("dv[%d].Name = %q", i, dv.Name)
		}
		if dv.SourcePVC != info.Disks[i].PVCName {
			t.Errorf("dv[%d].SourcePVC = %q, want %q", i, dv.SourcePVC, info.Disks[i].PVCName)
		}
	}
}

func TestPopulate_MultusNADNamedPodIsQualified(t *testing.T) {
	vm := testVM()
	vm.NICs[0].Network = vsphere.Ref{Kind: "Network", ID: "net-pod-nad"}
	p := testPlan(func(p *api.Plan) {
		p.Map.Network = &api.NetworkMap{
			Spec: api.NetworkMapSpec{
				Map: []api.NetworkPair{
					{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-pod-nad"}}, Destination: api.DestinationNetwork{Type: "multus", Namespace: "target-ns", Name: "pod"}},
				},
			},
		}
	})
	info, err := Populate(vm, testStatus(), p, testPVCs(), Options{MigrationUID: "mig-1"})
	if err != nil {
		t.Fatalf("populate: %v", err)
	}
	if len(info.NICs) != 1 {
		t.Fatalf("nics = %d, want 1", len(info.NICs))
	}
	if info.NICs[0].Network != "target-ns/pod" {
		t.Errorf("network = %q, want target-ns/pod (qualified, not the pod-network sentinel)", info.NICs[0].Network)
	}
}
