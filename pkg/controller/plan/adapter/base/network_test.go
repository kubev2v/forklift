package base

import (
	"context"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	"github.com/kubev2v/forklift/pkg/settings"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestValidatePodNetworkDuplicates_NilNetworkMap(t *testing.T) {
	if ValidatePodNetworkDuplicates(nil, nil) {
		t.Error("nil map should return false")
	}
}

func TestValidatePodNetworkDuplicates_NoNICs(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{}}}
	if ValidatePodNetworkDuplicates(nil, nm) {
		t.Error("empty NIC list should find no duplicates")
	}
}

func TestValidatePodNetworkDuplicates_SinglePod(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{Type: "pod"}}, Destination: api.DestinationNetwork{Type: Pod}},
	}}}
	nicRefs := []ref.Ref{{Type: "pod"}}
	if ValidatePodNetworkDuplicates(nicRefs, nm) {
		t.Error("single pod NIC should find no duplicates")
	}
}

func TestValidatePodNetworkDuplicates_DuplicatePod(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{Type: "pod"}}, Destination: api.DestinationNetwork{Type: Pod}},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Pod}},
	}}}
	nicRefs := []ref.Ref{{Type: "pod"}, {ID: "net-1"}}
	if !ValidatePodNetworkDuplicates(nicRefs, nm) {
		t.Error("two NICs mapped to pod should detect duplicate")
	}
}

func TestValidatePodNetworkDuplicates_SameNADAllowed(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
	}}}
	nicRefs := []ref.Ref{{ID: "net-1"}, {ID: "net-1"}}
	if ValidatePodNetworkDuplicates(nicRefs, nm) {
		t.Error("duplicate NAD on same source should not be flagged")
	}
}

func TestValidatePodNetworkDuplicates_DistinctNADs(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-2"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-b"}},
	}}}
	nicRefs := []ref.Ref{{ID: "net-1"}, {ID: "net-2"}}
	if ValidatePodNetworkDuplicates(nicRefs, nm) {
		t.Error("distinct NADs should find no pod duplicates")
	}
}

func TestValidatePodNetworkDuplicates_UnmappedNICIgnored(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
	}}}
	nicRefs := []ref.Ref{{ID: "net-1"}, {ID: "net-999"}}
	if ValidatePodNetworkDuplicates(nicRefs, nm) {
		t.Error("unmapped NIC should be ignored")
	}
}

func TestValidatePodNetworkDuplicates_MultusBeforePod(t *testing.T) {
	t.Run("single NIC with Multus then Pod resolves to pod without duplicate", func(t *testing.T) {
		nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
			{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
			{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Pod}},
		}}}
		nicRefs := []ref.Ref{{ID: "net-1"}}
		if ValidatePodNetworkDuplicates(nicRefs, nm) {
			t.Error("single NIC resolving to pod should not flag duplicate")
		}
	})

	t.Run("two NICs resolving to pod triggers VMMultiplePodNetworkMappings", func(t *testing.T) {
		nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
			{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
			{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Pod}},
			{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-2"}}, Destination: api.DestinationNetwork{Type: Pod}},
		}}}
		nicRefs := []ref.Ref{{ID: "net-1"}, {ID: "net-2"}}
		if !ValidatePodNetworkDuplicates(nicRefs, nm) {
			t.Error("two NICs mapped to pod should detect duplicate (VMMultiplePodNetworkMappings)")
		}
	})
}

// --- FindAllMappingsForNICRef ---

func TestFindAllMappingsForNICRef_MultipleByID(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-b"}},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-2"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-c"}},
	}}}
	pairs := FindAllMappingsForNICRef(ref.Ref{ID: "net-1"}, nm)
	if len(pairs) != 2 {
		t.Fatalf("expected 2 pairs, got %d", len(pairs))
	}
	if pairs[0].Destination.Name != "nad-a" || pairs[1].Destination.Name != "nad-b" {
		t.Errorf("unexpected destinations: %v, %v", pairs[0].Destination.Name, pairs[1].Destination.Name)
	}
}

