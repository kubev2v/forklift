package hyperv

import (
	"encoding/json"
	"fmt"
	"testing"

	k8snet "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	v1beta1 "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/provider/model/hyperv"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/hyperv"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/settings"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	cnv "kubevirt.io/api/core/v1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestBuildNICKeys(t *testing.T) {
	tests := []struct {
		name                  string
		nics                  []hyperv.NIC
		vlanQualifiedNetworks map[string]bool
		expected              []string
	}{
		{
			name: "single NIC per network, no VLAN disambiguation",
			nics: []hyperv.NIC{
				{Network: hyperv.Ref{ID: "net-a"}, VlanId: 100},
				{Network: hyperv.Ref{ID: "net-b"}, VlanId: 200},
			},
			vlanQualifiedNetworks: map[string]bool{"net-a": true},
			expected:              []string{"net-a", "net-b"},
		},
		{
			name: "multiple NICs same network with different VLANs and VLAN-qualified map",
			nics: []hyperv.NIC{
				{Network: hyperv.Ref{ID: "net-a"}, VlanId: 100},
				{Network: hyperv.Ref{ID: "net-a"}, VlanId: 200},
			},
			vlanQualifiedNetworks: map[string]bool{"net-a": true},
			expected:              []string{"net-a/100", "net-a/200"},
		},
		{
			name: "multiple NICs same network but NO VLAN-qualified map (backward compat)",
			nics: []hyperv.NIC{
				{Network: hyperv.Ref{ID: "net-a"}, VlanId: 100},
				{Network: hyperv.Ref{ID: "net-a"}, VlanId: 200},
			},
			vlanQualifiedNetworks: map[string]bool{},
			expected:              []string{"net-a", "net-a"},
		},
		{
			name: "multiple NICs same network, one untagged (VlanId=0)",
			nics: []hyperv.NIC{
				{Network: hyperv.Ref{ID: "net-a"}, VlanId: 100},
				{Network: hyperv.Ref{ID: "net-a"}, VlanId: 0},
			},
			vlanQualifiedNetworks: map[string]bool{"net-a": true},
			expected:              []string{"net-a/100", "net-a"},
		},
		{
			name: "single NIC no VLAN",
			nics: []hyperv.NIC{
				{Network: hyperv.Ref{ID: "net-a"}, VlanId: 0},
			},
			vlanQualifiedNetworks: map[string]bool{},
			expected:              []string{"net-a"},
		},
		{
			name: "mixed: one network shared with VLAN map, another unique",
			nics: []hyperv.NIC{
				{Network: hyperv.Ref{ID: "net-a"}, VlanId: 100},
				{Network: hyperv.Ref{ID: "net-a"}, VlanId: 200},
				{Network: hyperv.Ref{ID: "net-b"}, VlanId: 50},
			},
			vlanQualifiedNetworks: map[string]bool{"net-a": true},
			expected:              []string{"net-a/100", "net-a/200", "net-b"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			count := nicNetworkCount(tc.nics)
			keys := buildNICKeys(tc.nics, count, tc.vlanQualifiedNetworks)

			if len(keys) != len(tc.expected) {
				t.Fatalf("expected %d keys, got %d", len(tc.expected), len(keys))
			}
			for i, key := range keys {
				if key != tc.expected[i] {
					t.Errorf("keys[%d] = %q, want %q", i, key, tc.expected[i])
				}
			}
		})
	}
}

func TestMapMemory(t *testing.T) {
	r := &Builder{}
	vm := &model.VM{}
	vm.MemoryMB = 2048
	object := &cnv.VirtualMachineSpec{
		Template: &cnv.VirtualMachineInstanceTemplateSpec{},
	}

	r.mapMemory(vm, object, false)

	if object.Template.Spec.Domain.Memory == nil || object.Template.Spec.Domain.Memory.Guest == nil {
		t.Fatalf("expected Memory.Guest to be set, got nil")
	}
	expected := int64(2048) * 1024 * 1024
	actual := object.Template.Spec.Domain.Memory.Guest.Value()
	if actual != expected {
		t.Errorf("Memory.Guest = %d, want %d", actual, expected)
	}
}

func TestMapMemoryUsesInstanceType(t *testing.T) {
	r := &Builder{}
	vm := &model.VM{}
	vm.MemoryMB = 2048
	object := &cnv.VirtualMachineSpec{
		Template: &cnv.VirtualMachineInstanceTemplateSpec{},
	}

	r.mapMemory(vm, object, true)

	if object.Template.Spec.Domain.Memory != nil {
		t.Errorf("expected Memory to be nil when usesInstanceType is true, got %+v", object.Template.Spec.Domain.Memory)
	}
}

func TestMapDataVolumeSanitizesDotsInTargetVMName(t *testing.T) {
	builder := createBuilder()
	builder.Plan.Spec.PVCNameTemplate = "{{trunc 15 .PlanName}}-{{trunc 15 .TargetVmName}}-disk-{{.DiskIndex}}"
	vm := &model.VM{}
	vm.ID = "vm-1"
	vm.Name = "mtv.redhat.com"
	disk := hyperv.Disk{Base: hyperv.Base{ID: "disk-1"}, Capacity: 1024}

	dv, err := builder.mapDataVolume(vm, disk, 0, &cdi.DataVolume{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dv.GenerateName != "test-plan-mtv-redhat-com-disk-0-" {
		t.Fatalf("GenerateName = %q, want %q", dv.GenerateName, "test-plan-mtv-redhat-com-disk-0-")
	}
}

func TestBuildPairKey(t *testing.T) {
	tests := []struct {
		name         string
		networkID    string
		vlan         string
		networkCount map[string]int
		expected     string
	}{
		{
			name:         "no VLAN set",
			networkID:    "net-a",
			vlan:         "",
			networkCount: map[string]int{"net-a": 2},
			expected:     "net-a",
		},
		{
			name:         "VLAN set but only one NIC on network (no disambiguation needed)",
			networkID:    "net-a",
			vlan:         "100",
			networkCount: map[string]int{"net-a": 1},
			expected:     "net-a",
		},
		{
			name:         "VLAN set and multiple NICs on network",
			networkID:    "net-a",
			vlan:         "100",
			networkCount: map[string]int{"net-a": 2},
			expected:     "net-a/100",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			key := buildPairKey(tc.networkID, tc.vlan, tc.networkCount)
			if key != tc.expected {
				t.Errorf("buildPairKey(%q, %q, ...) = %q, want %q",
					tc.networkID, tc.vlan, key, tc.expected)
			}
		})
	}
}

func TestMapHypervGuestOS(t *testing.T) {
	tests := []struct {
		name     string
		guestOS  string
		expected string
	}{
		// Windows variants
		{name: "Win Server 2022", guestOS: "Microsoft Windows Server 2022 Standard", expected: "win2k22"},
		{name: "Win Server 2019", guestOS: "Microsoft Windows Server 2019 Datacenter", expected: "win2k19"},
		{name: "Win Server 2016", guestOS: "Microsoft Windows Server 2016 Standard", expected: "win2k16"},
		{name: "Win Server 2012 R2", guestOS: "Microsoft Windows Server 2012 R2 Datacenter", expected: "win2k12r2"},
		{name: "Win Server 2012 (non-R2)", guestOS: "Microsoft Windows Server 2012 Datacenter", expected: "win2k12r2"},
		{name: "Windows 11", guestOS: "Microsoft Windows 11 Enterprise", expected: "win11"},
		{name: "Windows 10", guestOS: "Microsoft Windows 10 Pro", expected: "win10"},
		{name: "Generic Windows", guestOS: "Microsoft Windows", expected: "win10"},

		// RHEL variants - major version detection
		{name: "RHEL 9.2", guestOS: "Red Hat Enterprise Linux 9.2 (Plow)", expected: "rhel9.4"},
		{name: "RHEL 8.4", guestOS: "Red Hat Enterprise Linux 8.4 (Ootpa)", expected: defaultTemplateOS},
		{name: "RHEL 7.9", guestOS: "Red Hat Enterprise Linux 7.9 (Maipo)", expected: "rhel7.7"},
		{name: "RHEL 7 no minor", guestOS: "Red Hat Enterprise Linux 7", expected: "rhel7.7"},
		{name: "RHEL 8 no minor", guestOS: "Red Hat Enterprise Linux 8", expected: defaultTemplateOS},
		{name: "RHEL 9 no minor", guestOS: "Red Hat Enterprise Linux 9", expected: "rhel9.4"},
		{name: "RHEL unknown version", guestOS: "Red Hat Enterprise Linux", expected: defaultTemplateOS},

		// Version boundary: minor version must not confuse major detection
		{name: "RHEL 7.9 not misidentified as 9", guestOS: "Red Hat Enterprise Linux 7.9", expected: "rhel7.7"},
		{name: "RHEL 8.9 not misidentified as 9", guestOS: "Red Hat Enterprise Linux 8.9", expected: defaultTemplateOS},
		{name: "CentOS 7.9 not misidentified as 9", guestOS: "CentOS Linux 7.9.2009 (Core)", expected: "centos7.0"},

		// CentOS variants
		{name: "CentOS Stream 9", guestOS: "CentOS Stream 9", expected: "centos-stream9"},
		{name: "CentOS 8.5", guestOS: "CentOS Linux 8.5.2111", expected: "centos8"},
		{name: "CentOS 7.6", guestOS: "CentOS Linux 7.6.1810 (Core)", expected: "centos7.0"},
		{name: "CentOS generic", guestOS: "CentOS Linux", expected: "centos7.0"},

		// Other Linux
		{name: "Ubuntu", guestOS: "Ubuntu 22.04 LTS", expected: "ubuntu18.04"},
		{name: "Debian", guestOS: "Debian GNU/Linux 11", expected: "debian10"},
		{name: "Fedora", guestOS: "Fedora Linux 38", expected: "fedora31"},
		{name: "SUSE", guestOS: "SUSE Linux Enterprise Server 15", expected: "opensuse15.0"},
		{name: "SLES", guestOS: "SLES 12 SP5", expected: "opensuse15.0"},
		{name: "Generic Linux", guestOS: "Some Linux Distribution", expected: defaultTemplateOS},

		// Fallback
		{name: "Unknown OS", guestOS: "FreeBSD 13", expected: ""},
		{name: "Empty string", guestOS: "", expected: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := mapHypervGuestOS(tc.guestOS)
			if result != tc.expected {
				t.Errorf("mapHypervGuestOS(%q) = %q, want %q", tc.guestOS, result, tc.expected)
			}
		})
	}
}

func TestMapOperatingSystemToTemplate(t *testing.T) {
	tests := []struct {
		name     string
		os       string
		expected string
	}{
		// virt-v2v inspection maps osinfo IDs through osV2VMap to these vSphere-style guest IDs.
		// VMware naming: "Next" suffix = successor (2019srvNext → 2022, 2022srvNext → 2025).
		{name: "Windows 2019", os: "windows2019srv_64Guest", expected: "win2k19"},
		{name: "Windows 2022 (2019srvNext)", os: "windows2019srvNext_64Guest", expected: "win2k22"},
		{name: "Windows 2025 (2022srvNext)", os: "windows2022srvNext_64Guest", expected: "win2k25"},
		{name: "Windows 2016 (9Server)", os: "windows9Server64Guest", expected: "win2k16"},
		{name: "Windows 2012 R2 (8Server)", os: "windows8Server64Guest", expected: "win2k12r2"},
		{name: "Windows 2008 R2 (7Server)", os: "windows7Server64Guest", expected: "win2k8r2"},
		{name: "Windows 10", os: "windows9_64Guest", expected: "win10"},
		{name: "Windows 11", os: "windows11_64Guest", expected: "win11"},
		{name: "RHEL 9", os: "rhel9_64Guest", expected: "rhel9.4"},
		{name: "RHEL 8", os: "rhel8_64Guest", expected: defaultTemplateOS},
		{name: "RHEL 7", os: "rhel7_64Guest", expected: "rhel7.7"},
		{name: "RHEL 10", os: "rhel10_64Guest", expected: "rhel10.0"},
		{name: "CentOS 9", os: "centos9_64Guest", expected: "centos-stream9"},
		{name: "CentOS 8", os: "centos8_64Guest", expected: "centos8"},
		{name: "Ubuntu", os: "ubuntu64Guest", expected: "ubuntu18.04"},
		{name: "Debian", os: "debian10_64Guest", expected: "debian10"},
		{name: "Fedora", os: "fedora64Guest", expected: "fedora31"},
		{name: "SLES", os: "sles15_64Guest", expected: "opensuse15.0"},
		{name: "Generic Linux", os: "genericLinuxGuest", expected: defaultTemplateOS},
		{name: "Empty string", os: "", expected: ""},
		{name: "Unknown OS", os: "otherGuest64", expected: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := mapOperatingSystemToTemplate(tc.os)
			if result != tc.expected {
				t.Errorf("mapOperatingSystemToTemplate(%q) = %q, want %q", tc.os, result, tc.expected)
			}
		})
	}
}

