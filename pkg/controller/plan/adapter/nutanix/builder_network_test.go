package nutanix

import (
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	provmodel "github.com/kubev2v/forklift/pkg/controller/provider/model/nutanix"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/nutanix"
	v2vconfig "github.com/kubev2v/forklift/pkg/virt-v2v/config"
)

const (
	dhcpSubnet   = "subnet-dhcp"
	staticSubnet = "subnet-static"
)

func networkPair(subnet, destinationType string, mode api.NetworkIPMode) api.NetworkPair {
	return api.NetworkPair{
		Source:        api.NetworkSourceRef{Ref: ref.Ref{ID: subnet}},
		Destination:   api.DestinationNetwork{Type: destinationType},
		NetworkIPMode: mode,
	}
}

func networkTestContext(vm *model.VM, preserveStaticIPs bool, pairs ...api.NetworkPair) *plancontext.Context {
	ctx := &plancontext.Context{
		Plan:   &api.Plan{Spec: api.PlanSpec{PreserveStaticIPs: preserveStaticIPs}},
		Source: plancontext.Source{Inventory: &fakeInventory{vm: vm}},
	}
	if pairs != nil {
		ctx.Map.Network = &api.NetworkMap{Spec: api.NetworkMapSpec{Map: pairs}}
	}
	return ctx
}