func TestFindAllMappingsForNICRef_SingleMatch(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
	}}}
	pairs := FindAllMappingsForNICRef(ref.Ref{ID: "net-1"}, nm)
	if len(pairs) != 1 {
		t.Fatalf("expected 1 pair, got %d", len(pairs))
	}
}

func TestFindAllMappingsForNICRef_NilMap(t *testing.T) {
	pairs := FindAllMappingsForNICRef(ref.Ref{ID: "net-1"}, nil)
	if pairs != nil {
		t.Errorf("expected nil, got %v", pairs)
	}
}

func TestFindAllMappingsForNICRef_NoMatch(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
	}}}
	pairs := FindAllMappingsForNICRef(ref.Ref{ID: "net-999"}, nm)
	if len(pairs) != 0 {
		t.Errorf("expected 0 pairs, got %d", len(pairs))
	}
}

// --- NADPool ---

func TestNADPool_Allocate_DistinctNADs(t *testing.T) {
	pairsForSource := []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-b"}},
	}
	pool := NewNADPool()

	pair1, allocated1 := pool.Allocate(pairsForSource)
	pair2, allocated2 := pool.Allocate(pairsForSource)

	if !allocated1 || !allocated2 {
		t.Fatal("both allocations should succeed")
	}
	if pair1.Destination.Name == pair2.Destination.Name {
		t.Errorf("expected distinct NADs, both got %s", pair1.Destination.Name)
	}
}

func TestNADPool_Allocate_SingleNADReused(t *testing.T) {
	pairsForSource := []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
	}
	pool := NewNADPool()

	pair1, allocated1 := pool.Allocate(pairsForSource)
	pair2, allocated2 := pool.Allocate(pairsForSource)

	if !allocated1 || !allocated2 {
		t.Fatal("both allocations should succeed (reuse when exhausted)")
	}
	if pair1.Destination.Name != "nad-a" || pair2.Destination.Name != "nad-a" {
		t.Errorf("both should get nad-a, got %s and %s", pair1.Destination.Name, pair2.Destination.Name)
	}
}

func TestNADPool_Allocate_PoolDistinctThenReused(t *testing.T) {
	pairsForSource := []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-b"}},
	}
	pool := NewNADPool()

	pair1, allocated1 := pool.Allocate(pairsForSource)
	pair2, allocated2 := pool.Allocate(pairsForSource)
	pair3, allocated3 := pool.Allocate(pairsForSource)

	if !allocated1 || !allocated2 || !allocated3 {
		t.Fatal("all three allocations should succeed (reuse when exhausted)")
	}
	if pair1.Destination.Name != "nad-a" || pair2.Destination.Name != "nad-b" {
		t.Errorf("first two should be distinct: got %s, %s", pair1.Destination.Name, pair2.Destination.Name)
	}
	if pair3.Destination.Name != "nad-a" {
		t.Errorf("third should reuse first NAD, got %s", pair3.Destination.Name)
	}
}

func TestAllocateNetwork_PodPassthrough(t *testing.T) {
	pairsForSource := []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{Type: "pod"}}, Destination: api.DestinationNetwork{Type: Pod}},
	}
	pool := NewNADPool()

	pair, allocated := AllocateNetwork(pool, pairsForSource)
	if !allocated {
		t.Fatal("pod allocation should succeed")
	}
	if pair.Destination.Type != Pod {
		t.Errorf("expected pod type, got %s", pair.Destination.Type)
	}
}

func TestAllocateNetwork_MultusGoesToPool(t *testing.T) {
	pairsForSource := []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-b"}},
	}
	pool := NewNADPool()

	pair1, allocated1 := AllocateNetwork(pool, pairsForSource)
	pair2, allocated2 := AllocateNetwork(pool, pairsForSource)
	if !allocated1 || !allocated2 {
		t.Fatal("both allocations should succeed")
	}
	if pair1.Destination.Name == pair2.Destination.Name {
		t.Errorf("expected distinct NADs, both got %s", pair1.Destination.Name)
	}
}

