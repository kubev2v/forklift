package ocp

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	planapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/plan/ensurer"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	webbase "github.com/kubev2v/forklift/pkg/controller/provider/web/base"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/ocp"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/settings"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	cnv "kubevirt.io/api/core/v1"
	instancetypeapi "kubevirt.io/api/instancetype"
	instancetype "kubevirt.io/api/instancetype/v1beta1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestOCPLiveMigrator(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "OCP Live Migrator Suite")
}

var _ = Describe("Builder", func() {
	var (
		builder *Builder
		target  *cnv.VirtualMachine
	)

	Context("mapNetworks for a source network with a separately specified namespace", func() {
		BeforeEach(func() {
			source := api.NetworkPair{
				Source: api.NetworkSourceRef{Ref: ref.Ref{
					Namespace: "source",
					Name:      "net-attach-def",
				}},
				Destination: api.DestinationNetwork{
					Namespace: "target",
					Name:      "net-attach-target",
				},
			}
			// it shouldn't get confused by an NAD in
			// an unrelated namespace that happens to
			// have the same name.
			unrelated := api.NetworkPair{
				Source: api.NetworkSourceRef{Ref: ref.Ref{
					Namespace: "unrelated",
					Name:      "net-attach-def",
				}},
				Destination: api.DestinationNetwork{
					Namespace: "target",
					Name:      "unrelated",
				},
			}
			builder = makeBuilder(source, unrelated)
		})

		It("Remaps an unqualified network", func() {
			target = makeVM("net-attach-def")
			builder.mapNetworks("source", target)
			// NAD and VM are in same namespace "target", so use unqualified name
			Expect(target.Spec.Template.Spec.Networks[0].Multus.NetworkName).To(Equal("net-attach-target"))
		})

		It("Remaps a namespace-qualified network", func() {
			target = makeVM("source/net-attach-def")
			builder.mapNetworks("source", target)
			// NAD and VM are in same namespace "target", so use unqualified name
			Expect(target.Spec.Template.Spec.Networks[0].Multus.NetworkName).To(Equal("net-attach-target"))
		})
	})

	Context("mapNetworks for a source network with a namespaced name", func() {
		BeforeEach(func() {
			source := api.NetworkPair{
				Source: api.NetworkSourceRef{Ref: ref.Ref{
					Namespace: "",
					Name:      "source/net-attach-def",
				}},
				Destination: api.DestinationNetwork{
					Namespace: "target",
					Name:      "net-attach-target",
				},
			}
			// it shouldn't get confused by an NAD in
			// an unrelated namespace that happens to
			// have the same name.
			unrelated := api.NetworkPair{
				Source: api.NetworkSourceRef{Ref: ref.Ref{
					Namespace: "unrelated",
					Name:      "net-attach-def",
				}},
				Destination: api.DestinationNetwork{
					Namespace: "target",
					Name:      "unrelated",
				},
			}
			builder = makeBuilder(source, unrelated)
		})

		It("Remaps an unqualified network", func() {
			target = makeVM("net-attach-def")
			builder.mapNetworks("source", target)
			// NAD and VM are in same namespace "target", so use unqualified name
			Expect(target.Spec.Template.Spec.Networks[0].Multus.NetworkName).To(Equal("net-attach-target"))
		})

		It("Remaps a namespace-qualified network", func() {
			target = makeVM("source/net-attach-def")
			builder.mapNetworks("source", target)
			// NAD and VM are in same namespace "target", so use unqualified name
			Expect(target.Spec.Template.Spec.Networks[0].Multus.NetworkName).To(Equal("net-attach-target"))
		})
	})

	Context("mapNetworks with different namespaces", func() {
		BeforeEach(func() {
			source := api.NetworkPair{
				Source: api.NetworkSourceRef{Ref: ref.Ref{
					Namespace: "source",
					Name:      "net-attach-def",
				}},
				Destination: api.DestinationNetwork{
					Namespace: "different", // NAD in different namespace than target VM
					Name:      "net-attach-target",
				},
			}
			builder = makeBuilder(source)
		})

		It("Uses qualified name when NAD and VM are in different namespaces", func() {
			target = makeVM("net-attach-def")
			builder.mapNetworks("source", target)
			// NAD is in "different" namespace, VM is in "target" - use qualified name
			Expect(target.Spec.Template.Spec.Networks[0].Multus.NetworkName).To(Equal("different/net-attach-target"))
		})
	})
})

