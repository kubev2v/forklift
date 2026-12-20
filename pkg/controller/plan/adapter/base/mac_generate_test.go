package base

import (
	"strings"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	planapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	webbase "github.com/kubev2v/forklift/pkg/controller/provider/web/base"
	"github.com/kubev2v/forklift/pkg/controller/provider/web/ocp"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	cnv "kubevirt.io/api/core/v1"
)

func TestDeriveLAAMac_IsLocallyAdministeredUnicast(t *testing.T) {
	mac := DeriveLAAMac("plan-uid", "vm-1", "00:50:56:83:25:47", 0)
	parts := strings.Split(mac, ":")
	if len(parts) != 6 {
		t.Fatalf("expected 6 octets, got %q", mac)
	}
	first := parts[0]
	// Last nibble of first octet must be 2, 6, a, or e (U/L set, I/G clear).
	last := first[len(first)-1]
	switch last {
	case '2', '6', 'a', 'e', 'A', 'E':
	default:
		t.Fatalf("first octet %q is not LAA unicast", first)
	}
}

func TestDeriveLAAMac_Deterministic(t *testing.T) {
	a := DeriveLAAMac("plan-uid", "vm-1", "aa:bb:cc:dd:ee:ff", 0)
	b := DeriveLAAMac("plan-uid", "vm-1", "aa:bb:cc:dd:ee:ff", 0)
	if a != b {
		t.Fatalf("expected deterministic MAC, got %q vs %q", a, b)
	}
	c := DeriveLAAMac("plan-uid", "vm-1", "aa:bb:cc:dd:ee:ff", 1)
	if a == c {
		t.Fatalf("attempt salt should change MAC")
	}
}