func TestNADPool_Allocate_Empty(t *testing.T) {
	pool := NewNADPool()
	_, allocated := pool.Allocate(nil)
	if allocated {
		t.Error("empty pairs should return false")
	}
}

func TestNADPool_Allocate_IndependentNetworks(t *testing.T) {
	pairsForSourceA := []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
	}
	pairsForSourceB := []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-2"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-b"}},
	}
	pool := NewNADPool()

	pair1, allocated1 := pool.Allocate(pairsForSourceA)
	pair2, allocated2 := pool.Allocate(pairsForSourceB)

	if !allocated1 || !allocated2 {
		t.Fatal("both should succeed for independent networks")
	}
	if pair1.Destination.Name != "nad-a" || pair2.Destination.Name != "nad-b" {
		t.Errorf("unexpected assignments: %s, %s", pair1.Destination.Name, pair2.Destination.Name)
	}
}

// --- ValidateNetworkDuplicates with NAD pool ---

func TestValidateNetworkDuplicates_1toN_NoDuplicate(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-b"}},
	}}}
	nicRefs := []ref.Ref{{ID: "net-1"}, {ID: "net-1"}}
	foundNadDup, foundPodDup := ValidateNetworkDuplicates(nicRefs, nm)
	if foundNadDup {
		t.Error("with 2 NADs for 2 NICs, should not flag duplicate")
	}
	if foundPodDup {
		t.Error("no pod mapping, should not flag pod duplicate")
	}
}

func TestValidateNetworkDuplicates_1toN_PoolExhaustedReuses(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-b"}},
	}}}
	nicRefs := []ref.Ref{{ID: "net-1"}, {ID: "net-1"}, {ID: "net-1"}}
	foundNadDup, _ := ValidateNetworkDuplicates(nicRefs, nm)
	if foundNadDup {
		t.Error("3 NICs with 2 NADs should reuse, not flag duplicate")
	}
}

func TestValidateNetworkDuplicates_1toN_MixedNetworks(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-b"}},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-2"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-c"}},
	}}}
	nicRefs := []ref.Ref{{ID: "net-1"}, {ID: "net-1"}, {ID: "net-2"}}
	foundNadDup, foundPodDup := ValidateNetworkDuplicates(nicRefs, nm)
	if foundNadDup || foundPodDup {
		t.Errorf("sufficient NADs for all NICs, should find no duplicates, got (%v, %v)", foundNadDup, foundPodDup)
	}
}

func TestNICRefsFromKeys_MismatchedLengths(t *testing.T) {
	refs, err := NICRefsFromKeys([]string{"aa:bb:cc:dd:ee:01"}, []string{"net-1", "net-2"})
	if err == nil {
		t.Fatal("expected error when keys is longer than macs")
	}
	if refs != nil {
		t.Errorf("expected nil refs on mismatch, got %#v", refs)
	}
}

// --- ResolveNICModes ---

// pairsBySourceFromMap groups a NetworkMap's pairs by Source.ID, mimicking the
// resolved-ID-keyed map each adapter's buildNICResolver builds from inventory
// lookups. Tests that exercise name/type-based sources build pairsBySource
// directly, keyed by the NIC's own resolved network ID instead.
func pairsBySourceFromMap(nm *api.NetworkMap) map[string][]api.NetworkPair {
	if nm == nil {
		return nil
	}
	pairs := map[string][]api.NetworkPair{}
	for _, pair := range nm.Spec.Map {
		pairs[pair.Source.ID] = append(pairs[pair.Source.ID], pair)
	}
	return pairs
}

func TestResolveNICModes_NilNetworkMap_PreserveTrue(t *testing.T) {
	nics := []NICRef{{MAC: "aa:bb:cc:dd:ee:01", NetworkID: "net-1"}}
	modes := ResolveNICModes(nics, nil, true)
	if modes["aa:bb:cc:dd:ee:01"] != "preserve" {
		t.Errorf("nil network map with preserveStaticIPs=true should fallback to preserve, got %q", modes["aa:bb:cc:dd:ee:01"])
	}
}

