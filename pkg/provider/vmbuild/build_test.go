package vmbuild

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	core "k8s.io/api/core/v1"

	"sigs.k8s.io/yaml"
)

//go:embed testdata/*.yaml
var testdataFS embed.FS

var update = flag.Bool("update", false, "update golden files")

func fullInfo() VMBuildInfo {
	return VMBuildInfo{
		Name:           "imported-template",
		Namespace:      "target-ns",
		SourceID:       "template-123",
		SourceName:     "src-template",
		SourceKind:     "template",
		SourceProvider: "vsphere",
		Plan:           "plan-1",
		Migration:      "migration-uid-1",
		GuestOS:        "Red Hat Enterprise Linux 9 (64-bit)",
		GuestID:        "rhel9_64Guest",
		Firmware:       "uefi",
		SecureBoot:     true,
		TPM:            true,
		VCPUs:          4,
		CoresPerSocket: 2,
		Sockets:        2,
		MemoryMiB:      8192,
		BootOrder:      []DiskRef{{Name: "vol-0", Bus: "virtio"}},
		Disks: []DiskInfo{
			{Name: "vol-0", Bus: "virtio", SizeGiB: 50, BootOrder: 1, PVCName: "pvc-vol-0"},
			{Name: "vol-1", Bus: "sata", SizeGiB: 100, PVCName: "pvc-vol-1"},
		},
		NICs: []NICInfo{
			{Name: "net-0", Mac: "00:50:56:aa:bb:cc", Model: "virtio", Network: "pod"},
			{Name: "net-1", Mac: "00:50:56:dd:ee:ff", Model: "e1000e", Network: "my-nad"},
		},
		Inputs:      []InputInfo{{Name: "tablet", Type: "tablet", Bus: "virtio"}},
		Labels:      map[string]string{"team": "virt"},
		Annotations: map[string]string{"source": "vsphere"},
		PVCNames:    []string{"pvc-vol-0", "pvc-vol-1"},
		DataVolumes: []DataVolumeInfo{
			{Name: "${NAME}-vol-0", SizeGiB: 50, SourcePVC: "pvc-vol-0", SourceNamespace: "target-ns"},
			{Name: "${NAME}-vol-1", SizeGiB: 100, SourcePVC: "pvc-vol-1", SourceNamespace: "target-ns"},
		},
		TargetLabels: map[string]string{"env": "prod"},
		TargetAffinity: &core.Affinity{
			NodeAffinity: &core.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &core.NodeSelector{
					NodeSelectorTerms: []core.NodeSelectorTerm{{
						MatchExpressions: []core.NodeSelectorRequirement{{
							Key:      "kubernetes.io/arch",
							Operator: core.NodeSelectorOpIn,
							Values:   []string{"amd64"},
						}},
					}},
				},
			},
		},
		TargetNodeSelector: map[string]string{"disktype": "ssd"},
	}
}

func minimalInfo() VMBuildInfo {
	return VMBuildInfo{
		Name:      "minimal-template",
		Namespace: "target-ns",
		Firmware:  "bios",
		Disks:     []DiskInfo{{Name: "vol-0", Bus: "virtio", SizeGiB: 10, PVCName: "pvc-vol-0"}},
	}
}

func goldenPath(kind OutputKind, name string) string {
	return filepath.Join("testdata", fmt.Sprintf("%s-%s.yaml", name, strings.ToLower(kind.String())))
}

func checkGolden(t *testing.T, kind OutputKind, name string, info VMBuildInfo) {
	t.Helper()
	obj, err := Build(info, kind)
	if err != nil {
		t.Fatalf("build(%s): %v", kind, err)
	}
	// Marshal through JSON for stable, sorted-key golden files.
	gotBytes, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal(%s): %v", kind, err)
	}
	gotMap := map[string]interface{}{}
	if err := json.Unmarshal(gotBytes, &gotMap); err != nil {
		t.Fatalf("unmarshal(%s): %v", kind, err)
	}
	gotBytes, err = yaml.Marshal(gotMap)
	if err != nil {
		t.Fatalf("yaml(%s): %v", kind, err)
	}
	got := string(gotBytes)
	path := goldenPath(kind, name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatalf("write golden %s: %v", path, err)
		}
		return
	}
	want, err := testdataFS.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s (run with -update to create): %v", path, err)
	}
	if string(want) != got {
		t.Fatalf("golden mismatch for %s (run with -update to refresh):\n--- want ---\n%s\n--- got ---\n%s", path, want, got)
	}
}

func TestBuildVirtualMachineGolden(t *testing.T) {
	checkGolden(t, VirtualMachine, "full", fullInfo())
	checkGolden(t, VirtualMachine, "minimal", minimalInfo())
}

func TestBuildVirtualMachineTemplateGolden(t *testing.T) {
	checkGolden(t, VirtualMachineTemplate, "full", fullInfo())
	checkGolden(t, VirtualMachineTemplate, "minimal", minimalInfo())
}

func TestBuildVirtualMachineTemplateGVK(t *testing.T) {
	obj, err := Build(minimalInfo(), VirtualMachineTemplate)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	gvk := obj.GetObjectKind().GroupVersionKind()
	if gvk.Group != VMTemplateAPIGroup || gvk.Version != VMTemplateAPIVersion || gvk.Kind != VMTemplateKind {
		t.Fatalf("unexpected GVK: %v", gvk)
	}
}