func TestAllocateUniqueMacs_AvoidsDestinationAndRetries(t *testing.T) {
	planUID := "plan-uid"
	vmID := "vm-1"
	src := "00:50:56:11:22:33"
	first := DeriveLAAMac(planUID, vmID, strings.ToLower(src), 0)
	dest := []DestinationVM{{Namespace: "ns", Name: "other", MACs: []string{first}}}

	remap, err := AllocateUniqueMacs(planUID, vmID, []string{src}, dest, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := remap[strings.ToLower(src)]
	if got == "" || strings.EqualFold(got, first) {
		t.Fatalf("expected retry away from conflicting MAC %q, got %q", first, got)
	}
}

func TestAllocateUniqueMacs_FailsAfterCap(t *testing.T) {
	planUID := "plan-uid"
	vmID := "vm-1"
	src := "00:50:56:11:22:33"
	var taken []string
	for attempt := 0; attempt < MaxMacAllocateAttempts; attempt++ {
		taken = append(taken, DeriveLAAMac(planUID, vmID, strings.ToLower(src), attempt))
	}
	dest := []DestinationVM{{Namespace: "ns", Name: "other", MACs: taken}}

	_, err := AllocateUniqueMacs(planUID, vmID, []string{src}, dest, nil)
	if err == nil {
		t.Fatal("expected error when all attempts conflict")
	}
}

func TestFormatMacRemap_Sorted(t *testing.T) {
	got := FormatMacRemap(map[string]string{
		"bb:bb:bb:bb:bb:bb": "02:00:00:00:00:02",
		"aa:aa:aa:aa:aa:aa": "02:00:00:00:00:01",
	})
	want := "aa:aa:aa:aa:aa:aa=02:00:00:00:00:01,bb:bb:bb:bb:bb:bb=02:00:00:00:00:02"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestMacRemapForPlan_OffReturnsNil(t *testing.T) {
	plan := &api.Plan{}
	remap, err := MacRemapForPlan(plan, nil, "vm", "vm", []string{"aa:bb:cc:dd:ee:ff"})
	if err != nil {
		t.Fatal(err)
	}
	if remap != nil {
		t.Fatalf("expected nil remap when flag off, got %v", remap)
	}
}

func TestParseMacRemap(t *testing.T) {
	got := ParseMacRemap("AA:BB:CC:DD:EE:FF=02:00:00:00:00:01, bb:bb:bb:bb:bb:bb=02:00:00:00:00:02")
	if got["aa:bb:cc:dd:ee:ff"] != "02:00:00:00:00:01" {
		t.Fatalf("got %v", got)
	}
	if got["bb:bb:bb:bb:bb:bb"] != "02:00:00:00:00:02" {
		t.Fatalf("got %v", got)
	}
}

func TestMacRemapForPlan_PersistsAcrossInventoryChange(t *testing.T) {
	src := "00:50:56:11:22:33"
	planUID := "persist-mac-remap-uid"
	hmacID := "uuid-1"
	persistID := "vm-1"

	p := &api.Plan{}
	p.UID = "persist-mac-remap-uid"
	p.Spec.RegenerateNicMacAddress = true
	statusVM := &planapi.VMStatus{}
	statusVM.ID = persistID
	p.Status.Migration.VMs = []*planapi.VMStatus{statusVM}

	emptyInv := &MockInventoryClient{
		ListFunc: func(obj interface{}, _ ...webbase.Param) error {
			*obj.(*[]ocp.VM) = nil
			return nil
		},
	}
	first, err := MacRemapForPlan(p, emptyInv, hmacID, persistID, []string{src})
	if err != nil {
		t.Fatal(err)
	}
	want := first[strings.ToLower(src)]
	if want == "" || statusVM.MacRemap == "" {
		t.Fatalf("expected allocation and status persist, remap=%v status=%q", first, statusVM.MacRemap)
	}

	// Drop the in-process memo so the next call must reuse Plan status.
	macRemapMemo.Delete(planUID + "|" + hmacID)

	conflictInv := &MockInventoryClient{
		ListFunc: func(obj interface{}, _ ...webbase.Param) error {
			*obj.(*[]ocp.VM) = []ocp.VM{{
				Resource: ocp.Resource{Namespace: "ns", Name: "other"},
				Object: cnv.VirtualMachine{
					ObjectMeta: meta.ObjectMeta{Name: "other", Namespace: "ns"},
					Spec: cnv.VirtualMachineSpec{
						Template: &cnv.VirtualMachineInstanceTemplateSpec{
							Spec: cnv.VirtualMachineInstanceSpec{
								Domain: cnv.DomainSpec{
									Devices: cnv.Devices{
										Interfaces: []cnv.Interface{{MacAddress: want}},
									},
								},
							},
						},
					},
				},
			}}
			return nil
		},
	}
	second, err := MacRemapForPlan(p, conflictInv, hmacID, persistID, []string{src})
	if err != nil {
		t.Fatal(err)
	}
	if got := second[strings.ToLower(src)]; got != want {
		t.Fatalf("expected persisted MAC %q, got %q", want, got)
	}
}

func TestMacRemapForPlan_CreatesStatusWhenMissing(t *testing.T) {
	src := "00:50:56:11:22:33"
	p := &api.Plan{}
	p.UID = "create-status-mac-remap-uid"
	p.Spec.RegenerateNicMacAddress = true

	emptyInv := &MockInventoryClient{
		ListFunc: func(obj interface{}, _ ...webbase.Param) error {
			*obj.(*[]ocp.VM) = nil
			return nil
		},
	}
	remap, err := MacRemapForPlan(p, emptyInv, "hmac-1", "vm-missing", []string{src})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Status.Migration.VMs) != 1 || p.Status.Migration.VMs[0].MacRemap == "" {
		t.Fatalf("expected stub status VM with MacRemap, got %+v", p.Status.Migration.VMs)
	}
	if got := remap[strings.ToLower(src)]; got == "" {
		t.Fatal("expected allocated MAC")
	}
	macRemapMemo.Delete(string(p.UID) + "|hmac-1")
	again, err := MacRemapForPlan(p, emptyInv, "hmac-1", "vm-missing", []string{src})
	if err != nil {
		t.Fatal(err)
	}
	if again[strings.ToLower(src)] != remap[strings.ToLower(src)] {
		t.Fatalf("status reuse mismatch: %q vs %q", again[strings.ToLower(src)], remap[strings.ToLower(src)])
	}
}

func TestMacRemapForPlan_MergesMissingSourceMACs(t *testing.T) {
	srcA := "00:50:56:11:22:33"
	srcB := "00:50:56:44:55:66"
	p := &api.Plan{}
	p.UID = "merge-missing-mac-uid"
	p.Spec.RegenerateNicMacAddress = true
	statusVM := &planapi.VMStatus{}
	statusVM.ID = "vm-1"
	p.Status.Migration.VMs = []*planapi.VMStatus{statusVM}

	emptyInv := &MockInventoryClient{
		ListFunc: func(obj interface{}, _ ...webbase.Param) error {
			*obj.(*[]ocp.VM) = nil
			return nil
		},
	}
	first, err := MacRemapForPlan(p, emptyInv, "hmac-1", "vm-1", []string{srcA})
	if err != nil {
		t.Fatal(err)
	}
	wantA := first[strings.ToLower(srcA)]
	if wantA == "" {
		t.Fatal("expected MAC for srcA")
	}

	merged, err := MacRemapForPlan(p, emptyInv, "hmac-1", "vm-1", []string{srcA, srcB})
	if err != nil {
		t.Fatal(err)
	}
	if got := merged[strings.ToLower(srcA)]; got != wantA {
		t.Fatalf("srcA mapping changed: got %q want %q", got, wantA)
	}
	if got := merged[strings.ToLower(srcB)]; got == "" {
		t.Fatal("expected newly allocated MAC for srcB")
	}
	if !strings.Contains(statusVM.MacRemap, strings.ToLower(srcB)+"=") {
		t.Fatalf("status missing srcB: %q", statusVM.MacRemap)
	}
}

func TestMacRemapForPlan_MemoHitReappliesStatus(t *testing.T) {
	src := "00:50:56:11:22:33"
	p := &api.Plan{}
	p.UID = "memo-reapply-uid"
	p.Spec.RegenerateNicMacAddress = true
	statusVM := &planapi.VMStatus{}
	statusVM.ID = "vm-1"
	p.Status.Migration.VMs = []*planapi.VMStatus{statusVM}

	emptyInv := &MockInventoryClient{
		ListFunc: func(obj interface{}, _ ...webbase.Param) error {
			*obj.(*[]ocp.VM) = nil
			return nil
		},
	}
	first, err := MacRemapForPlan(p, emptyInv, "hmac-1", "vm-1", []string{src})
	if err != nil {
		t.Fatal(err)
	}
	want := FormatMacRemap(first)

	// Simulate a later reconcile: Plan re-fetched without macRemap, memo still warm.
	statusVM.MacRemap = ""
	again, err := MacRemapForPlan(p, emptyInv, "hmac-1", "vm-1", []string{src})
	if err != nil {
		t.Fatal(err)
	}
	if FormatMacRemap(again) != want {
		t.Fatalf("memo remap mismatch: got %q want %q", FormatMacRemap(again), want)
	}
	if statusVM.MacRemap != want {
		t.Fatalf("expected status re-applied from memo, got %q", statusVM.MacRemap)
	}
}

func TestAllocateUniqueMacs_HonorsReserved(t *testing.T) {
	planUID := "plan-uid"
	vmID := "vm-1"
	src := "00:50:56:11:22:33"
	first := DeriveLAAMac(planUID, vmID, strings.ToLower(src), 0)
	remap, err := AllocateUniqueMacs(planUID, vmID, []string{src}, nil, []string{first})
	if err != nil {
		t.Fatal(err)
	}
	got := remap[strings.ToLower(src)]
	if got == "" || strings.EqualFold(got, first) {
		t.Fatalf("expected retry away from reserved %q, got %q", first, got)
	}
}

func TestMacRemapForPlan_ReservesSiblingMacs(t *testing.T) {
	srcB := "00:50:56:44:55:66"
	p := &api.Plan{}
	p.UID = "sibling-mac-remap-uid"
	p.Spec.RegenerateNicMacAddress = true
	hmacB := "hmac-b"
	attempt0 := DeriveLAAMac(string(p.UID), hmacB, strings.ToLower(srcB), 0)
	sibling := &planapi.VMStatus{}
	sibling.ID = "vm-a"
	sibling.MacRemap = FormatMacRemap(map[string]string{"aa:aa:aa:aa:aa:aa": attempt0})
	p.Status.Migration.VMs = []*planapi.VMStatus{sibling}

	emptyInv := &MockInventoryClient{
		ListFunc: func(obj interface{}, _ ...webbase.Param) error {
			*obj.(*[]ocp.VM) = nil
			return nil
		},
	}
	second, err := MacRemapForPlan(p, emptyInv, hmacB, "vm-b", []string{srcB})
	if err != nil {
		t.Fatal(err)
	}
	macB := second[strings.ToLower(srcB)]
	if macB == "" || strings.EqualFold(macB, attempt0) {
		t.Fatalf("expected sibling reserved MAC %q to be skipped, got %q", attempt0, macB)
	}
}

func TestFirstNonEmpty(t *testing.T) {
	if got := FirstNonEmpty("", "id-1"); got != "id-1" {
		t.Fatalf("got %q", got)
	}
}