func TestResolveNICModes_NilNetworkMap_PreserveFalse(t *testing.T) {
	nics := []NICRef{{MAC: "aa:bb:cc:dd:ee:01", NetworkID: "net-1"}}
	modes := ResolveNICModes(nics, nil, false)
	if modes["aa:bb:cc:dd:ee:01"] != "none" {
		t.Errorf("nil network map with preserveStaticIPs=false should set 'none', got %q", modes["aa:bb:cc:dd:ee:01"])
	}
}

func TestResolveNICModes_EmptyNetworkIPMode_PreserveTrue(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Pod}},
	}}}
	nics := []NICRef{{MAC: "aa:bb:cc:dd:ee:01", NetworkID: "net-1"}}
	modes := ResolveNICModes(nics, pairsBySourceFromMap(nm), true)
	if modes["aa:bb:cc:dd:ee:01"] != "preserve" {
		t.Errorf("expected 'preserve', got %q", modes["aa:bb:cc:dd:ee:01"])
	}
}

func TestResolveNICModes_EmptyNetworkIPMode_PreserveFalse(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Pod}},
	}}}
	nics := []NICRef{{MAC: "aa:bb:cc:dd:ee:01", NetworkID: "net-1"}}
	modes := ResolveNICModes(nics, pairsBySourceFromMap(nm), false)
	if modes["aa:bb:cc:dd:ee:01"] != "none" {
		t.Errorf("expected 'none', got %q", modes["aa:bb:cc:dd:ee:01"])
	}
}

func TestResolveNICModes_NetworkIPModeOverridesPlanLevel(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Pod}, NetworkIPMode: api.NetworkIPModeDHCP},
	}}}
	nics := []NICRef{{MAC: "aa:bb:cc:dd:ee:01", NetworkID: "net-1"}}
	modes := ResolveNICModes(nics, pairsBySourceFromMap(nm), true)
	if modes["aa:bb:cc:dd:ee:01"] != "dhcp" {
		t.Errorf("networkIPMode should override plan-level, expected 'dhcp', got %q", modes["aa:bb:cc:dd:ee:01"])
	}
}

func TestResolveNICModes_PreserveOverridesPreserveFalse(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Pod}, NetworkIPMode: api.NetworkIPModePreserve},
	}}}
	nics := []NICRef{{MAC: "aa:bb:cc:dd:ee:01", NetworkID: "net-1"}}
	modes := ResolveNICModes(nics, pairsBySourceFromMap(nm), false)
	if modes["aa:bb:cc:dd:ee:01"] != "preserve" {
		t.Errorf("networkIPMode=preserve should override preserveStaticIPs=false, got %q", modes["aa:bb:cc:dd:ee:01"])
	}
}

func TestResolveNICModes_UnmappedNICSkipped(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Pod}},
	}}}
	nics := []NICRef{
		{MAC: "aa:bb:cc:dd:ee:01", NetworkID: "net-1"},
		{MAC: "aa:bb:cc:dd:ee:02", NetworkID: "net-unmapped"},
	}
	modes := ResolveNICModes(nics, pairsBySourceFromMap(nm), true)
	if len(modes) != 1 {
		t.Errorf("expected 1 entry, got %d", len(modes))
	}
	if _, ok := modes["aa:bb:cc:dd:ee:02"]; ok {
		t.Error("unmapped NIC should not appear in modes map")
	}
}