func TestMapHypervGuestOS_TemplateLabels(t *testing.T) {
	guestOS := "Red Hat Enterprise Linux 8.4 (Ootpa)"
	os := mapHypervGuestOS(guestOS)

	expectedLabels := map[string]string{
		"os.template.kubevirt.io/" + os:        "true",
		"workload.template.kubevirt.io/server": "true",
		"flavor.template.kubevirt.io/medium":   "true",
	}

	labels := make(map[string]string)
	labels[fmt.Sprintf(templateOSLabel, os)] = "true"
	labels[templateWorkloadLabel] = "true"
	labels[templateFlavorLabel] = "true"

	if len(labels) != len(expectedLabels) {
		t.Fatalf("expected %d labels, got %d", len(expectedLabels), len(labels))
	}
	for k, v := range expectedLabels {
		if labels[k] != v {
			t.Errorf("label %q = %q, want %q", k, labels[k], v)
		}
	}
}

var builderLog = logging.WithName("hyperv-builder-test")

var _ = Describe("HyperV builder", func() {
	Context("mapMacStaticIps with networkIPMode filtering", func() {
		It("should skip NICs with mode 'none'", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestOS: "Windows Server 2019",
				GuestNetworks: []hyperv.GuestNetwork{
					{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
					{MAC: "00:15:5D:01:02:04", IP: "172.29.3.194", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
				},
			}
			modeByMAC := map[string]string{
				"00:15:5D:01:02:03": "preserve",
				"00:15:5D:01:02:04": "none",
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(ContainSubstring("00:15:5D:01:02:03"))
			Expect(result).NotTo(ContainSubstring("00:15:5D:01:02:04"))
		})

		It("should skip NICs with mode 'dhcp'", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestOS: "Windows Server 2019",
				GuestNetworks: []hyperv.GuestNetwork{
					{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
				},
			}
			modeByMAC := map[string]string{
				"00:15:5D:01:02:03": "dhcp",
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(BeEmpty())
		})

		It("should include NICs not in modeByMAC (backward compat)", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestOS: "Windows Server 2019",
				GuestNetworks: []hyperv.GuestNetwork{
					{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
				},
			}
			modeByMAC := map[string]string{}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(ContainSubstring("00:15:5D:01:02:03"))
		})

		It("should include all NICs when modeByMAC is nil", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestOS: "Windows Server 2019",
				GuestNetworks: []hyperv.GuestNetwork{
					{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
					{MAC: "00:15:5D:01:02:04", IP: "172.29.3.194", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
				},
			}
			result, err := b.mapMacStaticIps(vm, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(ContainSubstring("00:15:5D:01:02:03"))
			Expect(result).To(ContainSubstring("00:15:5D:01:02:04"))
		})

		It("should preserve only marked NICs in a mixed-mode map", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestOS: "Windows Server 2019",
				GuestNetworks: []hyperv.GuestNetwork{
					{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
					{MAC: "00:15:5D:01:02:04", IP: "172.29.3.194", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
					{MAC: "00:15:5D:01:02:05", IP: "172.29.3.195", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
				},
			}
			modeByMAC := map[string]string{
				"00:15:5D:01:02:03": "preserve",
				"00:15:5D:01:02:04": "dhcp",
				"00:15:5D:01:02:05": "none",
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(ContainSubstring("00:15:5D:01:02:03"))
			Expect(result).NotTo(ContainSubstring("00:15:5D:01:02:04"))
			Expect(result).NotTo(ContainSubstring("00:15:5D:01:02:05"))
		})

		// Linux-specific DHCP tests: DHCP mode should be INCLUDED for Linux (for udev rules)
		It("should include NICs with mode 'dhcp' on Linux guests", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestOS: "Red Hat Enterprise Linux 8",
				GuestNetworks: []hyperv.GuestNetwork{
					{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
				},
			}
			modeByMAC := map[string]string{
				"00:15:5D:01:02:03": "dhcp",
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			// DHCP on Linux should include the MAC:IP mapping (for udev rules)
			Expect(result).To(ContainSubstring("00:15:5D:01:02:03"))
		})

		It("should skip mode 'dhcp' only on Windows guests", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestOS: "Windows Server 2019",
				GuestNetworks: []hyperv.GuestNetwork{
					{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
				},
			}
			modeByMAC := map[string]string{
				"00:15:5D:01:02:03": "dhcp",
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			// DHCP on Windows should be skipped (Windows handles DHCP natively)
			Expect(result).To(BeEmpty())
		})

		It("should handle mixed modes correctly for Linux", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestOS: "CentOS 7",
				GuestNetworks: []hyperv.GuestNetwork{
					{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
					{MAC: "00:15:5D:01:02:04", IP: "172.29.3.194", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
					{MAC: "00:15:5D:01:02:05", IP: "172.29.3.195", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
				},
			}
			modeByMAC := map[string]string{
				"00:15:5D:01:02:03": "preserve",
				"00:15:5D:01:02:04": "dhcp",
				"00:15:5D:01:02:05": "none",
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			// On Linux: preserve YES, dhcp YES (for udev rules), none NO
			Expect(result).To(ContainSubstring("00:15:5D:01:02:03"))
			Expect(result).To(ContainSubstring("00:15:5D:01:02:04"))
			Expect(result).NotTo(ContainSubstring("00:15:5D:01:02:05"))
		})
	})

	Context("PodEnvironment with a name-based NetworkMap", func() {
		staticIPsEnv := func(env []core.EnvVar) (string, bool) {
			for _, e := range env {
				if e.Name == "V2V_staticIPs" {
					return e.Value, true
				}
			}
			return "", false
		}
		hasPreserveFlagEnv := func(env []core.EnvVar) bool {
			for _, e := range env {
				if e.Name == "V2V_preserveStaticIPs" && e.Value == "true" {
					return true
				}
			}
			return false
		}

		It("should populate V2V_staticIPs when the plan requests preservation (Defect A)", func() {
			vm := &model.VM{}
			vm.ID = "vm-1"
			vm.Name = "test-vm"
			vm.GuestOS = "Windows Server 2019"
			vm.NICs = []hyperv.NIC{
				{MAC: "00:15:5D:01:02:03", Network: hyperv.Ref{ID: "net-A"}},
			}
			vm.GuestNetworks = []hyperv.GuestNetwork{
				{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
			}

			builder := createBuilder()
			builder.Plan.Spec.PreserveStaticIPs = true
			builder.Source.Inventory = &stubInventory{
				vms: map[string]*model.VM{"vm-1": vm},
				networksByName: map[string]model.Network{
					"network-a": {Resource: model.Resource{ID: "net-A"}},
				},
			}
			builder.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{Map: []v1beta1.NetworkPair{
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-a"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}},
				}},
			}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).NotTo(HaveOccurred())
			staticIPs, found := staticIPsEnv(env)
			Expect(found).To(BeTrue())
			Expect(staticIPs).To(ContainSubstring("00:15:5D:01:02:03"))
			Expect(hasPreserveFlagEnv(env)).To(BeTrue())
		})

		It("should honor a per-network 'none' override on a name-based NetworkMap (Defect B)", func() {
			vm := &model.VM{}
			vm.ID = "vm-1"
			vm.Name = "test-vm"
			vm.GuestOS = "Windows Server 2019"
			vm.NICs = []hyperv.NIC{
				{MAC: "00:15:5D:01:02:03", Network: hyperv.Ref{ID: "net-A"}},
				{MAC: "00:15:5D:01:02:04", Network: hyperv.Ref{ID: "net-B"}},
			}
			vm.GuestNetworks = []hyperv.GuestNetwork{
				{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
				{MAC: "00:15:5D:01:02:04", IP: "172.29.3.194", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
			}

			builder := createBuilder()
			builder.Plan.Spec.PreserveStaticIPs = true
			builder.Source.Inventory = &stubInventory{
				vms: map[string]*model.VM{"vm-1": vm},
				networksByName: map[string]model.Network{
					"network-a": {Resource: model.Resource{ID: "net-A"}},
					"network-b": {Resource: model.Resource{ID: "net-B"}},
				},
			}
			builder.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{Map: []v1beta1.NetworkPair{
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-a"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}},
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-b"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}, NetworkIPMode: v1beta1.NetworkIPModeNone},
				}},
			}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).NotTo(HaveOccurred())
			staticIPs, found := staticIPsEnv(env)
			Expect(found).To(BeTrue())
			Expect(staticIPs).To(ContainSubstring("00:15:5D:01:02:03"))
			Expect(staticIPs).NotTo(ContainSubstring("00:15:5D:01:02:04"))
		})

		It("should honor a per-network 'preserve' override when the plan-level flag is false", func() {
			vm := &model.VM{}
			vm.ID = "vm-1"
			vm.Name = "test-vm"
			vm.GuestOS = "Windows Server 2019"
			vm.NICs = []hyperv.NIC{
				{MAC: "00:15:5D:01:02:03", Network: hyperv.Ref{ID: "net-A"}},
				{MAC: "00:15:5D:01:02:04", Network: hyperv.Ref{ID: "net-B"}},
			}
			vm.GuestNetworks = []hyperv.GuestNetwork{
				{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
				{MAC: "00:15:5D:01:02:04", IP: "172.29.3.194", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
			}

			builder := createBuilder()
			builder.Plan.Spec.PreserveStaticIPs = false
			builder.Source.Inventory = &stubInventory{
				vms: map[string]*model.VM{"vm-1": vm},
				networksByName: map[string]model.Network{
					"network-a": {Resource: model.Resource{ID: "net-A"}},
					"network-b": {Resource: model.Resource{ID: "net-B"}},
				},
			}
			builder.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{Map: []v1beta1.NetworkPair{
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-a"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}, NetworkIPMode: v1beta1.NetworkIPModePreserve},
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-b"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}},
				}},
			}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).NotTo(HaveOccurred())
			staticIPs, found := staticIPsEnv(env)
			Expect(found).To(BeTrue())
			Expect(staticIPs).To(ContainSubstring("00:15:5D:01:02:03"))
			Expect(staticIPs).NotTo(ContainSubstring("00:15:5D:01:02:04"))
		})

		It("Linux DHCP override must not set V2V_preserveStaticIPs when the plan-level flag is true", func() {
			vm := &model.VM{}
			vm.ID = "vm-1"
			vm.Name = "test-vm"
			vm.GuestOS = "Red Hat Enterprise Linux 8"
			vm.NICs = []hyperv.NIC{
				{MAC: "00:15:5D:01:02:03", Network: hyperv.Ref{ID: "net-A"}},
			}
			vm.GuestNetworks = []hyperv.GuestNetwork{
				{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
			}

			builder := createBuilder()
			builder.Plan.Spec.PreserveStaticIPs = true
			builder.Source.Inventory = &stubInventory{
				vms: map[string]*model.VM{"vm-1": vm},
				networksByName: map[string]model.Network{
					"network-a": {Resource: model.Resource{ID: "net-A"}},
				},
			}
			builder.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{Map: []v1beta1.NetworkPair{
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-a"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}, NetworkIPMode: v1beta1.NetworkIPModeDHCP},
				}},
			}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).NotTo(HaveOccurred())
			staticIPs, found := staticIPsEnv(env)
			Expect(found).To(BeTrue(), "Linux DHCP still needs V2V_staticIPs for udev naming")
			Expect(staticIPs).To(ContainSubstring("00:15:5D:01:02:03"))
			Expect(hasPreserveFlagEnv(env)).To(BeFalse(), "networkIPMode=dhcp must override plan-level PreserveStaticIPs")
		})

		It("should fail when a NetworkMap source cannot be resolved", func() {
			vm := &model.VM{}
			vm.ID = "vm-1"
			vm.Name = "test-vm"
			vm.GuestOS = "Windows Server 2019"
			vm.NICs = []hyperv.NIC{
				{MAC: "00:15:5D:01:02:03", Network: hyperv.Ref{ID: "net-A"}},
			}
			vm.GuestNetworks = []hyperv.GuestNetwork{
				{MAC: "00:15:5D:01:02:03", IP: "172.29.3.193", Origin: hyperv.OriginManual, PrefixLength: 16, Gateway: "172.29.3.1"},
			}

			builder := createBuilder()
			builder.Plan.Spec.PreserveStaticIPs = true
			builder.Source.Inventory = &stubInventory{
				vms: map[string]*model.VM{"vm-1": vm},
			}
			builder.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{Map: []v1beta1.NetworkPair{
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "missing-network"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}, NetworkIPMode: v1beta1.NetworkIPModeNone},
				}},
			}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).To(HaveOccurred())
			_, found := staticIPsEnv(env)
			Expect(found).To(BeFalse())
		})
	})

})