var _ = Describe("target PVC", func() {
	var builder *Builder
	var sourcePvc *model.PersistentVolumeClaim
	var storage api.DestinationStorage

	BeforeEach(func() {
		builder = &Builder{}
		builder.Context = &plancontext.Context{}
		builder.Plan = &api.Plan{}
		builder.Plan.Spec = api.PlanSpec{}
		builder.Plan.Spec.TargetNamespace = "test"
		sourcePvc = &model.PersistentVolumeClaim{}
		storage = api.DestinationStorage{}
	})

	It("should set the access mode from the storage map if available", func() {
		storage.AccessMode = core.ReadWriteOnce
		pvc := builder.targetPvc(sourcePvc, storage)
		Expect(pvc.Spec.AccessModes[0]).To(Equal(core.ReadWriteOnce))
	})

	It("should copy the accessmode from the source PVC if not in the storage map", func() {
		sourcePvc.Object.Spec.AccessModes = []core.PersistentVolumeAccessMode{core.ReadWriteMany}
		pvc := builder.targetPvc(sourcePvc, storage)
		Expect(pvc.Spec.AccessModes[0]).To(Equal(core.ReadWriteMany))
	})

	It("applies BLOCK_OVERHEAD for filesystem to block remaps", func() {
		prev := settings.Settings.BlockOverhead
		settings.Settings.BlockOverhead = int64(1 << 30)
		DeferCleanup(func() { settings.Settings.BlockOverhead = prev })

		fsMode := core.PersistentVolumeFilesystem
		sourcePvc.Object.Spec.VolumeMode = &fsMode
		sourcePvc.Object.Spec.Resources.Requests = core.ResourceList{
			core.ResourceStorage: resource.MustParse("10Gi"),
		}
		sourcePvc.Object.Status.Capacity = core.ResourceList{
			core.ResourceStorage: resource.MustParse("49Gi"),
		}
		storage.VolumeMode = core.PersistentVolumeBlock

		pvc := builder.targetPvc(sourcePvc, storage)
		Expect(pvc.Spec.Resources.Requests.Storage().Cmp(
			*resource.NewQuantity(10<<30+1<<30, resource.BinarySI),
		)).To(Equal(0))
		Expect(*pvc.Spec.VolumeMode).To(Equal(core.PersistentVolumeBlock))
	})

	It("uses block capacity without BLOCK_OVERHEAD for block to filesystem remaps", func() {
		prev := settings.Settings.BlockOverhead
		settings.Settings.BlockOverhead = int64(1 << 30)
		DeferCleanup(func() { settings.Settings.BlockOverhead = prev })

		blockMode := core.PersistentVolumeBlock
		sourcePvc.Object.Spec.VolumeMode = &blockMode
		sourcePvc.Object.Spec.Resources.Requests = core.ResourceList{
			core.ResourceStorage: resource.MustParse("10Gi"),
		}
		sourcePvc.Object.Status.Capacity = core.ResourceList{
			core.ResourceStorage: resource.MustParse("49Gi"),
		}
		storage.VolumeMode = core.PersistentVolumeFilesystem

		pvc := builder.targetPvc(sourcePvc, storage)
		Expect(pvc.Spec.Resources.Requests.Storage().Cmp(resource.MustParse("49Gi"))).To(Equal(0))
		Expect(*pvc.Spec.VolumeMode).To(Equal(core.PersistentVolumeFilesystem))
	})

})

var _ = Describe("target DataVolume", func() {
	var builder *Builder
	var storage api.DestinationStorage

	BeforeEach(func() {
		builder = &Builder{}
		builder.Context = &plancontext.Context{}
		builder.Plan = &api.Plan{Spec: api.PlanSpec{TargetNamespace: "test"}}
		storage = api.DestinationStorage{}
	})

	makeDV := func(storage *cdi.StorageSpec) *model.DataVolume {
		return &model.DataVolume{
			Object: cdi.DataVolume{
				ObjectMeta: meta.ObjectMeta{Annotations: map[string]string{}},
				Spec: cdi.DataVolumeSpec{
					Storage: storage,
				},
			},
		}
	}

	makeBlockPvc := func(request, capacity string) *model.PersistentVolumeClaim {
		blockMode := core.PersistentVolumeBlock
		return &model.PersistentVolumeClaim{
			Object: core.PersistentVolumeClaim{
				Spec: core.PersistentVolumeClaimSpec{
					VolumeMode: &blockMode,
					Resources: core.VolumeResourceRequirements{
						Requests: core.ResourceList{
							core.ResourceStorage: resource.MustParse(request),
						},
					},
				},
				Status: core.PersistentVolumeClaimStatus{
					Capacity: core.ResourceList{
						core.ResourceStorage: resource.MustParse(capacity),
					},
				},
			},
		}
	}

	It("bumps the target size when the source DV request is smaller than the source capacity (MTV-7343)", func() {
		// Source DV asked for the request size, but the backing PV was
		// provisioned larger (e.g. PowerFlex rounding).
		source := makeDV(&cdi.StorageSpec{
			Resources: core.VolumeResourceRequirements{
				Requests: core.ResourceList{
					core.ResourceStorage: resource.MustParse("111Gi"),
				},
			},
		})
		pvc := makeBlockPvc("111Gi", "112Gi")
		dv := builder.targetDataVolume(source, pvc, storage)
		Expect(dv.Spec.Storage.Resources.Requests.Storage().Cmp(resource.MustParse("112Gi"))).To(Equal(0))
	})

	It("keeps the source DV request when it is at least the source capacity", func() {
		source := makeDV(&cdi.StorageSpec{
			Resources: core.VolumeResourceRequirements{
				Requests: core.ResourceList{
					core.ResourceStorage: resource.MustParse("200Gi"),
				},
			},
		})
		pvc := makeBlockPvc("111Gi", "112Gi")
		dv := builder.targetDataVolume(source, pvc, storage)
		Expect(dv.Spec.Storage.Resources.Requests.Storage().Cmp(resource.MustParse("200Gi"))).To(Equal(0))
	})

	It("uses the source capacity when the DV has no storage spec", func() {
		source := makeDV(nil)
		pvc := makeBlockPvc("111Gi", "112Gi")
		dv := builder.targetDataVolume(source, pvc, storage)
		Expect(dv.Spec.Storage.Resources.Requests.Storage().Cmp(resource.MustParse("112Gi"))).To(Equal(0))
	})

	It("raises the limit to match the bumped request (MTV-7343)", func() {
		// A limit copied from the source that is smaller than the
		// raised request would be rejected by admission.
		source := makeDV(&cdi.StorageSpec{
			Resources: core.VolumeResourceRequirements{
				Requests: core.ResourceList{
					core.ResourceStorage: resource.MustParse("111Gi"),
				},
				Limits: core.ResourceList{
					core.ResourceStorage: resource.MustParse("111Gi"),
				},
			},
		})
		pvc := makeBlockPvc("111Gi", "112Gi")
		dv := builder.targetDataVolume(source, pvc, storage)
		Expect(dv.Spec.Storage.Resources.Requests.Storage().Cmp(resource.MustParse("112Gi"))).To(Equal(0))
		Expect(dv.Spec.Storage.Resources.Limits.Storage().Cmp(resource.MustParse("112Gi"))).To(Equal(0))
	})

	It("keeps a limit that is at least the target size", func() {
		source := makeDV(&cdi.StorageSpec{
			Resources: core.VolumeResourceRequirements{
				Requests: core.ResourceList{
					core.ResourceStorage: resource.MustParse("111Gi"),
				},
				Limits: core.ResourceList{
					core.ResourceStorage: resource.MustParse("200Gi"),
				},
			},
		})
		pvc := makeBlockPvc("111Gi", "112Gi")
		dv := builder.targetDataVolume(source, pvc, storage)
		Expect(dv.Spec.Storage.Resources.Limits.Storage().Cmp(resource.MustParse("200Gi"))).To(Equal(0))
	})
})