func TestResolveNICModes_MixedModes(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Pod}, NetworkIPMode: api.NetworkIPModePreserve},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-2"}}, Destination: api.DestinationNetwork{Type: Multus, Name: "br0", Namespace: "ns"}, NetworkIPMode: api.NetworkIPModeDHCP},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-3"}}, Destination: api.DestinationNetwork{Type: Multus, Name: "br1", Namespace: "ns"}, NetworkIPMode: api.NetworkIPModeNone},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-4"}}, Destination: api.DestinationNetwork{Type: Pod}},
	}}}
	nics := []NICRef{
		{MAC: "mac-1", NetworkID: "net-1"},
		{MAC: "mac-2", NetworkID: "net-2"},
		{MAC: "mac-3", NetworkID: "net-3"},
		{MAC: "mac-4", NetworkID: "net-4"},
	}
	modes := ResolveNICModes(nics, pairsBySourceFromMap(nm), true)
	if modes["mac-1"] != "preserve" {
		t.Errorf("mac-1: expected 'preserve', got %q", modes["mac-1"])
	}
	if modes["mac-2"] != "dhcp" {
		t.Errorf("mac-2: expected 'dhcp', got %q", modes["mac-2"])
	}
	if modes["mac-3"] != "none" {
		t.Errorf("mac-3: expected 'none', got %q", modes["mac-3"])
	}
	if modes["mac-4"] != "preserve" {
		t.Errorf("mac-4: expected 'preserve' (plan-level fallback), got %q", modes["mac-4"])
	}
}

// TestResolveNICModes_NameBasedSource_HonorsOverride is the Defect B regression test:
// a NetworkMap source specified by Name (Source.ID empty, as buildNICResolver
// produces for name/type-based sources) must still resolve mode overrides once
// the caller has resolved it to the NIC's actual (inventory) network ID — exactly
// how vsphere/hyperv's buildNICResolver key their pairsBySource maps.
func TestResolveNICModes_NameBasedSource_HonorsOverride(t *testing.T) {
	nameBasedPair := api.NetworkPair{
		Source:        api.NetworkSourceRef{Ref: ref.Ref{Name: "vlan100"}},
		Destination:   api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"},
		NetworkIPMode: api.NetworkIPModeNone,
	}
	// buildNICResolver resolves the name-based source via inventory and keys
	// pairsBySource by the resolved network ID, not the (empty) Source.ID.
	pairsBySource := map[string][]api.NetworkPair{
		"network-52": {nameBasedPair},
	}
	nics := []NICRef{{MAC: "aa:bb:cc:dd:ee:01", NetworkID: "network-52"}}
	modes := ResolveNICModes(nics, pairsBySource, true)
	if mode, ok := modes["aa:bb:cc:dd:ee:01"]; !ok || mode != "none" {
		t.Errorf("expected name-based source's 'none' override to apply, got %q (ok=%v)", mode, ok)
	}
}

// --- ResolveNICModes 1:N allocation ---

func TestResolveNICModes_1toN_DifferentNetworkIPMode(t *testing.T) {
	// Two NICs on the same source network, mapped to two different NADs
	// with different networkIPMode values. Each NIC should get its own pair's mode.
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}, NetworkIPMode: api.NetworkIPModePreserve},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-b"}, NetworkIPMode: api.NetworkIPModeNone},
	}}}
	nics := []NICRef{
		{MAC: "mac-1", NetworkID: "net-1"},
		{MAC: "mac-2", NetworkID: "net-1"},
	}
	modes := ResolveNICModes(nics, pairsBySourceFromMap(nm), true)
	if modes["mac-1"] != "preserve" {
		t.Errorf("mac-1: expected 'preserve' (from row 0), got %q", modes["mac-1"])
	}
	if modes["mac-2"] != "none" {
		t.Errorf("mac-2: expected 'none' (from row 1), got %q", modes["mac-2"])
	}
}

func TestResolveNICModes_1toN_PoolExhaustedReuses(t *testing.T) {
	// 3 NICs on the same source network but only 2 NAD rows, third NIC reuses the first pair.
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}, NetworkIPMode: api.NetworkIPModePreserve},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-b"}, NetworkIPMode: api.NetworkIPModeDHCP},
	}}}
	nics := []NICRef{
		{MAC: "mac-1", NetworkID: "net-1"},
		{MAC: "mac-2", NetworkID: "net-1"},
		{MAC: "mac-3", NetworkID: "net-1"},
	}
	modes := ResolveNICModes(nics, pairsBySourceFromMap(nm), true)
	if modes["mac-1"] != "preserve" {
		t.Errorf("mac-1: expected 'preserve', got %q", modes["mac-1"])
	}
	if modes["mac-2"] != "dhcp" {
		t.Errorf("mac-2: expected 'dhcp', got %q", modes["mac-2"])
	}
	if modes["mac-3"] != "preserve" {
		t.Errorf("mac-3: expected 'preserve' (reused first pair), got %q", modes["mac-3"])
	}
}