func TestBuildVirtualMachineDecodes(t *testing.T) {
	obj, err := Build(fullInfo(), VirtualMachine)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if obj.GetObjectKind().GroupVersionKind().Kind != "VirtualMachine" {
		t.Fatalf("unexpected kind: %v", obj.GetObjectKind().GroupVersionKind())
	}
}

func TestBuildUnsupportedKind(t *testing.T) {
	if _, err := Build(fullInfo(), OutputKind(99)); err == nil {
		t.Fatal("expected error for unsupported output kind")
	}
}

func TestBuildDeterministic(t *testing.T) {
	for _, kind := range []OutputKind{VirtualMachine, VirtualMachineTemplate} {
		first, err := Build(fullInfo(), kind)
		if err != nil {
			t.Fatalf("build %s: %v", kind, err)
		}
		second, err := Build(fullInfo(), kind)
		if err != nil {
			t.Fatalf("build %s: %v", kind, err)
		}
		a, err := json.Marshal(first)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		b, err := json.Marshal(second)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if string(a) != string(b) {
			t.Fatalf("non-deterministic output for %s", kind)
		}
	}
}

func TestBuildVirtualMachineTemplateWithDataVolumes(t *testing.T) {
	info := fullInfo()
	info.DataVolumes = []DataVolumeInfo{
		{Name: "dvt-root", SizeGiB: 50, StorageClass: "fast", SourcePVC: "pvc-vol-0", SourceNamespace: "target-ns"},
		{Name: "dvt-data", SizeGiB: 100, SourcePVC: "pvc-vol-1", SourceNamespace: "target-ns"},
	}
	obj, err := Build(info, VirtualMachineTemplate)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	m, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(m, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	vmSpec := got["spec"].(map[string]interface{})["virtualMachine"].(map[string]interface{})["spec"].(map[string]interface{})
	templateSpec := vmSpec["template"].(map[string]interface{})["spec"].(map[string]interface{})
	dvts, ok := vmSpec["dataVolumeTemplates"].([]interface{})
	if !ok {
		t.Fatalf("dataVolumeTemplates missing: %v", vmSpec)
	}
	if len(dvts) != 2 {
		t.Fatalf("dataVolumeTemplates len = %d, want 2", len(dvts))
	}
	first := dvts[0].(map[string]interface{})
	if first["metadata"].(map[string]interface{})["name"] != "dvt-root" {
		t.Fatalf("dvt name = %v", first["metadata"])
	}
	spec := first["spec"].(map[string]interface{})
	source := spec["source"].(map[string]interface{})["pvc"].(map[string]interface{})
	if source["name"] != "pvc-vol-0" || source["namespace"] != "target-ns" {
		t.Fatalf("pvc source = %v", source)
	}
	storage := spec["storage"].(map[string]interface{})
	if storage["storageClassName"] != "fast" {
		t.Fatalf("storageClassName = %v", storage["storageClassName"])
	}
	reqs := storage["resources"].(map[string]interface{})["requests"].(map[string]interface{})
	if reqs["storage"] != "50Gi" {
		t.Fatalf("storage request = %v", reqs["storage"])
	}
	second := dvts[1].(map[string]interface{})
	if _, ok := second["spec"].(map[string]interface{})["storage"].(map[string]interface{})["storageClassName"]; ok {
		t.Fatalf("storageClassName leaked into DV without a class: %v", second)
	}
	// Volumes reference the generated dataVolumeTemplates by name, indexed
	// by disk order. With a DV present the plain claimName source is unused.
	volumes := templateSpec["volumes"].([]interface{})
	if len(volumes) != 2 {
		t.Fatalf("volumes len = %d, want 2", len(volumes))
	}
	for i, want := range []string{"dvt-root", "dvt-data"} {
		vol := volumes[i].(map[string]interface{})
		dv := vol["dataVolume"].(map[string]interface{})
		if dv["name"] != want {
			t.Fatalf("volume[%d] dataVolume name = %v, want %v", i, dv["name"], want)
		}
	}
}

func TestBuildVirtualMachineTemplateWithInstanceType(t *testing.T) {
	info := fullInfo()
	info.InstanceType = "u1.medium"
	info.Preference = "rhel9"
	info.UsesInstanceType = true
	obj, err := Build(info, VirtualMachineTemplate)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	m, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(m, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	vmSpec := got["spec"].(map[string]interface{})["virtualMachine"].(map[string]interface{})["spec"].(map[string]interface{})
	if _, hasType := vmSpec["instancetype"]; !hasType {
		t.Fatal("instancetype missing")
	}
	if _, hasPref := vmSpec["preference"]; !hasPref {
		t.Fatal("preference missing")
	}
	domain := vmSpec["template"].(map[string]interface{})["spec"].(map[string]interface{})["domain"].(map[string]interface{})
	if _, ok := domain["cpu"]; ok {
		t.Fatal("cpu must be omitted when instancetype is set")
	}
	if _, ok := domain["memory"]; ok {
		t.Fatal("memory must be omitted when instancetype is set")
	}
}