type vmInventory struct {
	webbase.Client
	vm *model.VM
}

func (s vmInventory) Find(resource interface{}, _ webbase.Ref) error {
	dst, ok := resource.(*model.VM)
	if !ok {
		return fmt.Errorf("unexpected resource %T", resource)
	}
	*dst = *s.vm
	return nil
}

var _ = Describe("plan instance type override", func() {
	It("replaces the source matcher and drops the source revision", func() {
		scheme := runtime.NewScheme()
		Expect(instancetype.AddToScheme(scheme)).To(Succeed())
		destination := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&instancetype.VirtualMachineClusterInstancetype{ObjectMeta: meta.ObjectMeta{Name: "u1.medium"}},
			&instancetype.VirtualMachineClusterPreference{ObjectMeta: meta.ObjectMeta{Name: "rhel.9"}},
		).Build()

		guest := resource.MustParse("1Gi")
		sourceVM := &model.VM{}
		sourceVM.Name = "vm"
		sourceVM.Namespace = "source"
		sourceVM.Object = cnv.VirtualMachine{
			ObjectMeta: meta.ObjectMeta{Name: "vm", Namespace: "source"},
			Spec: cnv.VirtualMachineSpec{
				Instancetype: &cnv.InstancetypeMatcher{Name: "source-it", Kind: "virtualmachineinstancetype", RevisionName: "it-spec"},
				Preference:   &cnv.PreferenceMatcher{Name: "source-pref", RevisionName: "pref-spec"},
				Template: &cnv.VirtualMachineInstanceTemplateSpec{
					Spec: cnv.VirtualMachineInstanceSpec{
						Domain: cnv.DomainSpec{
							CPU:    &cnv.CPU{Cores: 2},
							Memory: &cnv.Memory{Guest: &guest},
							Resources: cnv.ResourceRequirements{
								Requests: core.ResourceList{core.ResourceMemory: guest},
							},
						},
					},
				},
			},
			Status: cnv.VirtualMachineStatus{
				InstancetypeRef: &cnv.InstancetypeStatusRef{
					ControllerRevisionRef: &cnv.ControllerRevisionRef{Name: "it-status"},
				},
				PreferenceRef: &cnv.InstancetypeStatusRef{
					ControllerRevisionRef: &cnv.ControllerRevisionRef{Name: "pref-status"},
				},
			},
		}

		ctx := &plancontext.Context{
			Plan: &api.Plan{
				ObjectMeta: meta.ObjectMeta{UID: "plan-1"},
				Spec:       api.PlanSpec{TargetNamespace: "target"},
			},
			Migration: &api.Migration{ObjectMeta: meta.ObjectMeta{UID: "mig-1"}},
			Log:       logging.WithName("test"),
		}
		ctx.Map.Network = &api.NetworkMap{}
		ctx.Destination = plancontext.Destination{Client: destination}
		ctx.Source.Inventory = vmInventory{vm: sourceVM}
		ctx.Labeler = plancontext.Labeler{Context: ctx}

		vm := &planapi.VMStatus{}
		vm.ID = "vm-1"
		vm.Name = "vm"
		vm.Namespace = "source"
		vm.InstanceType = "u1.medium"
		vm.Preference = "rhel.9"

		built, err := (&Builder{Context: ctx}).VirtualMachine(vm)
		Expect(err).NotTo(HaveOccurred())
		Expect(built.Spec.Instancetype.Name).To(Equal("u1.medium"))
		Expect(built.Spec.Instancetype.Kind).To(Equal(instancetypeapi.ClusterSingularResourceName))
		Expect(built.Spec.Instancetype.RevisionName).To(BeEmpty())
		Expect(built.Spec.Preference.Name).To(Equal("rhel.9"))
		Expect(built.Spec.Preference.Kind).To(Equal(instancetypeapi.ClusterSingularPreferenceResourceName))
		Expect(built.Spec.Preference.RevisionName).To(BeEmpty())
		Expect(built.Spec.Template.Spec.Domain.CPU).To(BeNil())
		Expect(built.Spec.Template.Spec.Domain.Memory).To(BeNil())
		Expect(built.Spec.Template.Spec.Domain.Resources.Requests).To(BeEmpty())
	})
})

var _ = Describe("revision matchers", func() {
	It("copies a status revision onto the target spec", func() {
		vm := &cnv.VirtualMachine{
			Spec: cnv.VirtualMachineSpec{
				Instancetype: &cnv.InstancetypeMatcher{Name: "u1.medium", Kind: "VirtualMachineClusterInstancetype"},
				Preference:   &cnv.PreferenceMatcher{Name: "pref"},
			},
			Status: cnv.VirtualMachineStatus{
				InstancetypeRef: &cnv.InstancetypeStatusRef{
					ControllerRevisionRef: &cnv.ControllerRevisionRef{Name: "it-status"},
				},
				PreferenceRef: &cnv.InstancetypeStatusRef{
					ControllerRevisionRef: &cnv.ControllerRevisionRef{Name: "pref-status"},
				},
			},
		}

		instancetype := instancetypeMatcher(vm)
		preference := preferenceMatcher(vm)

		Expect(instancetype.Name).To(Equal("u1.medium"))
		Expect(instancetype.Kind).To(Equal("VirtualMachineClusterInstancetype"))
		Expect(instancetype.RevisionName).To(Equal("it-status"))
		Expect(preference.Name).To(Equal("pref"))
		Expect(preference.RevisionName).To(Equal("pref-status"))
		Expect(vm.Spec.Instancetype.RevisionName).To(BeEmpty())
		Expect(vm.Spec.Preference.RevisionName).To(BeEmpty())
	})

	It("keeps the spec revision when status has none", func() {
		vm := &cnv.VirtualMachine{
			Spec: cnv.VirtualMachineSpec{
				Instancetype: &cnv.InstancetypeMatcher{Name: "u1.medium", RevisionName: "it-spec"},
				Preference:   &cnv.PreferenceMatcher{Name: "pref", RevisionName: "pref-spec"},
			},
		}

		Expect(instancetypeMatcher(vm).RevisionName).To(Equal("it-spec"))
		Expect(preferenceMatcher(vm).RevisionName).To(Equal("pref-spec"))
		Expect(vm.Spec.Instancetype.RevisionName).To(Equal("it-spec"))
		Expect(vm.Spec.Preference.RevisionName).To(Equal("pref-spec"))
	})
})

