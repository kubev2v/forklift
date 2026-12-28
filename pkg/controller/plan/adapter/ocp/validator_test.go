package ocp

import (
	"strings"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	planapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	cnv "kubevirt.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestMacConflicts_SkipsCheck(t *testing.T) {
	migrationTypes := []api.MigrationType{
		api.MigrationCold,
		"", // Default migration type
		api.MigrationLive,
	}

	for _, migrationType := range migrationTypes {
		t.Run("migration_type_"+string(migrationType), func(t *testing.T) {
			validator := &Validator{
				log: logging.WithName("test").WithValues("test", "mac-conflicts"),
				Context: &plancontext.Context{
					Plan: &api.Plan{
						Spec: api.PlanSpec{
							Type: migrationType,
						},
					},
				},
			}

			vmRef := ref.Ref{
				ID:        "test-vm-id",
				Name:      "test-vm",
				Namespace: "test-ns",
			}

			// Should return empty result without checking inventory
			conflicts, err := validator.MacConflicts(vmRef)

			if err != nil {
				t.Errorf("MAC conflict check should not error, got: %v", err)
			}
			if len(conflicts) != 0 {
				t.Errorf("MAC conflict check should return no conflicts, got %d conflicts", len(conflicts))
			}
		})
	}
}

func newFakeClient(objs ...runtime.Object) *fake.ClientBuilder {
	scheme := runtime.NewScheme()
	_ = cnv.AddToScheme(scheme)
	return fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objs...)
}