func createBuilder() *Builder {
	return &Builder{
		Context: &plancontext.Context{
			Plan: &v1beta1.Plan{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-plan",
					Namespace: "test",
				},
			},
			Log: builderLog,
		},
	}
}

func mapNetworksTestBuilder(hasUDN, preserveStaticIPs bool) *Builder {
	scheme := runtime.NewScheme()
	_ = core.AddToScheme(scheme)
	_ = k8snet.AddToScheme(scheme)

	ns := &core.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}}
	objs := []runtime.Object{ns}
	if hasUDN {
		ns.Labels = map[string]string{"k8s.ovn.org/primary-user-defined-network": ""}
		objs = append(objs, &k8snet.NetworkAttachmentDefinition{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "udn-nad",
				Namespace: "test-ns",
				Labels:    map[string]string{"k8s.ovn.org/user-defined-network": ""},
			},
		})
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objs...).Build()
	networkMap := &v1beta1.NetworkMap{
		Spec: v1beta1.NetworkMapSpec{
			Map: []v1beta1.NetworkPair{{
				Source:      v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-a"}},
				Destination: v1beta1.DestinationNetwork{Type: Pod},
			}},
		},
	}
	builder := &Builder{
		Context: &plancontext.Context{
			Plan: &v1beta1.Plan{
				ObjectMeta: metav1.ObjectMeta{Name: "test-plan", Namespace: "test-ns"},
				Spec: v1beta1.PlanSpec{
					TargetNamespace:   "test-ns",
					PreserveStaticIPs: preserveStaticIPs,
				},
			},
			Destination: plancontext.Destination{Client: cl},
			Source: plancontext.Source{
				Inventory: &stubInventory{
					networksByName: map[string]model.Network{
						"network-a": {Resource: model.Resource{ID: "net-A"}},
					},
				},
			},
			Log: builderLog,
		},
	}
	builder.Map.Network = networkMap
	return builder
}