var _ = Describe("revision copy", func() {
	It("copies the revision named by the target matcher spec", func() {
		source, destination := revisionClients(
			revision("workloads", "it-status", `{"from":"workloads"}`),
			revision("other", "it-status", `{"from":"other"}`),
			revision("workloads", "pref-status", `{"from":"preference"}`),
		)
		r := revisionEnsurer(source, destination)
		vm := &planapi.VMStatus{}
		vm.ID = "vm-1"
		vm.Name = "vm"
		vm.Namespace = "workloads"
		target := &cnv.VirtualMachine{
			Spec: cnv.VirtualMachineSpec{
				Instancetype: &cnv.InstancetypeMatcher{RevisionName: "it-status"},
				Preference:   &cnv.PreferenceMatcher{RevisionName: "pref-status"},
			},
		}

		Expect(r.EnsureRevisions(vm, target)).To(Succeed())

		expectRevision(destination, "it-status", `{"from":"workloads"}`)
		expectRevision(destination, "pref-status", `{"from":"preference"}`)
		copied := &appsv1.ControllerRevision{}
		Expect(destination.Get(context.Background(), types.NamespacedName{Namespace: "target", Name: "it-status"}, copied)).To(Succeed())
		Expect(copied.Labels).To(HaveKeyWithValue(plancontext.LabelMigration, "mig-1"))
		Expect(copied.Labels).To(HaveKeyWithValue(plancontext.LabelVM, "vm-1"))
	})

	It("removes revisions this migration created and leaves pre-existing ones", func() {
		source, destination := revisionClients(
			revision("workloads", "it-status", `{"from":"workloads"}`),
		)
		preexisting := revision("target", "already-there", `{"from":"destination"}`)
		Expect(destination.Create(context.Background(), preexisting)).To(Succeed())
		ctx := revisionContext(destination)
		r := &Ensurer{
			Ensurer:      &ensurer.Ensurer{Context: ctx},
			SourceClient: source,
		}
		vm := &planapi.VMStatus{}
		vm.ID = "vm-1"
		vm.Name = "vm"
		vm.Namespace = "workloads"
		target := &cnv.VirtualMachine{
			Spec: cnv.VirtualMachineSpec{
				Instancetype: &cnv.InstancetypeMatcher{RevisionName: "it-status"},
			},
		}
		Expect(r.EnsureRevisions(vm, target)).To(Succeed())

		migrator := &LiveMigrator{Context: ctx}
		Expect(migrator.DeleteControllerRevisions(vm)).To(Succeed())

		err := destination.Get(context.Background(), types.NamespacedName{Namespace: "target", Name: "it-status"}, &appsv1.ControllerRevision{})
		Expect(err).To(HaveOccurred())
		expectRevision(destination, "already-there", `{"from":"destination"}`)
	})
})