func TestNICNetworkRefs_NoDuplicates(t *testing.T) {
	vm := &cnv.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: "test-ns"},
		Spec: cnv.VirtualMachineSpec{
			Template: &cnv.VirtualMachineInstanceTemplateSpec{
				Spec: cnv.VirtualMachineInstanceSpec{
					Networks: []cnv.Network{
						{Name: "nic1", NetworkSource: cnv.NetworkSource{Multus: &cnv.MultusNetwork{NetworkName: "test-ns/net-1"}}},
						{Name: "nic2", NetworkSource: cnv.NetworkSource{Multus: &cnv.MultusNetwork{NetworkName: "test-ns/net-2"}}},
					},
				},
			},
		},
	}
	client := newFakeClient(vm).Build()

	plan := &api.Plan{}
	plan.Map.Network = &api.NetworkMap{
		Spec: api.NetworkMapSpec{
			Map: []api.NetworkPair{
				{
					Source:      api.NetworkSourceRef{Ref: ref.Ref{Namespace: "test-ns", Name: "net-1"}},
					Destination: api.DestinationNetwork{Type: "multus", Namespace: "ns1", Name: "nad-a"},
				},
				{
					Source:      api.NetworkSourceRef{Ref: ref.Ref{Namespace: "test-ns", Name: "net-2"}},
					Destination: api.DestinationNetwork{Type: "multus", Namespace: "ns1", Name: "nad-b"},
				},
			},
		},
	}

	validator := &Validator{
		log:          logging.WithName("test").WithValues("test", "nic-refs"),
		sourceClient: client,
		Context:      &plancontext.Context{Plan: plan},
	}
	nicRefs, err := validator.NICNetworkRefs(ref.Ref{Name: "test-vm", Namespace: "test-ns"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(nicRefs) != 2 {
		t.Fatalf("expected 2 NIC refs, got %d", len(nicRefs))
	}

	if planbase.ValidatePodNetworkDuplicates(nicRefs, plan.Map.Network) {
		t.Errorf("expected no pod duplicates")
	}
}

func TestNICNetworkRefs_TwoNICsSameNAD(t *testing.T) {
	vm := &cnv.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: "test-ns"},
		Spec: cnv.VirtualMachineSpec{
			Template: &cnv.VirtualMachineInstanceTemplateSpec{
				Spec: cnv.VirtualMachineInstanceSpec{
					Networks: []cnv.Network{
						{Name: "nic1", NetworkSource: cnv.NetworkSource{Multus: &cnv.MultusNetwork{NetworkName: "test-ns/net-1"}}},
						{Name: "nic2", NetworkSource: cnv.NetworkSource{Multus: &cnv.MultusNetwork{NetworkName: "test-ns/net-2"}}},
					},
				},
			},
		},
	}
	client := newFakeClient(vm).Build()

	plan := &api.Plan{}
	plan.Map.Network = &api.NetworkMap{
		Spec: api.NetworkMapSpec{
			Map: []api.NetworkPair{
				{
					Source:      api.NetworkSourceRef{Ref: ref.Ref{Namespace: "test-ns", Name: "net-1"}},
					Destination: api.DestinationNetwork{Type: "multus", Namespace: "ns1", Name: "nad-a"},
				},
				{
					Source:      api.NetworkSourceRef{Ref: ref.Ref{Namespace: "test-ns", Name: "net-2"}},
					Destination: api.DestinationNetwork{Type: "multus", Namespace: "ns1", Name: "nad-a"},
				},
			},
		},
	}

	validator := &Validator{
		log:          logging.WithName("test").WithValues("test", "nic-refs"),
		sourceClient: client,
		Context:      &plancontext.Context{Plan: plan},
	}
	nicRefs, err := validator.NICNetworkRefs(ref.Ref{Name: "test-vm", Namespace: "test-ns"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if planbase.ValidatePodNetworkDuplicates(nicRefs, plan.Map.Network) {
		t.Errorf("expected no pod duplicate when two NICs map to same NAD")
	}
}

func TestNICNetworkRefs_TwoNICsSameSourceNetwork(t *testing.T) {
	vm := &cnv.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: "test-ns"},
		Spec: cnv.VirtualMachineSpec{
			Template: &cnv.VirtualMachineInstanceTemplateSpec{
				Spec: cnv.VirtualMachineInstanceSpec{
					Networks: []cnv.Network{
						{Name: "nic1", NetworkSource: cnv.NetworkSource{Multus: &cnv.MultusNetwork{NetworkName: "test-ns/net-1"}}},
						{Name: "nic2", NetworkSource: cnv.NetworkSource{Multus: &cnv.MultusNetwork{NetworkName: "test-ns/net-1"}}},
					},
				},
			},
		},
	}
	client := newFakeClient(vm).Build()

	plan := &api.Plan{}
	plan.Map.Network = &api.NetworkMap{
		Spec: api.NetworkMapSpec{
			Map: []api.NetworkPair{
				{
					Source:      api.NetworkSourceRef{Ref: ref.Ref{Namespace: "test-ns", Name: "net-1"}},
					Destination: api.DestinationNetwork{Type: "multus", Namespace: "ns1", Name: "nad-a"},
				},
			},
		},
	}

	validator := &Validator{
		log:          logging.WithName("test").WithValues("test", "nic-refs"),
		sourceClient: client,
		Context:      &plancontext.Context{Plan: plan},
	}
	nicRefs, err := validator.NICNetworkRefs(ref.Ref{Name: "test-vm", Namespace: "test-ns"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if planbase.ValidatePodNetworkDuplicates(nicRefs, plan.Map.Network) {
		t.Errorf("expected no pod duplicate when two NICs on same source map to same NAD")
	}
}

func TestNICNetworkRefs_VMOnlyUsesOneOfDuplicateMappings(t *testing.T) {
	vm := &cnv.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: "test-ns"},
		Spec: cnv.VirtualMachineSpec{
			Template: &cnv.VirtualMachineInstanceTemplateSpec{
				Spec: cnv.VirtualMachineInstanceSpec{
					Networks: []cnv.Network{
						{Name: "nic1", NetworkSource: cnv.NetworkSource{Multus: &cnv.MultusNetwork{NetworkName: "test-ns/net-1"}}},
					},
				},
			},
		},
	}
	client := newFakeClient(vm).Build()

	plan := &api.Plan{}
	plan.Map.Network = &api.NetworkMap{
		Spec: api.NetworkMapSpec{
			Map: []api.NetworkPair{
				{
					Source:      api.NetworkSourceRef{Ref: ref.Ref{Namespace: "test-ns", Name: "net-1"}},
					Destination: api.DestinationNetwork{Type: "multus", Namespace: "ns1", Name: "nad-a"},
				},
				{
					Source:      api.NetworkSourceRef{Ref: ref.Ref{Namespace: "test-ns", Name: "net-2"}},
					Destination: api.DestinationNetwork{Type: "multus", Namespace: "ns1", Name: "nad-a"},
				},
			},
		},
	}

	validator := &Validator{
		log:          logging.WithName("test").WithValues("test", "nic-refs"),
		sourceClient: client,
		Context:      &plancontext.Context{Plan: plan},
	}
	nicRefs, err := validator.NICNetworkRefs(ref.Ref{Name: "test-vm", Namespace: "test-ns"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if planbase.ValidatePodNetworkDuplicates(nicRefs, plan.Map.Network) {
		t.Errorf("expected no pod duplicate (VM only uses one of the duplicate mappings)")
	}
}

func TestNICNetworkRefs_PodAndMultus(t *testing.T) {
	vm := &cnv.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: "test-ns"},
		Spec: cnv.VirtualMachineSpec{
			Template: &cnv.VirtualMachineInstanceTemplateSpec{
				Spec: cnv.VirtualMachineInstanceSpec{
					Networks: []cnv.Network{
						{Name: "default", NetworkSource: cnv.NetworkSource{Pod: &cnv.PodNetwork{}}},
						{Name: "nic1", NetworkSource: cnv.NetworkSource{Multus: &cnv.MultusNetwork{NetworkName: "test-ns/net-1"}}},
					},
				},
			},
		},
	}
	client := newFakeClient(vm).Build()

	plan := &api.Plan{}
	plan.Map.Network = &api.NetworkMap{
		Spec: api.NetworkMapSpec{
			Map: []api.NetworkPair{
				{
					Source:      api.NetworkSourceRef{Ref: ref.Ref{Type: "pod"}},
					Destination: api.DestinationNetwork{Type: "pod"},
				},
				{
					Source:      api.NetworkSourceRef{Ref: ref.Ref{Namespace: "test-ns", Name: "net-1"}},
					Destination: api.DestinationNetwork{Type: "multus", Namespace: "ns1", Name: "nad-a"},
				},
			},
		},
	}

	validator := &Validator{
		log:          logging.WithName("test").WithValues("test", "nic-refs"),
		sourceClient: client,
		Context:      &plancontext.Context{Plan: plan},
	}
	nicRefs, err := validator.NICNetworkRefs(ref.Ref{Name: "test-vm", Namespace: "test-ns"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(nicRefs) != 2 {
		t.Fatalf("expected 2 NIC refs (pod + multus), got %d", len(nicRefs))
	}

	if planbase.ValidatePodNetworkDuplicates(nicRefs, plan.Map.Network) {
		t.Errorf("expected no pod duplicate (single pod network and single multus NAD)")
	}
}

func TestNICNetworkRefs_VMNotFound(t *testing.T) {
	client := newFakeClient().Build()

	validator := &Validator{
		log:          logging.WithName("test").WithValues("test", "nic-refs"),
		sourceClient: client,
		Context:      &plancontext.Context{Plan: &api.Plan{}},
	}
	_, err := validator.NICNetworkRefs(ref.Ref{Name: "nonexistent", Namespace: "test-ns"})
	if err == nil {
		t.Errorf("expected error for missing VM, got nil")
	}
}

func TestExportableVolumes(t *testing.T) {
	longName := strings.Repeat("a", 64)
	vm := &cnv.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: "test-ns"},
		Spec: cnv.VirtualMachineSpec{
			Template: &cnv.VirtualMachineInstanceTemplateSpec{
				Spec: cnv.VirtualMachineInstanceSpec{
					Volumes: []cnv.Volume{
						{Name: "vol-0", VolumeSource: cnv.VolumeSource{
							PersistentVolumeClaim: &cnv.PersistentVolumeClaimVolumeSource{
								PersistentVolumeClaimVolumeSource: corev1.PersistentVolumeClaimVolumeSource{ClaimName: longName},
							},
						}},
					},
				},
			},
		},
	}
	client := newFakeClient(vm).Build()
	vmRef := ref.Ref{Name: "test-vm", Namespace: "test-ns"}

	t.Run("cold rejects overlong claim name", func(t *testing.T) {
		validator := &Validator{
			log:          logging.WithName("test").WithValues("test", "exportable-volumes"),
			sourceClient: client,
			Context:      &plancontext.Context{Plan: &api.Plan{}},
		}
		ok, msg, category, err := validator.ExportableVolumes(vmRef)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ok {
			t.Fatal("expected ok=false for overlong PVC name")
		}
		if category != api.CategoryCritical {
			t.Fatalf("expected Critical category, got %q", category)
		}
		if !strings.Contains(msg, longName) {
			t.Fatalf("expected message to include PVC name, got %q", msg)
		}
	})

	t.Run("live skips exportability check", func(t *testing.T) {
		validator := &Validator{
			log:          logging.WithName("test").WithValues("test", "exportable-volumes-live"),
			sourceClient: client,
			Context: &plancontext.Context{
				Plan: &api.Plan{Spec: api.PlanSpec{Type: api.MigrationLive}},
			},
		}
		ok, _, _, err := validator.ExportableVolumes(vmRef)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ok {
			t.Fatal("expected ok=true for live plans")
		}
	})

	t.Run("dotted claim name is allowed", func(t *testing.T) {
		dottedVM := &cnv.VirtualMachine{
			ObjectMeta: metav1.ObjectMeta{Name: "dotted-vm", Namespace: "test-ns"},
			Spec: cnv.VirtualMachineSpec{
				Template: &cnv.VirtualMachineInstanceTemplateSpec{
					Spec: cnv.VirtualMachineInstanceSpec{
						Volumes: []cnv.Volume{
							{Name: "vol-0", VolumeSource: cnv.VolumeSource{
								PersistentVolumeClaim: &cnv.PersistentVolumeClaimVolumeSource{
									PersistentVolumeClaimVolumeSource: corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data.disk1"},
								},
							}},
						},
					},
				},
			},
		}
		dottedClient := newFakeClient(dottedVM).Build()
		validator := &Validator{
			log:          logging.WithName("test").WithValues("test", "exportable-volumes-dotted"),
			sourceClient: dottedClient,
			Context:      &plancontext.Context{Plan: &api.Plan{}},
		}
		ok, _, _, err := validator.ExportableVolumes(ref.Ref{Name: "dotted-vm", Namespace: "test-ns"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ok {
			t.Fatal("expected ok=true for dotted PVC names like data.disk1")
		}
	})
}

func TestInvalidExportClaimNames(t *testing.T) {
	got := invalidExportClaimNames([]string{"data.disk1", "disk-a", strings.Repeat("a", 63), strings.Repeat("a", 64)})
	if len(got) != 1 || got[0] != strings.Repeat("a", 64) {
		t.Fatalf("expected only the 64-char name, got %v", got)
	}
}

func TestPVCNameTemplate_UsesSpecTargetName(t *testing.T) {
	vm := &cnv.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "source-vm", Namespace: "test-ns"},
		Spec: cnv.VirtualMachineSpec{
			Template: &cnv.VirtualMachineInstanceTemplateSpec{
				Spec: cnv.VirtualMachineInstanceSpec{
					Volumes: []cnv.Volume{
						{Name: "vol-0", VolumeSource: cnv.VolumeSource{
							PersistentVolumeClaim: &cnv.PersistentVolumeClaimVolumeSource{
								PersistentVolumeClaimVolumeSource: corev1.PersistentVolumeClaimVolumeSource{ClaimName: "src-pvc"},
							},
						}},
					},
				},
			},
		},
	}
	client := newFakeClient(vm).Build()

	plan := &api.Plan{
		ObjectMeta: metav1.ObjectMeta{Name: "test-plan"},
		Spec: api.PlanSpec{
			VMs: []planapi.VM{{
				Ref:        ref.Ref{ID: "vm-id", Name: "source-vm", Namespace: "test-ns"},
				TargetName: "my-target",
			}},
		},
	}

	validator := &Validator{
		log:          logging.WithName("test").WithValues("test", "pvc-template"),
		sourceClient: client,
		Context:      &plancontext.Context{Plan: plan},
	}

	// Template that only produces a valid name when .TargetVmName == "my-target".
	tmpl := `{{if eq .TargetVmName "my-target"}}ok-{{.DiskIndex}}{{else}}INVALID{{end}}`

	ok, err := validator.PVCNameTemplate(
		ref.Ref{ID: "vm-id", Name: "source-vm", Namespace: "test-ns"},
		tmpl,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Error("expected ok=true: validator should resolve spec.targetName via ResolveTargetVmName")
	}
}
