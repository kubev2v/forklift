package ocp

import (
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/ocp"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/settings"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	cnv "kubevirt.io/api/core/v1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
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