func TestMapLinuxMacToIP(t *testing.T) {
	dhcpNIC := provmodel.NIC{
		MACAddress:  "50:6b:8d:89:94:55",
		SubnetUUID:  dhcpSubnet,
		IPAddresses: []string{"10.46.253.113"},
	}
	staticNIC := provmodel.NIC{
		MACAddress:  "50:6b:8d:9a:66:ab",
		SubnetUUID:  staticSubnet,
		IPAddresses: []string{"192.168.10.19"},
		StaticIPConfigs: []provmodel.StaticIPConfig{
			{IP: "192.168.10.19", Prefix: 24, Gateway: "192.168.10.254"},
		},
	}
	staticNICWithoutGuestTools := staticNIC
	staticNICWithoutGuestTools.StaticIPConfigs = nil

	tests := []struct {
		name     string
		nics     []provmodel.NIC
		preserve bool
		pairs    []api.NetworkPair
		want     string
	}{
		{
			name:     "dhcp NIC in preserve mode is included, static NIC is left to V2V_staticIPs",
			nics:     []provmodel.NIC{dhcpNIC, staticNIC},
			preserve: true,
			pairs: []api.NetworkPair{
				networkPair(dhcpSubnet, "pod", ""),
				networkPair(staticSubnet, "multus", ""),
			},
			want: "50:6b:8d:89:94:55:ip:10.46.253.113",
		},
		{
			name:     "static NIC without guest tools data is included",
			nics:     []provmodel.NIC{staticNICWithoutGuestTools},
			preserve: true,
			want:     "50:6b:8d:9a:66:ab:ip:192.168.10.19",
		},
		{
			name:  "networkIPMode dhcp is included without preserveStaticIPs",
			nics:  []provmodel.NIC{dhcpNIC},
			pairs: []api.NetworkPair{networkPair(dhcpSubnet, "pod", api.NetworkIPModeDHCP)},
			want:  "50:6b:8d:89:94:55:ip:10.46.253.113",
		},
		{
			name:     "networkIPMode none is excluded",
			nics:     []provmodel.NIC{dhcpNIC},
			preserve: true,
			pairs:    []api.NetworkPair{networkPair(dhcpSubnet, "pod", api.NetworkIPModeNone)},
			want:     "",
		},
		{
			name:     "ignored network is excluded",
			nics:     []provmodel.NIC{dhcpNIC},
			preserve: true,
			pairs:    []api.NetworkPair{networkPair(dhcpSubnet, planbase.Ignored, api.NetworkIPModeDHCP)},
			want:     "",
		},
		{
			name: "nothing is included when preserveStaticIPs is off",
			nics: []provmodel.NIC{dhcpNIC, staticNICWithoutGuestTools},
			want: "",
		},
		{
			name: "IPv6, link-local, invalid and duplicate addresses are skipped",
			nics: []provmodel.NIC{{
				MACAddress: "50:6b:8d:89:94:55",
				SubnetUUID: dhcpSubnet,
				IPAddresses: []string{
					"fe80::1", "2001:db8::10", "169.254.6.245", "not-an-ip",
					"10.46.253.113", "10.46.253.113", "10.46.253.114",
				},
			}},
			preserve: true,
			want:     "50:6b:8d:89:94:55:ip:10.46.253.113_50:6b:8d:89:94:55:ip:10.46.253.114",
		},
		{
			name: "address reported on two selected NICs is skipped, unique addresses are kept",
			nics: []provmodel.NIC{
				{MACAddress: "50:6b:8d:89:94:55", SubnetUUID: dhcpSubnet, IPAddresses: []string{"192.168.1.10", "10.46.253.113"}},
				{MACAddress: "50:6b:8d:9a:66:ab", SubnetUUID: staticSubnet, IPAddresses: []string{"192.168.1.10"}},
			},
			preserve: true,
			want:     "50:6b:8d:89:94:55:ip:10.46.253.113",
		},
		{
			name: "address shared with a NIC that isn't selected is skipped",
			nics: []provmodel.NIC{
				{MACAddress: "50:6b:8d:89:94:55", SubnetUUID: dhcpSubnet, IPAddresses: []string{"192.168.1.10"}},
				{MACAddress: "50:6b:8d:9a:66:ab", SubnetUUID: staticSubnet, IPAddresses: []string{"192.168.1.10"}},
			},
			preserve: true,
			pairs: []api.NetworkPair{
				networkPair(dhcpSubnet, "pod", ""),
				networkPair(staticSubnet, "multus", api.NetworkIPModeNone),
			},
			want: "",
		},
		{
			name: "address shared with another NIC's static IP configuration is skipped",
			nics: []provmodel.NIC{
				{MACAddress: "50:6b:8d:89:94:55", SubnetUUID: dhcpSubnet, IPAddresses: []string{"192.168.10.19"}},
				{
					MACAddress:      "50:6b:8d:9a:66:ab",
					SubnetUUID:      staticSubnet,
					StaticIPConfigs: []provmodel.StaticIPConfig{{IP: "192.168.10.19", Prefix: 24}},
				},
			},
			preserve: true,
			want:     "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vm := &model.VM{}
			vm.NICs = tt.nics
			got := mapLinuxMacToIP(vm, networkTestContext(vm, tt.preserve, tt.pairs...))
			if got != tt.want {
				t.Errorf("mapLinuxMacToIP() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPodEnvironmentSplitsStaticAndLinuxMacToIP(t *testing.T) {
	vm := &model.VM{}
	vm.ID = "vm-1"
	vm.Name = "mtv-rhel9"
	vm.NICs = []provmodel.NIC{
		{
			MACAddress:  "50:6b:8d:89:94:55",
			SubnetUUID:  dhcpSubnet,
			IPAddresses: []string{"10.46.253.113"},
		},
		{
			MACAddress:  "50:6b:8d:9a:66:ab",
			SubnetUUID:  staticSubnet,
			IPAddresses: []string{"192.168.10.19"},
			StaticIPConfigs: []provmodel.StaticIPConfig{
				{IP: "192.168.10.19", Prefix: 24, Gateway: "192.168.10.254"},
			},
		},
	}
	builder := &Builder{Context: networkTestContext(vm, true,
		networkPair(dhcpSubnet, "pod", ""),
		networkPair(staticSubnet, "multus", ""),
	)}

	env, err := builder.PodEnvironment(ref.Ref{ID: vm.ID}, nil)
	if err != nil {
		t.Fatalf("PodEnvironment() error = %v", err)
	}
	values := map[string]string{}
	for _, e := range env {
		values[e.Name] = e.Value
	}
	if got, want := values["V2V_staticIPs"], "50:6b:8d:9a:66:ab:ip:192.168.10.19,192.168.10.254,24"; got != want {
		t.Errorf("V2V_staticIPs = %q, want %q", got, want)
	}
	if got, want := values[v2vconfig.EnvLinuxMacToIPName], "50:6b:8d:89:94:55:ip:10.46.253.113"; got != want {
		t.Errorf("%s = %q, want %q", v2vconfig.EnvLinuxMacToIPName, got, want)
	}
}

func TestPodEnvironmentOmitsEmptyLinuxMacToIP(t *testing.T) {
	vm := &model.VM{}
	vm.ID = "vm-1"
	vm.NICs = []provmodel.NIC{{
		MACAddress:  "50:6b:8d:89:94:55",
		SubnetUUID:  dhcpSubnet,
		IPAddresses: []string{"10.46.253.113"},
	}}
	builder := &Builder{Context: networkTestContext(vm, false)}

	env, err := builder.PodEnvironment(ref.Ref{ID: vm.ID}, nil)
	if err != nil {
		t.Fatalf("PodEnvironment() error = %v", err)
	}
	for _, e := range env {
		if e.Name == v2vconfig.EnvLinuxMacToIPName {
			t.Errorf("unexpected %s = %q", e.Name, e.Value)
		}
	}
}
