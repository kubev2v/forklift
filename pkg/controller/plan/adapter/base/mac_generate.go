package base

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	plan "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	webbase "github.com/kubev2v/forklift/pkg/controller/provider/web/base"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	core "k8s.io/api/core/v1"
)

// macRemapMemo caches planUID|hmacVMID → formatted remap within the process so
// CreateVM and PodEnvironment agree before Plan status is flushed.
var macRemapMemo sync.Map

// EnvMacRemap is the virt-v2v env var carrying old=new MAC pairs.
const EnvMacRemap = "V2V_macRemap"

// MaxMacAllocateAttempts caps HMAC attempt retries when a generated MAC
// conflicts with the destination cluster or another NIC in the same allocation.
const MaxMacAllocateAttempts = 16

// DeriveLAAMac returns a locally administered unicast MAC derived from
// planUID, vmID, source MAC, and attempt. Attempt salts retries without
// random generation so the same inputs stay deterministic.
func DeriveLAAMac(planUID, vmID, srcMAC string, attempt int) string {
	mac := make(net.HardwareAddr, 6)
	sum := hmac.New(sha256.New, []byte(planUID))
	_, _ = fmt.Fprintf(sum, "%s|%s|%d", vmID, strings.ToLower(srcMAC), attempt)
	copy(mac, sum.Sum(nil)[:6])
	mac[0] = (mac[0] | 0x02) & 0xfe // set U/L, clear I/G
	return mac.String()
}

// AllocateUniqueMacs maps each non-empty source MAC to a unique LAA MAC.
// CheckMacConflicts is left unchanged and called as a pure checker.
// reserved holds MACs already taken in the same plan (other VMs). On
// exhaustion of MaxMacAllocateAttempts the function returns an error.
func AllocateUniqueMacs(planUID, vmID string, sourceMACs []string, destinationVMs []DestinationVM, reserved []string) (map[string]string, error) {
	taken := make(map[string]struct{}, len(reserved))
	for _, mac := range reserved {
		if mac == "" {
			continue
		}
		taken[strings.ToLower(mac)] = struct{}{}
	}
	for _, dest := range destinationVMs {
		for _, mac := range dest.MACs {
			if mac == "" {
				continue
			}
			taken[strings.ToLower(mac)] = struct{}{}
		}
	}

	remap := make(map[string]string, len(sourceMACs))
	for _, src := range sourceMACs {
		if src == "" {
			continue
		}
		key := strings.ToLower(src)
		if _, done := remap[key]; done {
			continue
		}

		var chosen string
		for attempt := 0; attempt < MaxMacAllocateAttempts; attempt++ {
			candidate := DeriveLAAMac(planUID, vmID, key, attempt)
			candKey := strings.ToLower(candidate)
			if _, exists := taken[candKey]; exists {
				continue
			}
			// Reuse CheckMacConflicts for the candidate against destination VMs.
			if conflicts := CheckMacConflicts([]string{candidate}, destinationVMs); len(conflicts) > 0 {
				continue
			}
			chosen = candidate
			taken[candKey] = struct{}{}
			break
		}
		if chosen == "" {
			return nil, fmt.Errorf("unable to allocate unique MAC for source %s after %d attempts", src, MaxMacAllocateAttempts)
		}
		remap[key] = chosen
	}
	return remap, nil
}