var _ = Describe("WaitForStateTransfer", func() {
	// MTV-7545: success must require both VMIMs. Target Succeeded with source
	// Failed is a false-positive that leaves a crashed guest on the target.
	waitForStateTransferMigrator := func(sourcePhase, targetPhase cnv.VirtualMachineInstanceMigrationPhase) (*LiveMigrator, *planapi.VMStatus) {
		scheme := runtime.NewScheme()
		Expect(cnv.AddToScheme(scheme)).To(Succeed())

		vm := &planapi.VMStatus{}
		vm.ID = "vm-1"
		vm.Name = "vm"
		vm.Namespace = "source"
		vm.Ref = ref.Ref{ID: "vm-1", Name: "vm", Namespace: "source"}

		ctx := &plancontext.Context{
			Plan: &api.Plan{
				ObjectMeta: meta.ObjectMeta{UID: "plan-1"},
				Spec:       api.PlanSpec{TargetNamespace: "target"},
			},
			Migration: &api.Migration{ObjectMeta: meta.ObjectMeta{UID: "mig-1"}},
			Log:       logging.WithName("test"),
		}
		ctx.Labeler = plancontext.Labeler{Context: ctx}

		labels := ctx.Labeler.MigrationVMLabels(vm.Ref)
		sourceVM := &model.VM{}
		sourceVM.Name = "vm"
		sourceVM.Namespace = "source"
		ctx.Source.Inventory = vmInventory{vm: sourceVM}

		sourceClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&cnv.VirtualMachineInstanceMigration{
				ObjectMeta: meta.ObjectMeta{Namespace: "source", Name: "src-vmim", Labels: labels},
				Status:     cnv.VirtualMachineInstanceMigrationStatus{Phase: sourcePhase},
			},
		).Build()
		destination := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&cnv.VirtualMachineInstanceMigration{
				ObjectMeta: meta.ObjectMeta{Namespace: "target", Name: "tgt-vmim", Labels: labels},
				Status:     cnv.VirtualMachineInstanceMigrationStatus{Phase: targetPhase},
			},
		).Build()
		ctx.Destination = plancontext.Destination{Client: destination}

		return &LiveMigrator{Context: ctx, sourceClient: sourceClient}, vm
	}

	It("fails when the source VMIM failed even if the target succeeded", func() {
		r, vm := waitForStateTransferMigrator(cnv.MigrationFailed, cnv.MigrationSucceeded)
		done, err := r.WaitForStateTransfer(vm)
		Expect(err).To(HaveOccurred())
		Expect(done).To(BeFalse())
	})

	It("fails when the target VMIM failed", func() {
		r, vm := waitForStateTransferMigrator(cnv.MigrationSucceeded, cnv.MigrationFailed)
		done, err := r.WaitForStateTransfer(vm)
		Expect(err).To(HaveOccurred())
		Expect(done).To(BeFalse())
	})

	It("is not done while either VMIM is still running", func() {
		r, vm := waitForStateTransferMigrator(cnv.MigrationRunning, cnv.MigrationSucceeded)
		done, err := r.WaitForStateTransfer(vm)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
	})

	It("succeeds only when both VMIMs succeeded", func() {
		r, vm := waitForStateTransferMigrator(cnv.MigrationSucceeded, cnv.MigrationSucceeded)
		done, err := r.WaitForStateTransfer(vm)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeTrue())
	})

	It("retries without failing on a transient source lookup error", func() {
		r, vm := waitForStateTransferWithSourceError(fmt.Errorf("inventory unavailable"), nil)
		done, err := r.WaitForStateTransfer(vm)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
	})

	It("retries without failing on inventory HTTP 503", func() {
		r, vm := waitForStateTransferWithSourceError(
			liberr.New(http.StatusText(http.StatusServiceUnavailable)), nil)
		done, err := r.WaitForStateTransfer(vm)
		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeFalse())
	})

	It("fails permanently when listing the source VMIM is forbidden", func() {
		r, vm := waitForStateTransferWithSourceError(nil, &forbiddenListClient{})
		done, err := r.WaitForStateTransfer(vm)
		Expect(err).To(HaveOccurred())
		Expect(done).To(BeFalse())
	})

	It("fails permanently on wrapped value NotFoundError", func() {
		r, vm := waitForStateTransferWithSourceError(
			liberr.Wrap(web.NotFoundError{Ref: ref.Ref{ID: "vm-1"}}), nil)
		done, err := r.WaitForStateTransfer(vm)
		Expect(err).To(HaveOccurred())
		Expect(done).To(BeFalse())
	})

	It("fails permanently on wrapped pointer NotFoundError", func() {
		r, vm := waitForStateTransferWithSourceError(
			liberr.Wrap(&web.NotFoundError{Ref: ref.Ref{ID: "vm-1"}}), nil)
		done, err := r.WaitForStateTransfer(vm)
		Expect(err).To(HaveOccurred())
		Expect(done).To(BeFalse())
	})

	It("fails permanently on inventory HTTP 401", func() {
		r, vm := waitForStateTransferWithSourceError(
			liberr.Wrap(web.InventoryHTTPError{StatusCode: http.StatusUnauthorized}), nil)
		done, err := r.WaitForStateTransfer(vm)
		Expect(err).To(HaveOccurred())
		Expect(done).To(BeFalse())
	})

	It("fails permanently on inventory HTTP 403", func() {
		r, vm := waitForStateTransferWithSourceError(
			liberr.Wrap(web.InventoryHTTPError{StatusCode: http.StatusForbidden}), nil)
		done, err := r.WaitForStateTransfer(vm)
		Expect(err).To(HaveOccurred())
		Expect(done).To(BeFalse())
	})

	It("fails permanently when the source VMIM is missing", func() {
		scheme := runtime.NewScheme()
		Expect(cnv.AddToScheme(scheme)).To(Succeed())
		// Empty source client: labeled list returns no VMIM.
		sourceClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		r, vm := waitForStateTransferWithSourceError(nil, sourceClient)
		done, err := r.WaitForStateTransfer(vm)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("Source VMIM not found"))
		Expect(done).To(BeFalse())
	})
})

func waitForStateTransferWithSourceError(inventoryErr error, sourceClient client.Client) (*LiveMigrator, *planapi.VMStatus) {
	scheme := runtime.NewScheme()
	Expect(cnv.AddToScheme(scheme)).To(Succeed())

	vm := &planapi.VMStatus{}
	vm.ID = "vm-1"
	vm.Name = "vm"
	vm.Namespace = "source"
	vm.Ref = ref.Ref{ID: "vm-1", Name: "vm", Namespace: "source"}

	ctx := &plancontext.Context{
		Plan: &api.Plan{
			ObjectMeta: meta.ObjectMeta{UID: "plan-1"},
			Spec:       api.PlanSpec{TargetNamespace: "target"},
		},
		Migration: &api.Migration{ObjectMeta: meta.ObjectMeta{UID: "mig-1"}},
		Log:       logging.WithName("test"),
	}
	ctx.Labeler = plancontext.Labeler{Context: ctx}
	if inventoryErr != nil {
		ctx.Source.Inventory = errInventory{err: inventoryErr}
	} else {
		sourceVM := &model.VM{}
		sourceVM.Name = "vm"
		sourceVM.Namespace = "source"
		ctx.Source.Inventory = vmInventory{vm: sourceVM}
	}

	labels := ctx.Labeler.MigrationVMLabels(vm.Ref)
	destination := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&cnv.VirtualMachineInstanceMigration{
			ObjectMeta: meta.ObjectMeta{Namespace: "target", Name: "tgt-vmim", Labels: labels},
			Status:     cnv.VirtualMachineInstanceMigrationStatus{Phase: cnv.MigrationSucceeded},
		},
	).Build()
	ctx.Destination = plancontext.Destination{Client: destination}
	if sourceClient == nil {
		sourceClient = destination
	}

	return &LiveMigrator{Context: ctx, sourceClient: sourceClient}, vm
}

type errInventory struct {
	webbase.Client
	err error
}

func (s errInventory) Find(resource interface{}, _ webbase.Ref) error {
	return s.err
}

type forbiddenListClient struct {
	client.Client
}

func (c *forbiddenListClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return k8serr.NewForbidden(
		schema.GroupResource{Group: "kubevirt.io", Resource: "virtualmachineinstancemigrations"},
		"list",
		fmt.Errorf("denied"),
	)
}