func TestResolveNICModes_1toN_MixedNetworks(t *testing.T) {
	// Two NICs on net-1 (1:N) and one NIC on net-2 (1:1).
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}, NetworkIPMode: api.NetworkIPModePreserve},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-b"}, NetworkIPMode: api.NetworkIPModeNone},
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-2"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-c"}, NetworkIPMode: api.NetworkIPModeDHCP},
	}}}
	nics := []NICRef{
		{MAC: "mac-1", NetworkID: "net-1"},
		{MAC: "mac-2", NetworkID: "net-1"},
		{MAC: "mac-3", NetworkID: "net-2"},
	}
	modes := ResolveNICModes(nics, pairsBySourceFromMap(nm), false)
	if modes["mac-1"] != "preserve" {
		t.Errorf("mac-1: expected 'preserve', got %q", modes["mac-1"])
	}
	if modes["mac-2"] != "none" {
		t.Errorf("mac-2: expected 'none', got %q", modes["mac-2"])
	}
	if modes["mac-3"] != "dhcp" {
		t.Errorf("mac-3: expected 'dhcp', got %q", modes["mac-3"])
	}
}

// --- HasPreserveMode ---

func TestHasPreserveMode_True(t *testing.T) {
	modes := map[string]string{"mac-1": "none", "mac-2": "preserve"}
	if !HasPreserveMode(modes) {
		t.Error("expected true when at least one NIC is preserve")
	}
}

func TestHasPreserveMode_False(t *testing.T) {
	modes := map[string]string{"mac-1": "none", "mac-2": "dhcp"}
	if HasPreserveMode(modes) {
		t.Error("expected false when no NIC is preserve")
	}
}

func TestHasPreserveMode_Empty(t *testing.T) {
	if HasPreserveMode(map[string]string{}) {
		t.Error("expected false for empty map")
	}
}

func TestHasPreserveMode_Nil(t *testing.T) {
	if HasPreserveMode(nil) {
		t.Error("expected false for nil map")
	}
}