// FormatMacRemap encodes old=new pairs as "old=new,old2=new2" for V2V_macRemap.
// Equals separates old/new so colon-separated MAC octets stay unambiguous.
func FormatMacRemap(remap map[string]string) string {
	if len(remap) == 0 {
		return ""
	}
	parts := make([]string, 0, len(remap))
	for old, neu := range remap {
		parts = append(parts, fmt.Sprintf("%s=%s", old, neu))
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// ParseMacRemap decodes FormatMacRemap / V2V_macRemap into old→new (lower-case keys).
func ParseMacRemap(macRemap string) map[string]string {
	if macRemap == "" {
		return nil
	}
	out := make(map[string]string)
	for _, part := range strings.Split(macRemap, ",") {
		old, neu, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || old == "" || neu == "" {
			continue
		}
		out[strings.ToLower(strings.TrimSpace(old))] = strings.ToLower(strings.TrimSpace(neu))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// RemappedMAC returns the regenerated MAC for src, or src when absent from remap.
func RemappedMAC(src string, remap map[string]string) string {
	if len(remap) == 0 || src == "" {
		return src
	}
	if neu, ok := remap[strings.ToLower(src)]; ok {
		return neu
	}
	return src
}

// BuildMacRemap loads destination VMs and allocates unique LAA MACs for sourceMACs.
// reserved holds regenerated MACs already claimed by sibling VMs in the same plan.
func BuildMacRemap(inventory InventoryClient, planUID, vmID string, sourceMACs, reserved []string) (map[string]string, error) {
	destinationVMs, err := GetDestinationVMsFromInventory(inventory, webbase.Param{
		Key:   webbase.DetailParam,
		Value: "all",
	})
	if err != nil {
		return nil, liberr.Wrap(err)
	}
	return AllocateUniqueMacs(planUID, vmID, sourceMACs, destinationVMs, reserved)
}

// FirstNonEmpty returns the first non-empty string (e.g. UUID then ID).
func FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// MacRemapForPlan returns old→new MACs when regenerateNicMacAddress is set.
// hmacVMID salts derivation. persistID is the inventory ID for status storage
// (defaults to hmacVMID). Reuses memo/status; reserves sibling remaps.
func MacRemapForPlan(p *api.Plan, inventory InventoryClient, hmacVMID, persistID string, sourceMACs []string) (map[string]string, error) {
	if p == nil || !p.Spec.RegenerateNicMacAddress {
		return nil, nil //nolint:nilnil // disabled flag is not an error
	}
	if persistID == "" {
		persistID = hmacVMID
	}
	memoKey := string(p.UID) + "|" + hmacVMID
	var existing map[string]string
	if cached, ok := macRemapMemo.Load(memoKey); ok {
		if s, _ := cached.(string); s != "" {
			existing = ParseMacRemap(s)
		}
	}
	if existing == nil {
		if statusVM := findMigrationVMStatus(p, persistID); statusVM != nil && statusVM.MacRemap != "" {
			existing = ParseMacRemap(statusVM.MacRemap)
		}
	}
	if existing != nil {
		remap, err := mergeMacRemap(p, inventory, hmacVMID, persistID, memoKey, sourceMACs, existing)
		if err != nil {
			return nil, err
		}
		return remap, nil
	}
	remap, err := BuildMacRemap(inventory, string(p.UID), hmacVMID, sourceMACs, reservedMacsFromPlan(p, memoKey, persistID))
	if err != nil {
		return nil, err
	}
	if formatted := FormatMacRemap(remap); formatted != "" {
		macRemapMemo.Store(memoKey, formatted)
		ensureMigrationVMStatus(p, persistID).MacRemap = formatted
	}
	return remap, nil
}

// mergeMacRemap keeps existing old→new entries and allocates only for source
// MACs that are missing (e.g. a NIC added on retry).
func mergeMacRemap(p *api.Plan, inventory InventoryClient, hmacVMID, persistID, memoKey string, sourceMACs []string, existing map[string]string) (map[string]string, error) {
	var missing []string
	for _, src := range sourceMACs {
		if src == "" {
			continue
		}
		key := strings.ToLower(src)
		if _, ok := existing[key]; ok {
			continue
		}
		missing = append(missing, src)
	}
	if len(missing) == 0 {
		formatted := FormatMacRemap(existing)
		macRemapMemo.Store(memoKey, formatted)
		ensureMigrationVMStatus(p, persistID).MacRemap = formatted
		return existing, nil
	}
	reserved := reservedMacsFromPlan(p, memoKey, persistID)
	for _, neu := range existing {
		reserved = append(reserved, neu)
	}
	added, err := BuildMacRemap(inventory, string(p.UID), hmacVMID, missing, reserved)
	if err != nil {
		return nil, err
	}
	for old, neu := range added {
		existing[old] = neu
	}
	formatted := FormatMacRemap(existing)
	macRemapMemo.Store(memoKey, formatted)
	ensureMigrationVMStatus(p, persistID).MacRemap = formatted
	return existing, nil
}

func findMigrationVMStatus(p *api.Plan, persistID string) *plan.VMStatus {
	if p == nil || persistID == "" {
		return nil
	}
	for _, vm := range p.Status.Migration.VMs {
		if vm != nil && vm.ID == persistID {
			return vm
		}
	}
	return nil
}

// ensureMigrationVMStatus returns the status entry for persistID, appending a
// stub when missing so MacRemap survives beyond the in-process memo.
func ensureMigrationVMStatus(p *api.Plan, persistID string) *plan.VMStatus {
	if vm := findMigrationVMStatus(p, persistID); vm != nil {
		return vm
	}
	vm := &plan.VMStatus{}
	vm.ID = persistID
	p.Status.Migration.VMs = append(p.Status.Migration.VMs, vm)
	return vm
}

// reservedMacsFromPlan collects regenerated MACs already claimed by other VMs
// in this plan (status MacRemap and in-process memo), excluding the current VM.
func reservedMacsFromPlan(p *api.Plan, memoKey, persistID string) []string {
	seen := make(map[string]struct{})
	var reserved []string
	add := func(formatted string) {
		for _, neu := range ParseMacRemap(formatted) {
			key := strings.ToLower(neu)
			if key == "" {
				continue
			}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			reserved = append(reserved, neu)
		}
	}
	if p != nil {
		for _, vm := range p.Status.Migration.VMs {
			if vm == nil || vm.MacRemap == "" || vm.ID == persistID {
				continue
			}
			add(vm.MacRemap)
		}
	}
	prefix := ""
	if p != nil {
		prefix = string(p.UID) + "|"
	}
	macRemapMemo.Range(func(k, v any) bool {
		key, _ := k.(string)
		if key == "" || key == memoKey {
			return true
		}
		if prefix != "" && !strings.HasPrefix(key, prefix) {
			return true
		}
		s, _ := v.(string)
		add(s)
		return true
	})
	return reserved
}

// AppendMacRemapEnv adds V2V_macRemap when remap is non-empty.
func AppendMacRemapEnv(env []core.EnvVar, remap map[string]string) []core.EnvVar {
	if formatted := FormatMacRemap(remap); formatted != "" {
		env = append(env, core.EnvVar{Name: EnvMacRemap, Value: formatted})
	}
	return env
}