var _ = Describe("RestoreTargetRunStrategy", func() {
	It("restores Always from the restore-run-strategy annotation", func() {
		scheme := runtime.NewScheme()
		Expect(cnv.AddToScheme(scheme)).To(Succeed())

		vm := &planapi.VMStatus{}
		vm.ID = "vm-1"
		vm.Name = "vm"
		vm.Namespace = "source"
		vm.Ref = ref.Ref{ID: "vm-1", Name: "vm", Namespace: "source"}

		ctx := &plancontext.Context{
			Plan: &api.Plan{
				ObjectMeta: meta.ObjectMeta{UID: "plan-1"},
				Spec:       api.PlanSpec{TargetNamespace: "target"},
			},
			Migration: &api.Migration{ObjectMeta: meta.ObjectMeta{UID: "mig-1"}},
			Log:       logging.WithName("test"),
		}
		ctx.Labeler = plancontext.Labeler{Context: ctx}
		labels := ctx.Labeler.MigrationVMLabels(vm.Ref)
		halted := cnv.RunStrategyHalted
		destination := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&cnv.VirtualMachine{
				ObjectMeta: meta.ObjectMeta{
					Namespace: "target",
					Name:      "vm",
					Labels:    labels,
					Annotations: map[string]string{
						AnnRestoreRunStrategy: string(cnv.RunStrategyAlways),
					},
				},
				Spec: cnv.VirtualMachineSpec{RunStrategy: &halted},
			},
		).Build()
		ctx.Destination = plancontext.Destination{Client: destination}

		r := &LiveMigrator{Context: ctx}
		Expect(r.RestoreTargetRunStrategy(vm)).To(Succeed())

		updated := &cnv.VirtualMachine{}
		Expect(destination.Get(context.TODO(), types.NamespacedName{Namespace: "target", Name: "vm"}, updated)).To(Succeed())
		Expect(updated.Spec.RunStrategy).NotTo(BeNil())
		Expect(*updated.Spec.RunStrategy).To(Equal(cnv.RunStrategyAlways))
		Expect(updated.Spec.Running).To(BeNil())
	})

	It("is a no-op when the restore annotation is missing", func() {
		scheme := runtime.NewScheme()
		Expect(cnv.AddToScheme(scheme)).To(Succeed())

		vm := &planapi.VMStatus{}
		vm.ID = "vm-1"
		vm.Name = "vm"
		vm.Namespace = "source"
		vm.Ref = ref.Ref{ID: "vm-1", Name: "vm", Namespace: "source"}

		ctx := &plancontext.Context{
			Plan: &api.Plan{
				ObjectMeta: meta.ObjectMeta{UID: "plan-1"},
				Spec:       api.PlanSpec{TargetNamespace: "target"},
			},
			Migration: &api.Migration{ObjectMeta: meta.ObjectMeta{UID: "mig-1"}},
			Log:       logging.WithName("test"),
		}
		ctx.Labeler = plancontext.Labeler{Context: ctx}
		labels := ctx.Labeler.MigrationVMLabels(vm.Ref)
		halted := cnv.RunStrategyHalted
		destination := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&cnv.VirtualMachine{
				ObjectMeta: meta.ObjectMeta{Namespace: "target", Name: "vm", Labels: labels},
				Spec:       cnv.VirtualMachineSpec{RunStrategy: &halted},
			},
		).Build()
		ctx.Destination = plancontext.Destination{Client: destination}

		r := &LiveMigrator{Context: ctx}
		Expect(r.RestoreTargetRunStrategy(vm)).To(Succeed())

		updated := &cnv.VirtualMachine{}
		Expect(destination.Get(context.TODO(), types.NamespacedName{Namespace: "target", Name: "vm"}, updated)).To(Succeed())
		Expect(*updated.Spec.RunStrategy).To(Equal(cnv.RunStrategyHalted))
	})
})

var _ = Describe("EnsureSourceVMIM", func() {
	// Cross-namespace live migration on a single cluster: the source and
	// destination providers are the same, so SourceClient and the destination
	// client address the same cluster. The target VMIM already exists in the
	// target namespace carrying identical migration labels. The source VMIM must
	// still be created in the source namespace (MTV-7232).
	It("creates the source VMIM even when a target VMIM with identical labels exists", func() {
		scheme := runtime.NewScheme()
		Expect(cnv.AddToScheme(scheme)).To(Succeed())

		vm := &planapi.VMStatus{}
		vm.ID = "vm-1"
		vm.Name = "vm"
		vm.Namespace = "source"

		ctx := &plancontext.Context{
			Plan: &api.Plan{
				ObjectMeta: meta.ObjectMeta{UID: "plan-1"},
				Spec:       api.PlanSpec{TargetNamespace: "target"},
			},
			Migration: &api.Migration{ObjectMeta: meta.ObjectMeta{UID: "mig-1"}},
			Log:       logging.WithName("test"),
		}
		ctx.Labeler = plancontext.Labeler{Context: ctx}

		// Target VMIM already present in the target namespace with identical labels.
		targetVMIM := &cnv.VirtualMachineInstanceMigration{
			ObjectMeta: meta.ObjectMeta{
				Namespace: "target",
				Name:      "forklift-target",
				Labels:    ctx.Labeler.MigrationVMLabels(vm.Ref),
			},
		}
		cluster := fake.NewClientBuilder().WithScheme(scheme).WithObjects(targetVMIM).Build()
		ctx.Destination = plancontext.Destination{Client: cluster}

		r := &Ensurer{
			Ensurer:      &ensurer.Ensurer{Context: ctx},
			SourceClient: cluster,
		}

		source := &cnv.VirtualMachineInstanceMigration{
			ObjectMeta: meta.ObjectMeta{
				Namespace:    "source",
				GenerateName: "forklift-",
				Labels:       ctx.Labeler.MigrationVMLabels(vm.Ref),
			},
			Spec: cnv.VirtualMachineInstanceMigrationSpec{
				VMIName: "vm",
				SendTo: &cnv.VirtualMachineInstanceMigrationSource{
					MigrationID: "vm-1-mig-1",
					ConnectURL:  "tcp://sync",
				},
			},
		}

		Expect(r.EnsureSourceVMIM(vm, source)).To(Succeed())

		list := &cnv.VirtualMachineInstanceMigrationList{}
		Expect(cluster.List(context.Background(), list, &client.ListOptions{Namespace: "source"})).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Spec.SendTo).ToNot(BeNil())
	})

	It("does not create a duplicate source VMIM when one already exists", func() {
		scheme := runtime.NewScheme()
		Expect(cnv.AddToScheme(scheme)).To(Succeed())

		vm := &planapi.VMStatus{}
		vm.ID = "vm-1"
		vm.Name = "vm"
		vm.Namespace = "source"

		ctx := &plancontext.Context{
			Plan: &api.Plan{
				ObjectMeta: meta.ObjectMeta{UID: "plan-1"},
				Spec:       api.PlanSpec{TargetNamespace: "target"},
			},
			Migration: &api.Migration{ObjectMeta: meta.ObjectMeta{UID: "mig-1"}},
			Log:       logging.WithName("test"),
		}
		ctx.Labeler = plancontext.Labeler{Context: ctx}

		existing := &cnv.VirtualMachineInstanceMigration{
			ObjectMeta: meta.ObjectMeta{
				Namespace: "source",
				Name:      "forklift-existing",
				Labels:    ctx.Labeler.MigrationVMLabels(vm.Ref),
			},
		}
		cluster := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()
		ctx.Destination = plancontext.Destination{Client: cluster}

		r := &Ensurer{
			Ensurer:      &ensurer.Ensurer{Context: ctx},
			SourceClient: cluster,
		}

		source := &cnv.VirtualMachineInstanceMigration{
			ObjectMeta: meta.ObjectMeta{
				Namespace:    "source",
				GenerateName: "forklift-",
				Labels:       ctx.Labeler.MigrationVMLabels(vm.Ref),
			},
		}

		Expect(r.EnsureSourceVMIM(vm, source)).To(Succeed())

		list := &cnv.VirtualMachineInstanceMigrationList{}
		Expect(cluster.List(context.Background(), list, &client.ListOptions{Namespace: "source"})).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Name).To(Equal("forklift-existing"))
	})
})

