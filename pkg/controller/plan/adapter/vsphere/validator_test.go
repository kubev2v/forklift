//nolint:nilnil
package vsphere

import (
	"errors"

	v1beta1 "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	planapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/provider"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	"github.com/kubev2v/forklift/pkg/controller/provider/web/base"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/validation"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

var ErrNotImplemented = errors.New("not implemented")

// Mock inventory struct and methods for testing
type mockInventory struct {
	host           *model.Host
	cluster        model.Cluster
	ds             model.Datastore
	datastores     map[string]model.Datastore // keyed by ID; used when tests need more than one datastore
	vm             model.VM
	networks       map[string]model.Network // keyed by ID
	networksByName map[string]model.Network // keyed by name; used for name-based NetworkMap sources
	customDefs     []model.CustomFieldDef   // global custom field definitions
}

// defaultVM returns a VM with sensible defaults for testing
func defaultVM() model.VM {
	return model.VM{
		ToolsStatus:        ToolsOk,           // default: tools installed
		ToolsRunningStatus: GuestToolsRunning, // default: tools running
		ToolsVersionStatus: GuestToolsCurrent, // default: tools current
		VM1: model.VM1{
			VM0: model.VM0{
				ID:   "test-vm-id",
				Name: "test-vm",
			},
			PowerState: "poweredOn", // default state
			Disks: []vsphere.Disk{
				{
					File:           "[datastore1] VMs/test-vm/test-vm-disk1.vmdk",
					WinDriveLetter: "c",
					Capacity:       1024,
				},
				{
					File:           "[datastore1] VMs/test-vm/test-vm-disk2.vmdk",
					WinDriveLetter: "d",
					Capacity:       2048,
				},
			},
		},
	}
}

func (m *mockInventory) Find(resource interface{}, ref ref.Ref) error {
	switch res := resource.(type) {
	case *model.Datastore:
		if m.datastores != nil {
			if ds, ok := m.datastores[ref.ID]; ok {
				*res = ds
				return nil
			}
		}
		*res = m.ds
	case *model.Workload:
		*res = model.Workload{VM: m.vm}
		if ref.Name == "full_guest_network" {
			res.GuestNetworks = append(res.GuestNetworks, vsphere.GuestNetwork{MAC: "mac2"})
		}
		if ref.Name == "not_windows_guest" {
			res.GuestID = "rhel8_64Guest"
		}
		if ref.Name == "nics_no_guest_networks" {
			res.GuestNetworks = nil
		}
		if ref.Name == "missing_from_inventory" {
			return base.NotFoundError{}
		}
	case *model.Network:
		if m.networks != nil {
			if net, ok := m.networks[ref.ID]; ok {
				*res = net
				return nil
			}
		}
		if ref.ID == "" && m.networksByName != nil {
			if net, ok := m.networksByName[ref.Name]; ok {
				*res = net
				return nil
			}
		}
		return base.NotFoundError{}
	case *model.VM:
		if ref.Name == "missing_from_inventory" {
			return base.NotFoundError{}
		}
		// Use m.vm if set, otherwise use default VM
		if m.vm.ID != "" {
			*res = m.vm
		} else {
			*res = defaultVM()
		}
		if ref.Name == "empty_disk_vm" {
			res.Disks = []vsphere.Disk{}
		}
		// Test cases for GuestToolsInstalled
		switch ref.Name {
		case "tools_not_installed":
			res.ToolsStatus = ToolsNotInstalled
		case "tools_not_running":
			res.ToolsStatus = ToolsOk
			res.ToolsRunningStatus = GuestToolsNotRunning
		case "tools_status_unknown":
			res.ToolsStatus = "" // Empty status (encrypted VM scenario)
		case "tools_status_null":
			res.ToolsStatus = "null" // Null status (encrypted VM scenario)
		case "tools_status_nil":
			res.ToolsStatus = "<nil>" // fmt.Sprint(nil) result (encrypted VM scenario)
		case "vm_powered_off":
			res.PowerState = "poweredOff"
			res.ToolsStatus = ToolsNotInstalled // Should be ignored when powered off
		case "tools_unmanaged":
			res.ToolsVersionStatus = GuestToolsUnmanaged
		}
	}
	return nil
}

func (m *mockInventory) Finder() web.Finder {
	return nil
}

func (m *mockInventory) Get(resource interface{}, id string) error {
	switch r := resource.(type) {
	case *model.Host:
		if m.host != nil {
			*r = *m.host
		} else {
			r.ID = id
			r.Path = "/Datacenter/host/test-cluster/test-host"
		}
	case *model.Cluster:
		*r = m.cluster
	}
	return nil
}

func (m *mockInventory) Host(ref *ref.Ref) (interface{}, error) {
	return nil, nil
}

func (m *mockInventory) List(list interface{}, param ...web.Param) error {
	switch v := list.(type) {
	case *[]model.CustomFieldDef:
		*v = m.customDefs
	}
	return nil
}

func (m *mockInventory) Network(ref *ref.Ref) (interface{}, error) {
	return nil, ErrNotImplemented

}

func (m *mockInventory) Storage(ref *ref.Ref) (interface{}, error) {
	return nil, ErrNotImplemented
}

func (m *mockInventory) VM(ref *ref.Ref) (interface{}, error) {
	return nil, ErrNotImplemented
}

func (m *mockInventory) Watch(resource interface{}, h web.EventHandler) (*web.Watch, error) {
	return nil, ErrNotImplemented
}

func (m *mockInventory) Workload(ref *ref.Ref) (interface{}, error) {
	return nil, ErrNotImplemented
}

var _ = Describe("vsphere validation tests", func() {
	Describe("validateStaticIPs", func() {
		DescribeTable("should validate Static IPs correctly",
			func(vmName string, staticIPs, shouldError bool) {
				plan := createPlan()
				ctx := plancontext.Context{
					Plan: plan,
					Source: plancontext.Source{Inventory: &mockInventory{
						vm: model.VM{
							VM1: model.VM1{
								VM0: model.VM0{
									ID:   "test-vm-id",
									Name: "test",
								},
								PowerState: "poweredOn",
							},
							GuestNetworks: []vsphere.GuestNetwork{
								{MAC: "mac1", Origin: "STATIC", IP: "192.168.1.5", PrefixLength: 24},
								{MAC: "mac2", Origin: "DHCP", IP: ""},
							},
							NICs: []vsphere.NIC{
								{MAC: "mac1"},
								{MAC: "mac2"},
							},
						},
					}},
				}
				plan.Spec.PreserveStaticIPs = staticIPs
				validator := &Validator{
					Context: &ctx,
				}
				ok, err := validator.StaticIPs(ref.Ref{Name: vmName})
				if shouldError {
					Expect(ok).To(BeFalse())
				} else {
					Expect(err).NotTo(HaveOccurred())
					Expect(ok).To(BeTrue())
				}
			},

			// Directly declare entries here
			Entry("when the vm doesn't have static ips, and the plan set with static ip", "test", true, false),
			Entry("when the vm doesn't have static ips, and the plan set without static ip", "test", false, false),
			Entry("when the vm have static ips, and the plan set with static ip", "full_guest_network", true, false),
			Entry("when the vm have static ips, and the plan set without static ip", "test", false, false),
			Entry("when the vm doesn't have static ips, and the plan set without static ip, vm is non-windows", "not_windows_guest", false, false),
			Entry("when the vm doesn't have static ips, and the plan set with static ip, vm is non-windows", "not_windows_guest", true, false),
			Entry("when the vm has NICs but no guest networks, and the plan set with static ip", "nics_no_guest_networks", true, true),
			Entry("when the vm doesn't exist", "missing_from_inventory", true, true),
		)
	})

	Describe("extractDiskFileName", func() {
		DescribeTable("should extract filename from vSphere disk path",
			func(input, expected string) {
				result := extractDiskFileName(input)
				Expect(result).To(Equal(expected))
			},

			// Standard vSphere disk paths
			Entry("datastore with folder", "[datastore1] folder/vm-disk.vmdk", "vm-disk.vmdk"),
			Entry("datastore without folder", "[datastore1] vm-disk.vmdk", "vm-disk.vmdk"),
			Entry("nested folders", "[datastore1] folder/subfolder/vm-disk.vmdk", "vm-disk.vmdk"),
			Entry("windows-style paths", "[datastore1] folder\\vm-disk.vmdk", "vm-disk.vmdk"),
			Entry("mixed separators", "[datastore1] folder\\subfolder/vm-disk.vmdk", "vm-disk.vmdk"),

			// Edge cases
			Entry("just filename", "vm-disk.vmdk", "vm-disk.vmdk"),
			Entry("empty string", "", ""),
			Entry("path ending with separator", "[datastore1] folder/", ""),
			Entry("no separators", "vm-disk.vmdk", "vm-disk.vmdk"),

			// Real-world examples
			Entry("typical vSphere path", "[datastore1] VMs/test-vm/test-vm.vmdk", "test-vm.vmdk"),
			Entry("shared disk path", "[shared-storage] shared/shared-disk.vmdk", "shared-disk.vmdk"),
		)
	})

	Describe("PVCNameTemplate", func() {
		DescribeTable("should validate PVC name templates correctly",
			func(template, vmName string, shouldPass bool, errorSubstring string) {
				plan := createPlan()
				plan.Spec.PVCNameTemplate = template
				plan.Name = "test-plan"
				ctx := plancontext.Context{
					Plan: plan,
					Source: plancontext.Source{
						Inventory: &mockInventory{
							vm: model.VM{
								VM1: model.VM1{
									VM0: model.VM0{
										ID:   "test-vm-id",
										Name: "test",
									},
									Disks: []vsphere.Disk{
										{
											File:           "[datastore1] VMs/test-vm-test-vm-disk1.vmdk",
											WinDriveLetter: "c",
											Capacity:       1024,
										},
										{
											File:           "[datastore1] VMs/test-vm-test-vm-disk2.vmdk",
											WinDriveLetter: "d",
											Capacity:       2048,
										},
									},
								},
							},
						}},
				}
				validator := &Validator{
					Context: &ctx,
				}

				ok, err := validator.PVCNameTemplate(ref.Ref{Name: vmName, ID: "test-vm-id"}, template)

				if shouldPass {
					Expect(err).NotTo(HaveOccurred())
					Expect(ok).To(BeTrue())
				} else {
					if errorSubstring != "" {
						Expect(err).To(HaveOccurred())
						Expect(err.Error()).To(ContainSubstring(errorSubstring))
					}
					Expect(ok).To(BeFalse())
				}
			},

			// Valid templates
			Entry("valid simple template", "{{.VmName}}-disk-{{.DiskIndex}}", "test", true, ""),
			Entry("valid template with plan name", "{{.PlanName}}-{{.VmName}}-{{.DiskIndex}}", "test", true, ""),
			Entry("valid template with filename", "{{.FileName | trimSuffix \".vmdk\"}}", "test", true, ""),
			Entry("valid template with drive letter", "disk-{{.WinDriveLetter}}", "test", true, ""),
			Entry("valid template with conditional", "{{if eq .DiskIndex .RootDiskIndex}}root{{else}}data{{end}}-{{.DiskIndex}}", "test", true, ""),
			Entry("valid template with VmId", "{{.PlanName}}-{{.VmId}}", "test", true, ""),
			Entry("valid universal default template", "{{trunc 15 .PlanName}}-{{trunc 15 .TargetVmName}}-disk-{{.DiskIndex}}", "test", true, ""),

			// Invalid templates - syntax errors
			Entry("invalid template syntax", "{{.VmName", "test", false, "Invalid template syntax"),
			Entry("invalid template field", "{{.InvalidField}}", "test", false, "can't evaluate field InvalidField"),

			// Invalid templates - empty output
			Entry("template with empty result", "{{ if false }}test{{ end }}", "test", false, "output is empty"),

			// Invalid templates - invalid DNS1123 labels
			Entry("template with invalid characters", "{{.VmName}}_invalid_underscore_{{.DiskIndex}}", "test", false, "invalid k8s label"),
			Entry("template with uppercase", "{{.VmName | upper}}-{{.DiskIndex}}", "test", false, "invalid k8s label"),

			// VM not found error
			Entry("VM not found in inventory", "{{.VmName}}-{{.DiskIndex}}", "missing_from_inventory", false, "not found"),
		)

		It("should handle VM with empty disks", func() {
			plan := createPlan()
			plan.Spec.PVCNameTemplate = "{{.VmName}}-disk-{{.DiskIndex}}"
			ctx := plancontext.Context{
				Plan:   plan,
				Source: plancontext.Source{Inventory: &mockInventory{}},
			}
			validator := &Validator{
				Context: &ctx,
			}

			ok, err := validator.PVCNameTemplate(ref.Ref{Name: "empty_disk_vm", ID: "test-vm-id"}, "{{.VmName}}-disk-{{.DiskIndex}}")
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(BeTrue())
		})

		It("should validate the default PVC template for a dotted VM name", func() {
			plan := createPlan()
			ctx := plancontext.Context{
				Plan: plan,
				Source: plancontext.Source{
					Inventory: &mockInventory{
						vm: model.VM{
							VM1: model.VM1{
								VM0:   model.VM0{ID: "test-vm-id", Name: "mtv-func.win2019_79"},
								Disks: []vsphere.Disk{{File: "[datastore1] vm-1/disk.vmdk"}},
							},
						},
					},
				},
			}
			validator := &Validator{Context: &ctx}

			ok, err := validator.PVCNameTemplate(ref.Ref{ID: "test-vm-id"}, planbase.DefaultPVCNameTemplate)

			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(BeTrue())
		})

		It("should use VM-level template over plan-level template", func() {
			plan := createPlan()
			plan.Spec.PVCNameTemplate = "plan-{{.VmName}}-{{.DiskIndex}}"
			// Add VM with specific template
			plan.Spec.VMs = []planapi.VM{
				{
					Ref:             ref.Ref{Name: "test", ID: "test-vm-id"},
					PVCNameTemplate: "vm-{{.VmName}}-{{.DiskIndex}}",
				},
			}

			ctx := plancontext.Context{
				Plan:   plan,
				Source: plancontext.Source{Inventory: &mockInventory{}},
			}
			validator := &Validator{
				Context: &ctx,
			}

			ok, err := validator.PVCNameTemplate(ref.Ref{Name: "test", ID: "test-vm-id"}, "vm-{{.VmName}}-{{.DiskIndex}}")
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(BeTrue())

			// VM template validation is now done directly with the passed parameter
		})
	})

	Describe("GuestToolsInstalled", func() {
		DescribeTable("should validate VMware Tools status correctly",
			func(vmName string, expectedOk bool, shouldError bool) {
				provider := &v1beta1.Provider{Spec: v1beta1.ProviderSpec{Type: &[]v1beta1.ProviderType{v1beta1.VSphere}[0]}}
				validator := &Validator{
					Context: &plancontext.Context{},
				}
				validator.Source = plancontext.Source{Provider: provider}
				validator.Source.Inventory = &mockInventory{}

				vmRef := ref.Ref{Name: vmName}
				ok, err := validator.GuestToolsInstalled(vmRef)

				if shouldError {
					Expect(err).To(HaveOccurred())
				} else {
					Expect(err).NotTo(HaveOccurred())
					Expect(ok).To(Equal(expectedOk))
				}
			},

			// Success cases
			Entry("when VMware Tools are installed and running", "default_vm", true, false),

			// Critical cases - powered on VMs with tools issues
			Entry("when VMware Tools are not installed", "tools_not_installed", false, false),
			Entry("when VMware Tools are not running", "tools_not_running", false, false),

			// Unmanaged tools (open-vm-tools) should pass validation
			Entry("when VMware Tools are unmanaged (open-vm-tools)", "tools_unmanaged", true, false),

			// Encrypted/unknown tools status must block when VM is powered on
			Entry("when VMware Tools status is empty (encrypted VM) -> block", "tools_status_unknown", false, false),
			Entry("when VMware Tools status is null (encrypted VM) -> block", "tools_status_null", false, false),
			Entry("when VMware Tools status is <nil> (encrypted VM) -> block", "tools_status_nil", false, false),

			// Powered off VMs should pass validation
			Entry("when VM is powered off (tools status ignored)", "vm_powered_off", true, false),

			// Error cases
			Entry("when VM is missing from inventory", "missing_from_inventory", false, true),
		)
	})

	Describe("NICNetworkRefs + ValidatePodNetworkDuplicates", func() {
		It("should return no refs for VM with no NICs", func() {
			plan := createPlan()
			ctx := plancontext.Context{
				Plan: plan,
				Source: plancontext.Source{Inventory: &mockInventory{
					vm: model.VM{
						VM1: model.VM1{VM0: model.VM0{ID: "vm-1", Name: "test"}},
					},
				}},
			}
			validator := &Validator{Context: &ctx}
			nicRefs, err := validator.NICNetworkRefs(ref.Ref{Name: "test"})
			Expect(err).NotTo(HaveOccurred())
			Expect(nicRefs).To(BeEmpty())
		})

		It("should return ok when no duplicate NADs exist", func() {
			plan := createPlan()
			plan.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{
					Map: []v1beta1.NetworkPair{
						{
							Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}},
							Destination: v1beta1.DestinationNetwork{
								Type:      "multus",
								Namespace: "ns1",
								Name:      "nad-a",
							},
						},
						{
							Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{ID: "net-2"}},
							Destination: v1beta1.DestinationNetwork{
								Type:      "multus",
								Namespace: "ns1",
								Name:      "nad-b",
							},
						},
					},
				},
			}
			ctx := plancontext.Context{
				Plan: plan,
				Source: plancontext.Source{Inventory: &mockInventory{
					vm: model.VM{
						VM1: model.VM1{
							VM0: model.VM0{ID: "vm-1", Name: "test"},
						},
						NICs: []vsphere.NIC{
							{Network: vsphere.Ref{ID: "net-1"}, MAC: "aa:bb:cc:dd:ee:01"},
							{Network: vsphere.Ref{ID: "net-2"}, MAC: "aa:bb:cc:dd:ee:02"},
						},
					},
				}},
			}
			validator := &Validator{Context: &ctx}
			nicRefs, err := validator.NICNetworkRefs(ref.Ref{Name: "test"})
			Expect(err).NotTo(HaveOccurred())
			foundPodDup := planbase.ValidatePodNetworkDuplicates(nicRefs, plan.Map.Network)
			Expect(foundPodDup).To(BeFalse())
		})

		It("should allow two NICs on same source network mapped to same NAD", func() {
			plan := createPlan()
			plan.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{
					Map: []v1beta1.NetworkPair{
						{
							Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}},
							Destination: v1beta1.DestinationNetwork{
								Type:      "multus",
								Namespace: "ns1",
								Name:      "nad-a",
							},
						},
					},
				},
			}
			ctx := plancontext.Context{
				Plan: plan,
				Source: plancontext.Source{Inventory: &mockInventory{
					vm: model.VM{
						VM1: model.VM1{
							VM0: model.VM0{ID: "vm-1", Name: "test"},
						},
						NICs: []vsphere.NIC{
							{Network: vsphere.Ref{ID: "net-1"}, MAC: "aa:bb:cc:dd:ee:01"},
							{Network: vsphere.Ref{ID: "net-1"}, MAC: "aa:bb:cc:dd:ee:02"},
						},
					},
				}},
			}
			validator := &Validator{Context: &ctx}
			nicRefs, err := validator.NICNetworkRefs(ref.Ref{Name: "test"})
			Expect(err).NotTo(HaveOccurred())
			foundPodDup := planbase.ValidatePodNetworkDuplicates(nicRefs, plan.Map.Network)
			Expect(foundPodDup).To(BeFalse())
		})

		It("should allow two different source networks mapped to same NAD", func() {
			plan := createPlan()
			plan.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{
					Map: []v1beta1.NetworkPair{
						{
							Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}},
							Destination: v1beta1.DestinationNetwork{
								Type:      "multus",
								Namespace: "ns1",
								Name:      "nad-a",
							},
						},
						{
							Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{ID: "net-2"}},
							Destination: v1beta1.DestinationNetwork{
								Type:      "multus",
								Namespace: "ns1",
								Name:      "nad-a",
							},
						},
					},
				},
			}
			ctx := plancontext.Context{
				Plan: plan,
				Source: plancontext.Source{Inventory: &mockInventory{
					vm: model.VM{
						VM1: model.VM1{
							VM0: model.VM0{ID: "vm-1", Name: "test"},
						},
						NICs: []vsphere.NIC{
							{Network: vsphere.Ref{ID: "net-1"}, MAC: "aa:bb:cc:dd:ee:01"},
							{Network: vsphere.Ref{ID: "net-2"}, MAC: "aa:bb:cc:dd:ee:02"},
						},
					},
				}},
			}
			validator := &Validator{Context: &ctx}
			nicRefs, err := validator.NICNetworkRefs(ref.Ref{Name: "test"})
			Expect(err).NotTo(HaveOccurred())
			foundPodDup := planbase.ValidatePodNetworkDuplicates(nicRefs, plan.Map.Network)
			Expect(foundPodDup).To(BeFalse())
		})

		It("should detect multiple pod networks", func() {
			plan := createPlan()
			plan.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{
					Map: []v1beta1.NetworkPair{
						{
							Source:      v1beta1.NetworkSourceRef{Ref: ref.Ref{ID: "net-1"}},
							Destination: v1beta1.DestinationNetwork{Type: "pod"},
						},
						{
							Source:      v1beta1.NetworkSourceRef{Ref: ref.Ref{ID: "net-2"}},
							Destination: v1beta1.DestinationNetwork{Type: "pod"},
						},
						{
							Source:      v1beta1.NetworkSourceRef{Ref: ref.Ref{ID: "net-3"}},
							Destination: v1beta1.DestinationNetwork{Type: "ignored"},
						},
					},
				},
			}
			ctx := plancontext.Context{
				Plan: plan,
				Source: plancontext.Source{Inventory: &mockInventory{
					vm: model.VM{
						VM1: model.VM1{
							VM0: model.VM0{ID: "vm-1", Name: "test"},
						},
						NICs: []vsphere.NIC{
							{Network: vsphere.Ref{ID: "net-1"}, MAC: "aa:bb:cc:dd:ee:01"},
							{Network: vsphere.Ref{ID: "net-2"}, MAC: "aa:bb:cc:dd:ee:02"},
							{Network: vsphere.Ref{ID: "net-3"}, MAC: "aa:bb:cc:dd:ee:03"},
						},
					},
				}},
			}
			validator := &Validator{Context: &ctx}
			nicRefs, err := validator.NICNetworkRefs(ref.Ref{Name: "test"})
			Expect(err).NotTo(HaveOccurred())
			foundPodDup := planbase.ValidatePodNetworkDuplicates(nicRefs, plan.Map.Network)
			Expect(foundPodDup).To(BeTrue()) // two NICs mapped to pod
		})

		It("should return error when VM not found", func() {
			ctx := plancontext.Context{
				Plan:   createPlan(),
				Source: plancontext.Source{Inventory: &mockInventory{}},
			}
			validator := &Validator{Context: &ctx}
			_, err := validator.NICNetworkRefs(ref.Ref{Name: "missing_from_inventory"})
			Expect(err).To(HaveOccurred())
		})
	})

	DescribeTable("ConsolidationNeeded",
		func(consolidationNeeded bool) {
			plan := createPlan()
			ctx := plancontext.Context{
				Plan: plan,
				Source: plancontext.Source{
					Inventory: &mockInventory{
						vm: model.VM{
							VM1: model.VM1{
								VM0: model.VM0{
									ID:   "consolidation-vm-1",
									Name: "consolidation-vm",
								},
							},
							ConsolidationNeeded: consolidationNeeded,
						},
					},
				},
			}
			validator := Validator{Context: &ctx}
			needed, err := validator.ConsolidationNeeded(ref.Ref{Name: "consolidation-vm"})
			Expect(err).NotTo(HaveOccurred())
			Expect(needed).To(Equal(consolidationNeeded))
		},
		Entry("should warn on consolidation needed", true),
		Entry("should not warn when consolidation is not needed", false),
	)

	DescribeTable("ExcludedDisks",
		func(exclude []string, rootDisk string, wantOK bool, wantCategory, wantMsg string) {
			plan := createPlan()
			plan.Spec.VMs[0].ExcludeDisks = exclude
			plan.Spec.VMs[0].RootDisk = rootDisk
			vm := defaultVM()
			vm.Disks = []vsphere.Disk{
				{File: "[ds] vm/disk0.vmdk", BusAddress: "scsi0:0", Bus: vsphere.SCSI, ControllerKey: 1000, UnitNumber: 0},
				{File: "[ds] vm/disk1.vmdk", BusAddress: "scsi0:1", Bus: vsphere.SCSI, ControllerKey: 1000, UnitNumber: 1},
			}
			ctx := plancontext.Context{
				Plan:   plan,
				Source: plancontext.Source{Inventory: &mockInventory{vm: vm}},
			}
			validator := &Validator{Context: &ctx}
			ok, msg, category, err := validator.ExcludedDisks(ref.Ref{ID: "test-vm-id"})
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(Equal(wantOK))
			Expect(category).To(Equal(wantCategory))
			if wantMsg != "" {
				Expect(msg).To(ContainSubstring(wantMsg))
			}
		},
		Entry("empty list is valid", nil, "", true, "", ""),
		Entry("matching data disk is valid", []string{"scsi0:1"}, "", true, "", ""),
		Entry("unknown bus is critical", []string{"scsi9:0"}, "", false, validation.Critical, "scsi9:0"),
		Entry("all disks excluded is critical", []string{"scsi0:0", "scsi0:1"}, "", false, validation.Critical, "every disk"),
		Entry("root disk excluded is a warning", []string{"scsi0:0"}, "", false, validation.Warn, "root disk scsi0:0"),
		Entry("explicit root disk excluded is a warning", []string{"scsi0:1"}, "/dev/sdb", false, validation.Warn, "root disk scsi0:1"),
		Entry("non-root disk with explicit root is valid", []string{"scsi0:0"}, "/dev/sdb", true, "", ""),
	)

})

func createPlan() *v1beta1.Plan {
	return &v1beta1.Plan{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "unit-test-plan-single-vm",
			Namespace: "test",
		},
		Spec: v1beta1.PlanSpec{
			TargetNamespace: "test",
			VMs:             []planapi.VM{{Ref: ref.Ref{Name: "customer-db-linux-server", ID: "test-vm-id"}}},
			// default by the k8s API
			PVCNameTemplateUseGenerateName: ptr.To(true),
			Provider: provider.Pair{
				Source:      core.ObjectReference{Name: "test-vsphere-provider", Namespace: "test"},
				Destination: core.ObjectReference{Name: "test-openshift", Namespace: "test"},
			},
		},
		Referenced: v1beta1.Referenced{
			Provider: struct {
				Source      *v1beta1.Provider
				Destination *v1beta1.Provider
			}{
				Source: &v1beta1.Provider{
					ObjectMeta: metav1.ObjectMeta{Name: "test-vsphere-provider"},
				},
				Destination: &v1beta1.Provider{}},
		},
	}
}
