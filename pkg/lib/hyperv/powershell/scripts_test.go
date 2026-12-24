package powershell

import (
	"strings"
	"testing"
)

func TestGetCheckpointDiskPathsWalksLegacyAVHD(t *testing.T) {
	if !strings.Contains(GetCheckpointDiskPaths, "*.avhdx") {
		t.Fatal("expected Root walk to include *.avhdx")
	}
	if !strings.Contains(GetCheckpointDiskPaths, "*.avhd") {
		t.Fatal("expected Root walk to include legacy *.avhd")
	}
	if !strings.Contains(GetCheckpointDiskPaths, "Get-VHD failed for active disk") {
		t.Fatal("expected active-disk Get-VHD failure to be surfaced")
	}
	if !strings.Contains(GetCheckpointDiskPaths, "Get-VHD failed for root disk") {
		t.Fatal("expected root-disk Get-VHD failure to be surfaced")
	}
	if !strings.Contains(GetCheckpointDiskPaths, "Get-VHD failed for chain disk") {
		t.Fatal("expected chain-disk Get-VHD failure to be surfaced")
	}
}

// A failed Get-VHD while resolving a checkpoint chain must fail the VM (or
// skip it in batch scripts), never anchor disk identity to a partial .avhdx.
func TestRootWalks_ThrowOnFailedChainLookup(t *testing.T) {
	walks := map[string]string{
		"GetVMDisks":              GetVMDisks,
		"BatchGetVMDetails":       BatchGetVMDetails,
		"BatchGetVMHardware":      BatchGetVMHardware,
		"BatchGetVMDetailsLight":  BatchGetVMDetailsLight,
		"ListVMsWithDetailsLight": ListVMsWithDetailsLight,
	}
	for name, script := range walks {
		if !strings.Contains(script, `throw "Get-VHD failed for checkpoint disk`) {
			t.Errorf("%s: checkpoint-disk lookup failure must fail the walk, not emit a partial Root", name)
		}
		if !strings.Contains(script, `throw "Get-VHD failed for chain disk`) {
			t.Errorf("%s: chain lookup failure must fail the walk, not emit a partial Root", name)
		}
	}
}