func revision(namespace, name, data string) *appsv1.ControllerRevision {
	return &appsv1.ControllerRevision{
		ObjectMeta: meta.ObjectMeta{Namespace: namespace, Name: name},
		Data:       runtime.RawExtension{Raw: []byte(data)},
	}
}

func revisionClients(objects ...client.Object) (client.Client, client.Client) {
	scheme := runtime.NewScheme()
	Expect(appsv1.AddToScheme(scheme)).To(Succeed())
	source := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	destination := fake.NewClientBuilder().WithScheme(scheme).Build()
	return source, destination
}

func revisionContext(destination client.Client) *plancontext.Context {
	ctx := &plancontext.Context{
		Plan: &api.Plan{
			ObjectMeta: meta.ObjectMeta{UID: "plan-1"},
			Spec:       api.PlanSpec{TargetNamespace: "target"},
		},
		Migration:   &api.Migration{ObjectMeta: meta.ObjectMeta{UID: "mig-1"}},
		Destination: plancontext.Destination{Client: destination},
		Log:         logging.WithName("test"),
	}
	ctx.Labeler = plancontext.Labeler{Context: ctx}
	return ctx
}

func revisionEnsurer(source, destination client.Client) *Ensurer {
	return &Ensurer{
		Ensurer:      &ensurer.Ensurer{Context: revisionContext(destination)},
		SourceClient: source,
	}
}

func expectRevision(destination client.Client, name, data string) {
	got := &appsv1.ControllerRevision{}
	Expect(destination.Get(context.Background(), types.NamespacedName{Namespace: "target", Name: name}, got)).To(Succeed())
	Expect(got.Data.Raw).To(Equal([]byte(data)))
}

func makeBuilder(networkPairs ...api.NetworkPair) *Builder {
	b := &Builder{}
	b.Context = &plancontext.Context{}
	b.Map.Network = &api.NetworkMap{
		Spec: api.NetworkMapSpec{
			Map: networkPairs,
		},
	}
	// Set up a Plan with target namespace for testing
	b.Plan = &api.Plan{
		Spec: api.PlanSpec{
			TargetNamespace: "target",
		},
	}
	return b
}

func makeVM(networkName string) *cnv.VirtualMachine {
	return &cnv.VirtualMachine{
		Spec: cnv.VirtualMachineSpec{
			Template: &cnv.VirtualMachineInstanceTemplateSpec{
				Spec: cnv.VirtualMachineInstanceSpec{
					Networks: []cnv.Network{
						// Multus network that should be remapped
						{
							Name: "net-multus",
							NetworkSource: cnv.NetworkSource{
								Multus: &cnv.MultusNetwork{NetworkName: networkName},
							},
						},
					},
				},
			},
		},
	}
}