func TestQualifiedMultusNetworkName(t *testing.T) {
	orig := settings.Settings.MultusNetworkNameAlwaysQualified
	defer func() { settings.Settings.MultusNetworkNameAlwaysQualified = orig }()

	tests := []struct {
		name            string
		alwaysQualified bool
		nadNamespace    string
		nadName         string
		targetNamespace string
		want            string
	}{
		{"same namespace, unqualified", false, "app", "nad-a", "app", "nad-a"},
		{"different namespace, qualified", false, "other", "nad-a", "app", "other/nad-a"},
		{"always-qualified forces qualified in same namespace", true, "app", "nad-a", "app", "app/nad-a"},
		{"empty NAD namespace yields bare name", false, "", "nad-a", "", "nad-a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings.Settings.MultusNetworkNameAlwaysQualified = tt.alwaysQualified
			got := QualifiedMultusNetworkName(tt.nadNamespace, tt.nadName, tt.targetNamespace)
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// Two NICs on the same source network, one destination NAD.
// Both NICs must be allocated and both must receive an IP mode.
func TestAllocateNetwork_TwoNICsSamePortgroupOneBridge(t *testing.T) {
	pairsBySource := map[string][]api.NetworkPair{
		"pg-123": {{
			Source:      api.NetworkSourceRef{Ref: ref.Ref{ID: "pg-123"}},
			Destination: api.DestinationNetwork{Type: Multus, Namespace: "default", Name: "br-vlan80"},
		}},
	}
	nics := []NICRef{
		{MAC: "00:50:56:ab:08:22", NetworkID: "pg-123"},
		{MAC: "00:50:56:ab:aa:17", NetworkID: "pg-123"},
	}

	// Both NICs must allocate successfully to the same NAD.
	pool := NewNADPool()
	for _, nic := range nics {
		pair, ok := AllocateNetwork(pool, pairsBySource[nic.NetworkID])
		if !ok {
			t.Fatalf("NIC %s: allocation failed", nic.MAC)
		}
		if pair.Destination.Name != "br-vlan80" {
			t.Errorf("NIC %s: expected br-vlan80, got %s", nic.MAC, pair.Destination.Name)
		}
	}

	// Both NICs must appear in the mode map (prevents wrong static IP target).
	modes := ResolveNICModes(nics, pairsBySource, true)
	for _, nic := range nics {
		if mode, ok := modes[nic.MAC]; !ok {
			t.Errorf("NIC %s: missing from mode map", nic.MAC)
		} else if mode != "preserve" {
			t.Errorf("NIC %s: expected 'preserve', got %q", nic.MAC, mode)
		}
	}
}

func TestValidateNetworkDuplicates_SingleRowReuses(t *testing.T) {
	nm := &api.NetworkMap{Spec: api.NetworkMapSpec{Map: []api.NetworkPair{
		{Source: api.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}}, Destination: api.DestinationNetwork{Type: Multus, Namespace: "ns", Name: "nad-a"}},
	}}}
	nicRefs := []ref.Ref{{ID: "net-1"}, {ID: "net-1"}}
	foundNadDup, _ := ValidateNetworkDuplicates(nicRefs, nm)
	if foundNadDup {
		t.Error("2 NICs sharing 1 NAD should reuse, not flag duplicate (MTV-7174)")
	}
}

type noKindMatchClient struct {
	k8sclient.Client
}

func (c *noKindMatchClient) Get(ctx context.Context, key k8sclient.ObjectKey, obj k8sclient.Object, opts ...k8sclient.GetOption) error {
	return &meta.NoKindMatchError{
		GroupKind:        schema.GroupKind{Group: "config.openshift.io", Kind: "Network"},
		SearchedVersions: []string{"v1"},
	}
}

func newClusterNetwork(cidrs ...string) *unstructured.Unstructured {
	entries := make([]interface{}, 0, len(cidrs))
	for _, cidr := range cidrs {
		entries = append(entries, map[string]interface{}{"cidr": cidr})
	}
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "config.openshift.io",
		Version: "v1",
		Kind:    "Network",
	})
	u.SetName("cluster")
	_ = unstructured.SetNestedSlice(u.Object, entries, "status", "clusterNetwork")
	return u
}

func TestPodNetworkHasIPv6(t *testing.T) {
	ctx := context.Background()

	t.Run("vanilla Kubernetes without OpenShift Network CRD returns false without error", func(t *testing.T) {
		cl := &noKindMatchClient{Client: fake.NewClientBuilder().Build()}
		hasIPv6, err := PodNetworkHasIPv6(ctx, cl)
		if err != nil {
			t.Fatalf("expected nil error on non-OpenShift cluster, got: %v", err)
		}
		if hasIPv6 {
			t.Error("expected hasIPv6=false on non-OpenShift cluster")
		}
	})

	t.Run("OpenShift IPv4-only clusterNetwork returns false", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithObjects(newClusterNetwork("10.128.0.0/14")).Build()
		hasIPv6, err := PodNetworkHasIPv6(ctx, cl)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if hasIPv6 {
			t.Error("expected hasIPv6=false for IPv4-only clusterNetwork")
		}
	})

	t.Run("OpenShift dual-stack clusterNetwork returns true", func(t *testing.T) {
		cl := fake.NewClientBuilder().WithObjects(newClusterNetwork("10.128.0.0/14", "fd01::/48")).Build()
		hasIPv6, err := PodNetworkHasIPv6(ctx, cl)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !hasIPv6 {
			t.Error("expected hasIPv6=true for dual-stack clusterNetwork")
		}
	})

	t.Run("OpenShift cluster with missing Network/cluster returns error", func(t *testing.T) {
		cl := fake.NewClientBuilder().Build()
		_, err := PodNetworkHasIPv6(ctx, cl)
		if err == nil {
			t.Fatal("expected error when Network/cluster is NotFound, got nil")
		}
	})
}