func TestMapNetworksUDN(t *testing.T) {
	origStatic := settings.Settings.StaticUdnIpAddresses
	origMac := settings.Settings.UdnSupportsMac
	t.Cleanup(func() {
		settings.Settings.StaticUdnIpAddresses = origStatic
		settings.Settings.UdnSupportsMac = origMac
	})

	vm := &model.VM{}
	vm.NICs = []hyperv.NIC{{MAC: "00:15:5d:7a:44:00", Network: hyperv.Ref{ID: "net-A"}}}
	vm.GuestNetworks = []hyperv.GuestNetwork{
		{MAC: "00:15:5d:7a:44:00", IP: "10.201.0.10", Origin: hyperv.OriginManual, PrefixLength: 24},
	}
	spec := func() *cnv.VirtualMachineSpec {
		return &cnv.VirtualMachineSpec{
			Template: &cnv.VirtualMachineInstanceTemplateSpec{},
		}
	}

	t.Run("pod destination without UDN uses masquerade", func(t *testing.T) {
		settings.Settings.StaticUdnIpAddresses = true
		settings.Settings.UdnSupportsMac = true
		builder := mapNetworksTestBuilder(false, true)
		object := spec()
		if err := builder.mapNetworks(vm, object); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		ifaces := object.Template.Spec.Domain.Devices.Interfaces
		if len(ifaces) != 1 {
			t.Fatalf("expected 1 interface, got %d", len(ifaces))
		}
		if ifaces[0].Masquerade == nil {
			t.Fatal("expected masquerade binding")
		}
		if ifaces[0].Binding != nil {
			t.Fatalf("expected no plugin binding, got %+v", ifaces[0].Binding)
		}
		if ifaces[0].MacAddress != "00:15:5d:7a:44:00" {
			t.Fatalf("MacAddress = %q, want source MAC", ifaces[0].MacAddress)
		}
	})

	t.Run("pod destination with UDN uses l2bridge", func(t *testing.T) {
		settings.Settings.StaticUdnIpAddresses = true
		settings.Settings.UdnSupportsMac = false
		builder := mapNetworksTestBuilder(true, true)
		object := spec()
		if err := builder.mapNetworks(vm, object); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		ifaces := object.Template.Spec.Domain.Devices.Interfaces
		if len(ifaces) != 1 {
			t.Fatalf("expected 1 interface, got %d", len(ifaces))
		}
		if ifaces[0].Masquerade != nil {
			t.Fatal("expected no masquerade on UDN")
		}
		if ifaces[0].Binding == nil || ifaces[0].Binding.Name != planbase.UdnL2bridge {
			t.Fatalf("expected l2bridge binding, got %+v", ifaces[0].Binding)
		}
		if ifaces[0].MacAddress != "" {
			t.Fatalf("expected empty MAC when UdnSupportsMac=false, got %q", ifaces[0].MacAddress)
		}
		ann := object.Template.ObjectMeta.Annotations[planbase.AnnStaticUdnIp]
		if ann == "" {
			t.Fatal("expected static UDN IP annotation")
		}
		var parsed map[string][]string
		if err := json.Unmarshal([]byte(ann), &parsed); err != nil {
			t.Fatalf("unmarshal annotation: %v", err)
		}
		if got := parsed["net-0"]; len(got) != 1 || got[0] != "10.201.0.10" {
			t.Fatalf("annotation net-0 = %v, want [10.201.0.10]", got)
		}
	})

	t.Run("UDN without PreserveStaticIPs skips annotation", func(t *testing.T) {
		settings.Settings.StaticUdnIpAddresses = true
		settings.Settings.UdnSupportsMac = true
		builder := mapNetworksTestBuilder(true, false)
		object := spec()
		if err := builder.mapNetworks(vm, object); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if object.Template.ObjectMeta.Annotations != nil {
			if _, ok := object.Template.ObjectMeta.Annotations[planbase.AnnStaticUdnIp]; ok {
				t.Fatal("did not expect static UDN IP annotation")
			}
		}
	})
}

// PVCs created before path-derived disk IDs carry the legacy positional IDs.
func TestMapDisksMatchesLegacyPositionalPVC(t *testing.T) {
	vm := &model.VM{
		VM1: model.VM1{
			VM0: model.Resource{ID: "vm-uuid", Name: "vm"},
			Disks: []hyperv.Disk{
				{Base: hyperv.Base{ID: "vm-uuid-disk-9f2a1b3c5d7e4f60"}},
			},
		},
	}
	pvcs := []*core.PersistentVolumeClaim{{
		ObjectMeta: metav1.ObjectMeta{
			Name: "pvc-legacy",
			Annotations: map[string]string{
				planbase.AnnDiskSource: "vm-uuid-disk-0",
			},
		},
	}}

	object := &cnv.VirtualMachineSpec{Template: &cnv.VirtualMachineInstanceTemplateSpec{}}
	createBuilder().mapDisks(vm, pvcs, object)

	if len(object.Template.Spec.Volumes) != 1 || len(object.Template.Spec.Domain.Devices.Disks) != 1 {
		t.Errorf("legacy positional PVC must map the disk, got %d volumes",
			len(object.Template.Spec.Volumes))
	}
}