var _ = Describe("Ensurer", func() {
	var (
		ctx          *plancontext.Context
		migrationUID = types.UID("migration-uid-1")
		planUID      = types.UID("plan-uid-1")
		targetNS     = "target-ns"
	)

	newEnsurer := func(objects ...client.Object) Ensurer {
		scheme := runtime.NewScheme()
		Expect(core.AddToScheme(scheme)).To(Succeed())
		Expect(cnv.AddToScheme(scheme)).To(Succeed())
		Expect(cdi.AddToScheme(scheme)).To(Succeed())
		host := fake.NewClientBuilder().WithScheme(scheme).Build()
		destination := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
		ctx = &plancontext.Context{
			Client: host,
			Plan: &api.Plan{
				ObjectMeta: meta.ObjectMeta{Name: "plan", Namespace: "plan-ns", UID: planUID},
				Spec:       api.PlanSpec{TargetNamespace: targetNS},
			},
			Migration: &api.Migration{ObjectMeta: meta.ObjectMeta{Name: "test", Namespace: "plan-ns", UID: migrationUID}},
			Log:       logging.WithName("ensurer-test"),
		}
		ctx.Destination = plancontext.Destination{Client: destination}
		ctx.Labeler = plancontext.Labeler{Context: ctx}
		return Ensurer{
			Ensurer:      &ensurer.Ensurer{Context: ctx},
			SourceClient: destination,
		}
	}

	vmStatus := func() *planapi.VMStatus {
		vm := &planapi.VMStatus{}
		vm.ID = "vm-1"
		vm.Name = "vm"
		vm.Namespace = "source"
		vm.Ref = ref.Ref{ID: "vm-1", Name: "vm", Namespace: "source"}
		return vm
	}

	vmLabels := func() map[string]string {
		return map[string]string{
			plancontext.LabelMigration: string(migrationUID),
			plancontext.LabelPlan:      string(planUID),
			plancontext.LabelVM:        "vm-1",
		}
	}

	targetVM := func() *cnv.VirtualMachine {
		return &cnv.VirtualMachine{
			ObjectMeta: meta.ObjectMeta{
				Name:      "vm",
				Namespace: targetNS,
				UID:       types.UID("vm-uid-1"),
				Labels:    vmLabels(),
			},
		}
	}

	mkDV := func(name string) *cdi.DataVolume {
		return &cdi.DataVolume{
			ObjectMeta: meta.ObjectMeta{Name: name, Namespace: targetNS, Labels: vmLabels()},
		}
	}

	mkPVC := func(name string) *core.PersistentVolumeClaim {
		return &core.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{Name: name, Namespace: targetNS, Labels: vmLabels()},
		}
	}

	It("sets a VirtualMachine owner reference and the migration-done label on DataVolumes and PersistentVolumeClaims", func() {
		ensurerInst := newEnsurer(
			targetVM(),
			mkDV("dv-1"), mkDV("dv-2"),
			mkPVC("pvc-1"), mkPVC("pvc-2"),
		)
		Expect(ensurerInst.EnsureOwnerReferences(vmStatus())).To(Succeed())

		for _, name := range []string{"dv-1", "dv-2"} {
			dv := &cdi.DataVolume{}
			Expect(ctx.Destination.Get(context.TODO(), types.NamespacedName{Name: name, Namespace: targetNS}, dv)).To(Succeed())
			Expect(dv.OwnerReferences).To(HaveLen(1))
			Expect(dv.OwnerReferences[0].Kind).To(Equal("VirtualMachine"))
			Expect(dv.OwnerReferences[0].Name).To(Equal("vm"))
			Expect(dv.OwnerReferences[0].UID).To(Equal(types.UID("vm-uid-1")))
			Expect(dv.Labels).To(HaveKeyWithValue(plancontext.LabelMigrationDone, string(migrationUID)))
			Expect(dv.Labels).To(HaveKeyWithValue(plancontext.LabelVM, "vm-1"))
		}
		for _, name := range []string{"pvc-1", "pvc-2"} {
			pvc := &core.PersistentVolumeClaim{}
			Expect(ctx.Destination.Get(context.TODO(), types.NamespacedName{Name: name, Namespace: targetNS}, pvc)).To(Succeed())
			Expect(pvc.OwnerReferences).To(HaveLen(1))
			Expect(pvc.OwnerReferences[0].Kind).To(Equal("VirtualMachine"))
			Expect(pvc.OwnerReferences[0].Name).To(Equal("vm"))
			Expect(pvc.OwnerReferences[0].UID).To(Equal(types.UID("vm-uid-1")))
			Expect(pvc.Labels).To(HaveKeyWithValue(plancontext.LabelMigrationDone, string(migrationUID)))
			Expect(pvc.Labels).To(HaveKeyWithValue(plancontext.LabelVM, "vm-1"))
		}
	})

	It("preserves pre-existing labels when adding the migration-done label", func() {
		dv := mkDV("dv-keep")
		dv.Labels["existing"] = "keep"
		ensurerInst := newEnsurer(targetVM(), dv)
		Expect(ensurerInst.EnsureOwnerReferences(vmStatus())).To(Succeed())

		got := &cdi.DataVolume{}
		Expect(ctx.Destination.Get(context.TODO(), types.NamespacedName{Name: "dv-keep", Namespace: targetNS}, got)).To(Succeed())
		Expect(got.Labels).To(HaveKeyWithValue("existing", "keep"))
		Expect(got.Labels).To(HaveKeyWithValue(plancontext.LabelMigrationDone, string(migrationUID)))
	})

	It("does not touch DataVolumes and PersistentVolumeClaims of another VM", func() {
		otherLabels := vmLabels()
		otherLabels[plancontext.LabelVM] = "vm-2"
		dv := mkDV("dv-other")
		dv.Labels = otherLabels
		pvc := mkPVC("pvc-other")
		pvc.Labels = otherLabels

		ensurerInst := newEnsurer(targetVM(), dv, pvc)
		Expect(ensurerInst.EnsureOwnerReferences(vmStatus())).To(Succeed())

		gotDV := &cdi.DataVolume{}
		Expect(ctx.Destination.Get(context.TODO(), types.NamespacedName{Name: "dv-other", Namespace: targetNS}, gotDV)).To(Succeed())
		Expect(gotDV.OwnerReferences).To(BeEmpty())
		Expect(gotDV.Labels).NotTo(HaveKey(plancontext.LabelMigrationDone))

		gotPVC := &core.PersistentVolumeClaim{}
		Expect(ctx.Destination.Get(context.TODO(), types.NamespacedName{Name: "pvc-other", Namespace: targetNS}, gotPVC)).To(Succeed())
		Expect(gotPVC.OwnerReferences).To(BeEmpty())
		Expect(gotPVC.Labels).NotTo(HaveKey(plancontext.LabelMigrationDone))
	})

	It("fails when the target VM does not exist", func() {
		ensurerInst := newEnsurer(mkDV("dv-1"))
		err := ensurerInst.EnsureOwnerReferences(vmStatus())
		Expect(err).To(HaveOccurred())
	})
})
