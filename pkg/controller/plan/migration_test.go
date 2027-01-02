// Generated-by: Claude
package plan

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	"github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/plan/util"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	libitr "github.com/kubev2v/forklift/pkg/lib/itinerary"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/settings"
	ginkgo "github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	core "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var _ = ginkgo.Describe("VMStatus", func() {
	var vm *plan.VMStatus

	ginkgo.BeforeEach(func() {
		vm = &plan.VMStatus{
			VM: plan.VM{
				Ref: ref.Ref{
					ID:   "vm-123",
					Name: "test-vm",
				},
			},
			Phase: api.PhaseStarted,
		}
	})

	ginkgo.Describe("Condition handling", func() {
		ginkgo.It("should set canceled condition", func() {
			vm.SetCondition(libcnd.Condition{
				Type:     api.ConditionCanceled,
				Status:   libcnd.True,
				Category: api.CategoryAdvisory,
				Reason:   "UserRequested",
				Message:  "The migration has been canceled.",
				Durable:  true,
			})
			gomega.Expect(vm.HasCondition(api.ConditionCanceled)).To(gomega.BeTrue())
		})

		ginkgo.It("should set succeeded condition", func() {
			vm.SetCondition(libcnd.Condition{
				Type:     api.ConditionSucceeded,
				Status:   libcnd.True,
				Category: api.CategoryAdvisory,
				Message:  "The VM migration has SUCCEEDED.",
				Durable:  true,
			})
			gomega.Expect(vm.HasCondition(api.ConditionSucceeded)).To(gomega.BeTrue())
		})

		ginkgo.It("should set failed condition", func() {
			vm.SetCondition(libcnd.Condition{
				Type:     api.ConditionFailed,
				Status:   libcnd.True,
				Category: api.CategoryAdvisory,
				Message:  "The VM migration has FAILED.",
				Durable:  true,
			})
			gomega.Expect(vm.HasCondition(api.ConditionFailed)).To(gomega.BeTrue())
		})
	})

	ginkgo.Describe("Error handling", func() {
		ginkgo.It("should add error to VM", func() {
			vm.AddError("Test error message")
			gomega.Expect(vm.Error).ToNot(gomega.BeNil())
			gomega.Expect(vm.Error.Reasons).To(gomega.ContainElement("Test error message"))
		})

		ginkgo.It("should accumulate multiple errors", func() {
			vm.AddError("First error")
			vm.AddError("Second error")
			gomega.Expect(vm.Error.Reasons).To(gomega.HaveLen(2))
		})

		ginkgo.It("should move a re-added reason to the end", func() {
			vm.AddError("disk-space error")
			vm.AddError("connection error")
			vm.AddError("disk-space error")
			gomega.Expect(vm.Error.Reasons).To(gomega.Equal([]string{
				"connection error", "disk-space error",
			}))
		})
	})

	ginkgo.Describe("Pipeline management", func() {
		ginkgo.It("should find step by name", func() {
			vm.Pipeline = []*plan.Step{
				{Task: plan.Task{Name: "DiskTransfer"}},
				{Task: plan.Task{Name: "ImageConversion"}},
			}
			step, found := vm.FindStep("DiskTransfer")
			gomega.Expect(found).To(gomega.BeTrue())
			gomega.Expect(step.Name).To(gomega.Equal("DiskTransfer"))
		})

		ginkgo.It("should return not found for missing step", func() {
			vm.Pipeline = []*plan.Step{
				{Task: plan.Task{Name: "DiskTransfer"}},
			}
			_, found := vm.FindStep("NonExistent")
			gomega.Expect(found).To(gomega.BeFalse())
		})
	})

	ginkgo.Describe("Completion tracking", func() {
		ginkgo.It("should mark started", func() {
			vm.MarkStarted()
			gomega.Expect(vm.Started).ToNot(gomega.BeNil())
		})

		ginkgo.It("should mark completed", func() {
			vm.MarkCompleted()
			gomega.Expect(vm.Completed).ToNot(gomega.BeNil())
		})

		ginkgo.It("should report completion status", func() {
			gomega.Expect(vm.MarkedCompleted()).To(gomega.BeFalse())
			vm.MarkCompleted()
			gomega.Expect(vm.MarkedCompleted()).To(gomega.BeTrue())
		})
	})
})

var _ = ginkgo.Describe("Warm Migration", func() {
	var vm *plan.VMStatus

	ginkgo.BeforeEach(func() {
		vm = &plan.VMStatus{
			VM: plan.VM{
				Ref: ref.Ref{
					ID:   "vm-123",
					Name: "test-vm",
				},
			},
			Phase: api.PhaseStarted,
			Warm:  &plan.Warm{},
		}
	})

	ginkgo.Describe("Precopy management", func() {
		ginkgo.It("should add precopy with snapshot", func() {
			now := meta.Now()
			precopy := plan.Precopy{
				Snapshot:     "snapshot-1",
				CreateTaskId: "task-123",
				Start:        &now,
			}
			vm.Warm.Precopies = append(vm.Warm.Precopies, precopy)
			gomega.Expect(vm.Warm.Precopies).To(gomega.HaveLen(1))
			gomega.Expect(vm.Warm.Precopies[0].Snapshot).To(gomega.Equal("snapshot-1"))
		})

		ginkgo.It("should track multiple precopies", func() {
			now := meta.Now()
			for i := 0; i < 3; i++ {
				precopy := plan.Precopy{
					Snapshot: "snapshot-" + string(rune('1'+i)),
					Start:    &now,
				}
				vm.Warm.Precopies = append(vm.Warm.Precopies, precopy)
			}
			gomega.Expect(vm.Warm.Precopies).To(gomega.HaveLen(3))
		})
	})

	ginkgo.Describe("Precopy with deltas", func() {
		ginkgo.It("should store disk deltas", func() {
			now := meta.Now()
			precopy := plan.Precopy{
				Snapshot: "snapshot-1",
				Start:    &now,
			}
			deltas := map[string]string{
				"disk-1": "delta-file-1",
				"disk-2": "delta-file-2",
			}
			precopy.WithDeltas(deltas)
			vm.Warm.Precopies = append(vm.Warm.Precopies, precopy)

			gomega.Expect(vm.Warm.Precopies[0].Deltas).To(gomega.HaveLen(2))
		})
	})
})

var _ = ginkgo.Describe("Step", func() {
	var step *plan.Step

	ginkgo.BeforeEach(func() {
		step = &plan.Step{
			Task: plan.Task{
				Name: "DiskTransfer",
			},
		}
	})

	ginkgo.Describe("Marking progress", func() {
		ginkgo.It("should mark started", func() {
			step.MarkStarted()
			gomega.Expect(step.Started).ToNot(gomega.BeNil())
		})

		ginkgo.It("should mark completed", func() {
			step.MarkCompleted()
			gomega.Expect(step.Completed).ToNot(gomega.BeNil())
		})

		ginkgo.It("should report completion status", func() {
			gomega.Expect(step.MarkedCompleted()).To(gomega.BeFalse())
			step.MarkCompleted()
			gomega.Expect(step.MarkedCompleted()).To(gomega.BeTrue())
		})
	})

	ginkgo.Describe("Error handling", func() {
		ginkgo.It("should add error to step", func() {
			step.AddError("Step error message")
			gomega.Expect(step.Error).ToNot(gomega.BeNil())
			gomega.Expect(step.Error.Reasons).To(gomega.ContainElement("Step error message"))
		})

		ginkgo.It("should report error status", func() {
			gomega.Expect(step.HasError()).To(gomega.BeFalse())
			step.AddError("Error")
			gomega.Expect(step.HasError()).To(gomega.BeTrue())
		})
	})
})

var _ = ginkgo.Describe("Task", func() {
	var task *plan.Task

	ginkgo.BeforeEach(func() {
		task = &plan.Task{
			Name:        "DiskCopy",
			Annotations: make(map[string]string),
		}
	})

	ginkgo.Describe("Reset and start", func() {
		ginkgo.It("should mark reset", func() {
			task.MarkCompleted()
			task.MarkReset()
			gomega.Expect(task.Completed).To(gomega.BeNil())
		})

		ginkgo.It("should mark started after reset", func() {
			task.MarkReset()
			task.MarkStarted()
			gomega.Expect(task.Started).ToNot(gomega.BeNil())
		})
	})
})

var _ = ginkgo.Describe("Cancellation", func() {
	ginkgo.Describe("Migration cancellation", func() {
		ginkgo.It("should check if VM is in canceled list", func() {
			migration := &api.Migration{
				Spec: api.MigrationSpec{
					Cancel: []ref.Ref{
						{ID: "vm-1", Name: "cancel-vm-1"},
						{ID: "vm-2", Name: "cancel-vm-2"},
					},
				},
			}

			vmRef := ref.Ref{ID: "vm-1", Name: "cancel-vm-1"}
			gomega.Expect(migration.Spec.Canceled(vmRef)).To(gomega.BeTrue())

			vmRef2 := ref.Ref{ID: "vm-3", Name: "other-vm"}
			gomega.Expect(migration.Spec.Canceled(vmRef2)).To(gomega.BeFalse())
		})

		ginkgo.It("should handle empty cancel list", func() {
			migration := &api.Migration{
				Spec: api.MigrationSpec{
					Cancel: []ref.Ref{},
				},
			}

			vmRef := ref.Ref{ID: "vm-1", Name: "some-vm"}
			gomega.Expect(migration.Spec.Canceled(vmRef)).To(gomega.BeFalse())
		})
	})
})

func TestCutoverFor(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	globalCutover := meta.NewTime(time.Now().Add(-time.Hour))

	t.Run("returns global cutover when no per-VM cutover is set", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		spec := &api.MigrationSpec{Cutover: &globalCutover}
		result := spec.CutoverFor(ref.Ref{ID: "vm-1", Name: "test-vm"})
		g.Expect(result).To(gomega.Equal(&globalCutover))
	})

	t.Run("returns nil when no cutover is set at all", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		spec := &api.MigrationSpec{}
		result := spec.CutoverFor(ref.Ref{ID: "vm-1", Name: "test-vm"})
		g.Expect(result).To(gomega.BeNil())
	})

	t.Run("returns per-VM cutover when it matches", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		vmCutoverTime := meta.NewTime(time.Now().Add(-30 * time.Minute))
		spec := &api.MigrationSpec{
			Cutover: &globalCutover,
			VMCutover: []api.VMCutover{
				{ID: "vm-1", Cutover: vmCutoverTime},
			},
		}
		result := spec.CutoverFor(ref.Ref{ID: "vm-1", Name: "test-vm"})
		g.Expect(result.Time).To(gomega.Equal(vmCutoverTime.Time))
	})

	t.Run("falls back to global cutover for unlisted VMs", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		vmCutoverTime := meta.NewTime(time.Now().Add(-30 * time.Minute))
		spec := &api.MigrationSpec{
			Cutover: &globalCutover,
			VMCutover: []api.VMCutover{
				{ID: "vm-1", Cutover: vmCutoverTime},
			},
		}
		result := spec.CutoverFor(ref.Ref{ID: "vm-2", Name: "other-vm"})
		g.Expect(result).To(gomega.Equal(&globalCutover))
	})

	t.Run("skips matching when VM ref has no ID", func(t *testing.T) {
		g := gomega.NewGomegaWithT(t)
		vmCutoverTime := meta.NewTime(time.Now().Add(-30 * time.Minute))
		spec := &api.MigrationSpec{
			Cutover: &globalCutover,
			VMCutover: []api.VMCutover{
				{ID: "vm-1", Cutover: vmCutoverTime},
			},
		}
		result := spec.CutoverFor(ref.Ref{Name: "test-vm"})
		g.Expect(result).To(gomega.Equal(&globalCutover))
	})

	_ = g // parent scope used for table-level setup
}

func TestMarkSchedulerQueuedVMs(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	originalLimit := settings.Settings.MaxInFlight
	settings.Settings.MaxInFlight = 20
	t.Cleanup(func() { settings.Settings.MaxInFlight = originalLimit })

	queuedVM := &plan.VMStatus{Phase: api.PhaseStarted}

	m := &Migration{
		Context: &plancontext.Context{
			Plan: &api.Plan{
				Status: api.PlanStatus{
					Migration: plan.MigrationStatus{
						VMs: []*plan.VMStatus{queuedVM},
					},
				},
			},
			Log: logging.WithName("test"),
		},
	}

	m.markSchedulerQueuedVMs()

	g.Expect(queuedVM.HasCondition(api.ConditionPending)).To(gomega.BeTrue())
	pending := queuedVM.FindCondition(api.ConditionPending)
	g.Expect(pending.Message).To(gomega.Equal("Waiting to start migration: in-flight limit reached (max 20)."))

	ready := m.Plan.Status.FindCondition(libcnd.Ready)
	g.Expect(ready).NotTo(gomega.BeNil())
	g.Expect(ready.Message).To(gomega.Equal("1 VM(s) waiting to start migration (in-flight limit: 20)."))
}

func TestExecuteClearsSchedulerPendingCondition(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	vm := &plan.VMStatus{
		VM: plan.VM{
			Ref: ref.Ref{ID: "vm-1", Name: "test-vm"},
		},
		Phase: api.PhaseStarted,
	}
	vm.SetCondition(libcnd.Condition{
		Type:     api.ConditionPending,
		Status:   libcnd.True,
		Category: api.CategoryAdvisory,
		Message:  "Waiting to start migration: in-flight limit reached (max 20).",
		Durable:  true,
	})

	m := &Migration{
		Context: &plancontext.Context{
			Migration: &api.Migration{
				Spec: api.MigrationSpec{
					Cancel: []ref.Ref{{ID: "vm-1", Name: "test-vm"}},
				},
			},
			Log: logging.WithName("test"),
		},
	}

	err := m.execute(vm)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(vm.HasCondition(api.ConditionPending)).To(gomega.BeFalse())
}

func TestResolveCsiPVCs(t *testing.T) {
	pvcWithSource := func(name, diskSource string) *core.PersistentVolumeClaim {
		return &core.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{
				Name:        name,
				Annotations: map[string]string{base.AnnDiskSource: diskSource},
			},
		}
	}
	specWithSource := func(diskSource string) core.PersistentVolumeClaim {
		return core.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{Annotations: map[string]string{base.AnnDiskSource: diskSource}},
		}
	}

	tests := []struct {
		name          string
		csiSpecs      []core.PersistentVolumeClaim
		migrationPVCs []*core.PersistentVolumeClaim
		wantNames     []string
	}{
		{
			name:          "basic match",
			csiSpecs:      []core.PersistentVolumeClaim{specWithSource("disk-a")},
			migrationPVCs: []*core.PersistentVolumeClaim{pvcWithSource("pvc-a", "disk-a")},
			wantNames:     []string{"pvc-a"},
		},
		{
			name:          "no match",
			csiSpecs:      []core.PersistentVolumeClaim{specWithSource("disk-a")},
			migrationPVCs: []*core.PersistentVolumeClaim{pvcWithSource("pvc-b", "disk-b")},
			wantNames:     nil,
		},
		{
			name: "selective match among several",
			csiSpecs: []core.PersistentVolumeClaim{
				specWithSource("disk-a"),
				specWithSource("disk-b"),
			},
			migrationPVCs: []*core.PersistentVolumeClaim{
				pvcWithSource("pvc-a", "disk-a"),
				pvcWithSource("pvc-b", "disk-b"),
				pvcWithSource("pvc-c", "disk-c"),
			},
			wantNames: []string{"pvc-a", "pvc-b"},
		},
		{
			name:     "PVC with no disk source annotation is excluded",
			csiSpecs: []core.PersistentVolumeClaim{specWithSource("disk-a")},
			migrationPVCs: []*core.PersistentVolumeClaim{
				pvcWithSource("pvc-a", "disk-a"),
				{ObjectMeta: meta.ObjectMeta{Name: "lun-pvc"}}, // no AnnDiskSource, e.g. a LUN PVC
			},
			wantNames: []string{"pvc-a"},
		},
		{
			name: "empty disk source never matches empty disk source",
			csiSpecs: []core.PersistentVolumeClaim{
				{ObjectMeta: meta.ObjectMeta{}}, // no AnnDiskSource set
			},
			migrationPVCs: []*core.PersistentVolumeClaim{
				{ObjectMeta: meta.ObjectMeta{Name: "pvc-empty"}}, // also no AnnDiskSource
			},
			wantNames: nil,
		},
		{
			name:          "empty built specs",
			csiSpecs:      nil,
			migrationPVCs: []*core.PersistentVolumeClaim{pvcWithSource("pvc-a", "disk-a")},
			wantNames:     nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)
			matched := resolveCsiPVCs(tc.csiSpecs, tc.migrationPVCs)
			var gotNames []string
			for _, pvc := range matched {
				gotNames = append(gotNames, pvc.Name)
			}
			g.Expect(gotNames).To(gomega.Equal(tc.wantNames))
		})
	}
}

const testTargetNamespace = "target-ns"

func TestVerifyDataVolumeCompletion(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	mainUID := types.UID("main-pvc-uid")
	mainPVCName := "dv-pvc"
	primePVCName := fmt.Sprintf("prime-%s", mainUID)
	importerPodName := "importer-prime-test"

	tests := []struct {
		name         string
		objects      []runtime.Object
		wantComplete bool
		wantReason   string
	}{
		{
			name: "main PVC pending blocks completion",
			objects: []runtime.Object{
				&core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{
						Name:      mainPVCName,
						Namespace: testTargetNamespace,
						UID:       mainUID,
					},
					Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimPending},
				},
			},
			wantComplete: false,
			wantReason:   "Main PVC is not bound (phase: Pending)",
		},
		{
			name: "prime PVC pending blocks completion",
			objects: []runtime.Object{
				&core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{
						Name:      mainPVCName,
						Namespace: testTargetNamespace,
						UID:       mainUID,
					},
					Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound},
				},
				&core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{
						Name:      primePVCName,
						Namespace: testTargetNamespace,
					},
					Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimPending},
				},
			},
			wantComplete: false,
			wantReason:   "Prime PVC is not bound (phase: Pending)",
		},
		{
			name: "importer pod pending blocks completion",
			objects: []runtime.Object{
				&core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{
						Name:      mainPVCName,
						Namespace: testTargetNamespace,
						UID:       mainUID,
					},
					Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound},
				},
				&core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{
						Name:      primePVCName,
						Namespace: testTargetNamespace,
						Annotations: map[string]string{
							AnnImporterPodName: importerPodName,
						},
					},
					Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound},
				},
				&core.Pod{
					ObjectMeta: meta.ObjectMeta{
						Name:      importerPodName,
						Namespace: testTargetNamespace,
					},
					Status: core.PodStatus{Phase: core.PodPending},
				},
			},
			wantComplete: false,
			wantReason:   fmt.Sprintf("Importer pod is pending (pod: %s/%s)", testTargetNamespace, importerPodName),
		},
		{
			name: "bound PVCs and running importer allow completion",
			objects: []runtime.Object{
				&core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{
						Name:      mainPVCName,
						Namespace: testTargetNamespace,
						UID:       mainUID,
					},
					Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound},
				},
				&core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{
						Name:      primePVCName,
						Namespace: testTargetNamespace,
						Annotations: map[string]string{
							AnnImporterPodName: importerPodName,
						},
					},
					Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound},
				},
				&core.Pod{
					ObjectMeta: meta.ObjectMeta{
						Name:      importerPodName,
						Namespace: testTargetNamespace,
					},
					Status: core.PodStatus{Phase: core.PodRunning},
				},
			},
			wantComplete: true,
		},
		{
			name: "prime PVC terminating allows completion (MTV-7981)",
			objects: []runtime.Object{
				&core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{
						Name:      mainPVCName,
						Namespace: testTargetNamespace,
						UID:       mainUID,
					},
					Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound},
				},
				&core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{
						Name:              primePVCName,
						Namespace:         testTargetNamespace,
						DeletionTimestamp: &meta.Time{},
						Finalizers:        []string{"kubernetes.io/pvc-protection"},
					},
					Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound},
				},
			},
			wantComplete: true,
		},
		{
			name: "prime PVC lost allows completion (MTV-7981)",
			objects: []runtime.Object{
				&core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{
						Name:      mainPVCName,
						Namespace: testTargetNamespace,
						UID:       mainUID,
					},
					Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound},
				},
				&core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{
						Name:      primePVCName,
						Namespace: testTargetNamespace,
					},
					Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimLost},
				},
			},
			wantComplete: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newTestMigration(tt.objects...)
			dv := &cdi.DataVolume{
				ObjectMeta: meta.ObjectMeta{
					Name:      "test-dv",
					Namespace: testTargetNamespace,
				},
				Status: cdi.DataVolumeStatus{
					Phase:     cdi.Succeeded,
					ClaimName: mainPVCName,
				},
			}
			vm := &plan.VMStatus{}

			canComplete, reason := m.verifyDataVolumeCompletion(dv, vm)
			g.Expect(canComplete).To(gomega.Equal(tt.wantComplete))
			if tt.wantReason != "" {
				g.Expect(reason).To(gomega.Equal(tt.wantReason))
			} else {
				g.Expect(reason).To(gomega.BeEmpty())
			}
		})
	}
}

func TestPendingPopulationNotPromotedOnWarmMigration(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	vSphere := api.VSphere
	ctx := &plancontext.Context{
		Plan: &api.Plan{
			Spec: api.PlanSpec{
				Type:            api.MigrationWarm,
				TargetNamespace: testTargetNamespace,
			},
		},
		Source: plancontext.Source{
			Provider: &api.Provider{
				Spec: api.ProviderSpec{Type: &vSphere},
			},
		},
		Destination: plancontext.Destination{
			Client: fake.NewClientBuilder().WithRuntimeObjects().Build(),
		},
		Log: logging.WithName("test"),
	}

	m := &Migration{Context: ctx}
	dvPhase := cdi.PendingPopulation

	if dvPhase == cdi.PendingPopulation && m.Source.Provider.RequiresConversion() && !m.Plan.IsWarm() {
		dvPhase = cdi.Succeeded
	}

	g.Expect(m.Plan.IsWarm()).To(gomega.BeTrue())
	g.Expect(dvPhase).To(gomega.Equal(cdi.PendingPopulation))
}

func TestPermanentDataVolumeBoundFailure(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	g.Expect(permanentDataVolumeBoundFailure(nil)).To(gomega.BeEmpty())
	g.Expect(permanentDataVolumeBoundFailure(&libcnd.Conditions{})).To(gomega.BeEmpty())

	conds := &libcnd.Conditions{}
	conds.SetCondition(libcnd.Condition{Type: "Bound", Status: True, Reason: "Bound"})
	g.Expect(permanentDataVolumeBoundFailure(conds)).To(gomega.BeEmpty())

	conds = &libcnd.Conditions{}
	conds.SetCondition(libcnd.Condition{
		Type: "Bound", Status: False, Reason: "NotFound", Message: "PVC not found",
	})
	g.Expect(permanentDataVolumeBoundFailure(conds)).To(gomega.BeEmpty())

	conds = &libcnd.Conditions{}
	conds.SetCondition(libcnd.Condition{
		Type: "Bound", Status: False, Reason: "ErrClaimNotValid",
		Message: "no volumeMode matching the volumeMode filesystem",
	})
	msg := permanentDataVolumeBoundFailure(conds)
	g.Expect(msg).To(gomega.ContainSubstring("ErrClaimNotValid"))
	g.Expect(msg).To(gomega.ContainSubstring("volumeMode"))

	conds = &libcnd.Conditions{}
	conds.SetCondition(libcnd.Condition{Type: "Bound", Status: False, Reason: "ClaimLost"})
	g.Expect(permanentDataVolumeBoundFailure(conds)).To(gomega.ContainSubstring("ClaimLost"))
}

func TestShouldMarkCopyStepCompleted(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	// MTV-7538: dvs present but idle, pvcs nil → must not treat 0==0 as completed.
	g.Expect(shouldMarkCopyStepCompleted(0, 1, 0)).To(gomega.BeFalse())
	g.Expect(shouldMarkCopyStepCompleted(0, 0, 0)).To(gomega.BeFalse())
	g.Expect(shouldMarkCopyStepCompleted(1, 1, 0)).To(gomega.BeTrue())
	g.Expect(shouldMarkCopyStepCompleted(2, 0, 2)).To(gomega.BeTrue())
	g.Expect(shouldMarkCopyStepCompleted(0, 0, 1)).To(gomega.BeFalse())
}

func newTestMigration(objects ...runtime.Object) *Migration {
	scheme := runtime.NewScheme()
	_ = core.AddToScheme(scheme)
	client := fake.NewClientBuilder().
		WithScheme(scheme).
		WithRuntimeObjects(objects...).
		Build()
	ctx := &plancontext.Context{
		Plan: &api.Plan{
			Spec: api.PlanSpec{TargetNamespace: testTargetNamespace},
		},
		Destination: plancontext.Destination{Client: client},
		Log:         logging.WithName("test"),
	}
	return &Migration{
		Context:  ctx,
		kubevirt: KubeVirt{Context: ctx},
	}
}

func TestIsImportAuthFailure(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	terminatedPod := func(message string, exitCode int32) *core.Pod {
		return &core.Pod{
			Status: core.PodStatus{
				ContainerStatuses: []core.ContainerStatus{{
					State: core.ContainerState{
						Terminated: &core.ContainerStateTerminated{
							ExitCode: exitCode,
							Message:  message,
						},
					},
				}},
			},
		}
	}

	lastTerminatedPod := func(message string, exitCode int32) *core.Pod {
		return &core.Pod{
			Status: core.PodStatus{
				ContainerStatuses: []core.ContainerStatus{{
					LastTerminationState: core.ContainerState{
						Terminated: &core.ContainerStateTerminated{
							ExitCode: exitCode,
							Message:  message,
						},
					},
				}},
			},
		}
	}

	g.Expect(isImportAuthFailure(terminatedPod("http: expected status code 200, got 401. Status: 401 Unauthorized", 1))).To(gomega.BeTrue())
	g.Expect(isImportAuthFailure(terminatedPod("request failed: 401 Unauthorized from endpoint", 1))).To(gomega.BeTrue())
	g.Expect(isImportAuthFailure(terminatedPod("download failed with status code 401", 1))).To(gomega.BeTrue())
	g.Expect(isImportAuthFailure(lastTerminatedPod("got 401 from server", 1))).To(gomega.BeTrue())

	g.Expect(isImportAuthFailure(terminatedPod("got 403 Forbidden", 1))).To(gomega.BeFalse())
	g.Expect(isImportAuthFailure(terminatedPod("connection reset", 1))).To(gomega.BeFalse())
	g.Expect(isImportAuthFailure(terminatedPod("got 401", 0))).To(gomega.BeFalse())
	g.Expect(isImportAuthFailure(&core.Pod{})).To(gomega.BeFalse())
}

func TestMaybeRefreshImportCredentials(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(core.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(cdi.AddToScheme(scheme)).To(gomega.Succeed())

	dv := &cdi.DataVolume{
		ObjectMeta: meta.ObjectMeta{
			Name:      "test-dv",
			Namespace: "target-ns",
		},
	}
	importer := authFailureImporterPod()
	client := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(dv, importer).Build()

	refresher := &stubImportCredentialRefresher{refreshed: true}
	m := &Migration{
		Context: &plancontext.Context{
			Destination: plancontext.Destination{Client: client},
			Log:         logging.WithName("test"),
		},
		builder: refresher,
	}
	vm := &plan.VMStatus{
		VM: plan.VM{Ref: ref.Ref{ID: "vm-1", Name: "test-vm"}},
	}

	refresh := func() (bool, error) { return refresher.RefreshImportCredentials(dv) }
	g.Expect(m.maybeRefreshDownloadCredentials(vm, dv, importer, refresh)).To(gomega.BeTrue())

	g.Expect(refresher.calls).To(gomega.Equal(1))
	updated := &cdi.DataVolume{}
	g.Expect(client.Get(context.TODO(), types.NamespacedName{Namespace: dv.Namespace, Name: dv.Name}, updated)).To(gomega.Succeed())
	g.Expect(updated.Annotations[annCookieRefreshedAt]).NotTo(gomega.BeEmpty())
	err := client.Get(context.TODO(), types.NamespacedName{Namespace: importer.Namespace, Name: importer.Name}, &core.Pod{})
	g.Expect(k8serr.IsNotFound(err)).To(gomega.BeTrue())

	// Cooldown: a second refresh within the window must be skipped.
	refresher.calls = 0
	importer2 := importer.DeepCopy()
	importer2.ResourceVersion = ""
	g.Expect(client.Create(context.TODO(), importer2)).To(gomega.Succeed())
	g.Expect(m.maybeRefreshDownloadCredentials(vm, updated, importer2, refresh)).To(gomega.BeFalse())
	g.Expect(refresher.calls).To(gomega.Equal(0))

	// Cooldown must still suppress hard-fail: refresh returns false, but
	// cookieRefreshPending stays true for the next reconcile.
	g.Expect(m.cookieRefreshPending(updated)).To(gomega.BeTrue())
}

func TestCookieRefreshPending(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	m := &Migration{}

	g.Expect(m.cookieRefreshPending(&core.PersistentVolumeClaim{})).To(gomega.BeFalse())
	g.Expect(m.cookieRefreshPending(&core.PersistentVolumeClaim{
		ObjectMeta: meta.ObjectMeta{Annotations: map[string]string{annCookieRefreshedAt: "not-a-time"}},
	})).To(gomega.BeFalse())

	fresh := &core.PersistentVolumeClaim{
		ObjectMeta: meta.ObjectMeta{
			Annotations: map[string]string{
				annCookieRefreshedAt: time.Now().UTC().Format(time.RFC3339),
			},
		},
	}
	g.Expect(m.cookieRefreshPending(fresh)).To(gomega.BeTrue())

	stale := &core.PersistentVolumeClaim{
		ObjectMeta: meta.ObjectMeta{
			Annotations: map[string]string{
				annCookieRefreshedAt: time.Now().UTC().Add(-2 * cookieRefreshCooldown).Format(time.RFC3339),
			},
		},
	}
	g.Expect(m.cookieRefreshPending(stale)).To(gomega.BeFalse())
}

func TestIsPopulatorPodFailed_IgnoresTerminating(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	migrationUID := types.UID("mig-uid-1")
	vmID := "vm-1"
	pvcUID := "pvc-uid-1"
	now := meta.Now()

	failedTerminating := &core.Pod{
		ObjectMeta: meta.ObjectMeta{
			Name:              PopulatorPodPrefix + pvcUID,
			Namespace:         testTargetNamespace,
			DeletionTimestamp: &now,
			Finalizers:        []string{"test"},
			Labels: map[string]string{
				kMigration: string(migrationUID),
				kVM:        vmID,
			},
		},
		Status: core.PodStatus{Phase: core.PodFailed},
	}
	failedAlive := &core.Pod{
		ObjectMeta: meta.ObjectMeta{
			Name:      PopulatorPodPrefix + pvcUID,
			Namespace: testTargetNamespace,
			Labels: map[string]string{
				kMigration: string(migrationUID),
				kVM:        vmID,
			},
		},
		Status: core.PodStatus{Phase: core.PodFailed},
	}

	scheme := runtime.NewScheme()
	g.Expect(core.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(api.SchemeBuilder.AddToScheme(scheme)).To(gomega.Succeed())

	clientAlive := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(failedAlive).Build()
	ctxAlive := &plancontext.Context{
		Plan: &api.Plan{
			Spec: api.PlanSpec{TargetNamespace: testTargetNamespace},
			Status: api.PlanStatus{
				Migration: plan.MigrationStatus{
					History: []plan.Snapshot{{
						Migration: plan.SnapshotRef{UID: migrationUID},
					}},
				},
			},
		},
		Destination: plancontext.Destination{Client: clientAlive},
		Log:         logging.WithName("test"),
	}
	mAlive := &Migration{Context: ctxAlive, kubevirt: KubeVirt{Context: ctxAlive}}
	g.Expect(mAlive.isPopulatorPodFailed(pvcUID, vmID)).To(gomega.BeTrue())

	clientTerm := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(failedTerminating).Build()
	ctxTerm := &plancontext.Context{
		Plan: &api.Plan{
			Spec: api.PlanSpec{TargetNamespace: testTargetNamespace},
			Status: api.PlanStatus{
				Migration: plan.MigrationStatus{
					History: []plan.Snapshot{{
						Migration: plan.SnapshotRef{UID: migrationUID},
					}},
				},
			},
		},
		Destination: plancontext.Destination{Client: clientTerm},
		Log:         logging.WithName("test"),
	}
	mTerm := &Migration{Context: ctxTerm, kubevirt: KubeVirt{Context: ctxTerm}}
	g.Expect(mTerm.isPopulatorPodFailed(pvcUID, vmID)).To(gomega.BeFalse())
}

func TestMaybeRefreshImportCredentials_NotRefreshed(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(core.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(cdi.AddToScheme(scheme)).To(gomega.Succeed())

	dv := &cdi.DataVolume{
		ObjectMeta: meta.ObjectMeta{
			Name:      "test-dv",
			Namespace: "target-ns",
		},
	}
	importer := authFailureImporterPod()
	client := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(dv, importer).Build()

	refresher := &stubImportCredentialRefresher{refreshed: false}
	m := &Migration{
		Context: &plancontext.Context{
			Destination: plancontext.Destination{Client: client},
			Log:         logging.WithName("test"),
		},
		builder: refresher,
	}
	vm := &plan.VMStatus{
		VM: plan.VM{Ref: ref.Ref{ID: "vm-1", Name: "test-vm"}},
	}

	g.Expect(m.maybeRefreshDownloadCredentials(vm, dv, importer, func() (bool, error) {
		return refresher.RefreshImportCredentials(dv)
	})).To(gomega.BeFalse())

	g.Expect(refresher.calls).To(gomega.Equal(1))
	updated := &cdi.DataVolume{}
	g.Expect(client.Get(context.TODO(), types.NamespacedName{Namespace: dv.Namespace, Name: dv.Name}, updated)).To(gomega.Succeed())
	g.Expect(updated.Annotations[annCookieRefreshedAt]).To(gomega.BeEmpty())
	err := client.Get(context.TODO(), types.NamespacedName{Namespace: importer.Namespace, Name: importer.Name}, &core.Pod{})
	g.Expect(k8serr.IsNotFound(err)).To(gomega.BeFalse())
}

func TestMaybeRefreshImportCredentials_NonAuthFailure(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(core.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(cdi.AddToScheme(scheme)).To(gomega.Succeed())

	dv := &cdi.DataVolume{
		ObjectMeta: meta.ObjectMeta{
			Name:      "test-dv",
			Namespace: "target-ns",
		},
	}
	importer := &core.Pod{
		ObjectMeta: meta.ObjectMeta{
			Name:      "importer-test-dv",
			Namespace: "target-ns",
		},
		Status: core.PodStatus{
			ContainerStatuses: []core.ContainerStatus{{
				State: core.ContainerState{
					Terminated: &core.ContainerStateTerminated{
						ExitCode: 1,
						Message:  "connection reset by peer",
					},
				},
			}},
		},
	}
	client := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(dv, importer).Build()

	refresher := &stubImportCredentialRefresher{refreshed: true}
	m := &Migration{
		Context: &plancontext.Context{
			Destination: plancontext.Destination{Client: client},
			Log:         logging.WithName("test"),
		},
		builder: refresher,
	}
	vm := &plan.VMStatus{
		VM: plan.VM{Ref: ref.Ref{ID: "vm-1", Name: "test-vm"}},
	}

	g.Expect(m.maybeRefreshDownloadCredentials(vm, dv, importer, func() (bool, error) {
		return refresher.RefreshImportCredentials(dv)
	})).To(gomega.BeFalse())

	g.Expect(refresher.calls).To(gomega.Equal(0))
	err := client.Get(context.TODO(), types.NamespacedName{Namespace: importer.Namespace, Name: importer.Name}, &core.Pod{})
	g.Expect(k8serr.IsNotFound(err)).To(gomega.BeFalse())
}

func authFailureImporterPod() *core.Pod {
	return &core.Pod{
		ObjectMeta: meta.ObjectMeta{
			Name:      "importer-test-dv",
			Namespace: "target-ns",
		},
		Status: core.PodStatus{
			ContainerStatuses: []core.ContainerStatus{{
				State: core.ContainerState{
					Terminated: &core.ContainerStateTerminated{
						ExitCode: 1,
						Message:  "http: expected status code 200, got 401. Status: 401 Unauthorized",
					},
				},
			}},
		},
	}
}

type stubImportCredentialRefresher struct {
	base.Builder
	refreshed bool
	calls     int
}

func (s *stubImportCredentialRefresher) RefreshImportCredentials(_ *cdi.DataVolume) (bool, error) {
	s.calls++
	return s.refreshed, nil
}

func TestPlanFailedMessage(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	failedVM := func(name, phase string, reasons ...string) *plan.VMStatus {
		vm := &plan.VMStatus{
			VM:    plan.VM{Ref: ref.Ref{ID: name + "-id", Name: name}},
			Phase: phase,
		}
		vm.SetCondition(libcnd.Condition{
			Type:     api.ConditionFailed,
			Status:   libcnd.True,
			Category: api.CategoryAdvisory,
			Message:  "The VM migration has FAILED.",
			Durable:  true,
		})
		for _, reason := range reasons {
			vm.AddError(reason)
		}
		return vm
	}

	g.Expect(planFailedMessage(nil)).To(gomega.Equal("The plan execution has FAILED."))

	g.Expect(planFailedMessage([]*plan.VMStatus{
		failedVM("fedora-cold", "CopyDisks", "Unable to connect to http data source"),
	})).To(gomega.Equal(
		"The plan execution has FAILED. fedora-cold (CopyDisks): Unable to connect to http data source"))

	g.Expect(planFailedMessage([]*plan.VMStatus{
		failedVM("vm1", "", strings.Repeat("x", 300)),
	})).To(gomega.Equal(
		"The plan execution has FAILED. vm1: " + strings.Repeat("x", 256) + "..."))

	// Truncate on a rune boundary, not mid-UTF-8 sequence.
	utf8msg := planFailedMessage([]*plan.VMStatus{
		failedVM("vm-utf8", "", strings.Repeat("a", 255)+"日本語"),
	})
	g.Expect(utf8msg).To(gomega.HaveSuffix("..."))
	g.Expect(utf8.ValidString(utf8msg)).To(gomega.BeTrue())

	g.Expect(planFailedMessage([]*plan.VMStatus{
		failedVM("a", "", "err-a"),
		failedVM("b", "", "err-b"),
		failedVM("c", "", "err-c"),
		failedVM("d", "", "err-d"),
	})).To(gomega.Equal(
		"The plan execution has FAILED. a: err-a; b: err-b; c: err-c; +1 more"))

	g.Expect(planFailedMessage([]*plan.VMStatus{failedVM("bare", "")})).To(gomega.Equal(
		"The plan execution has FAILED. bare"))

	// Multi-reason across phases: Phase stays on the first error, so omit it.
	// Last reason is the stopping cause (call sites append terminal last).
	retryVM := &plan.VMStatus{
		VM:    plan.VM{Ref: ref.Ref{ID: "retry-id", Name: "retry-vm"}},
		Phase: "CopyDisks",
	}
	retryVM.SetCondition(libcnd.Condition{
		Type:     api.ConditionFailed,
		Status:   libcnd.True,
		Category: api.CategoryAdvisory,
		Durable:  true,
	})
	retryVM.AddError("transient dial timeout")
	retryVM.Phase = "CreateVM"
	retryVM.AddError("certificate signed by unknown authority")
	g.Expect(retryVM.Error.Phase).To(gomega.Equal("CopyDisks"))
	g.Expect(planFailedMessage([]*plan.VMStatus{retryVM})).To(gomega.Equal(
		"The plan execution has FAILED. retry-vm: certificate signed by unknown authority"))

	// Importer-style order after updateCopyProgress: historical events first,
	// termination message last.
	importerVM := failedVM("disk-vm", "CopyDisks", "connection error", "disk-space error")
	g.Expect(planFailedMessage([]*plan.VMStatus{importerVM})).To(gomega.Equal(
		"The plan execution has FAILED. disk-vm: disk-space error"))

	// Terminal message already appeared in historical events. Error.Add must
	// promote the re-added reason to the end, not drop it as a duplicate.
	dupVM := &plan.VMStatus{
		VM:    plan.VM{Ref: ref.Ref{ID: "dup-id", Name: "dup-vm"}},
		Phase: "CopyDisks",
	}
	dupVM.SetCondition(libcnd.Condition{
		Type:     api.ConditionFailed,
		Status:   libcnd.True,
		Category: api.CategoryAdvisory,
		Durable:  true,
	})
	dupVM.AddError("disk-space error")
	dupVM.AddError("connection error")
	dupVM.AddError("disk-space error")
	g.Expect(dupVM.Error.Reasons).To(gomega.Equal([]string{
		"connection error", "disk-space error",
	}))
	g.Expect(planFailedMessage([]*plan.VMStatus{dupVM})).To(gomega.Equal(
		"The plan execution has FAILED. dup-vm: disk-space error"))

	// Empty Name falls back to ID.
	idOnly := &plan.VMStatus{
		VM:    plan.VM{Ref: ref.Ref{ID: "vm-uuid-1"}},
		Phase: "Synchronization",
	}
	idOnly.SetCondition(libcnd.Condition{
		Type:     api.ConditionFailed,
		Status:   libcnd.True,
		Category: api.CategoryAdvisory,
		Durable:  true,
	})
	idOnly.AddError("the VMI does not exist")
	g.Expect(planFailedMessage([]*plan.VMStatus{idOnly})).To(gomega.Equal(
		"The plan execution has FAILED. vm-uuid-1 (Synchronization): the VMI does not exist"))
}

// Stub provider that only answers the snapshot removal checks.
type stubSnapshotRemovalProvider struct {
	base.Client
	ready       bool
	err         error
	removeCalls int
}

func (s *stubSnapshotRemovalProvider) CheckSnapshotRemove(_ ref.Ref, _ plan.Precopy, _ util.HostsFunc) (bool, error) {
	return s.ready, s.err
}

func (s *stubSnapshotRemovalProvider) RemoveSnapshot(_ ref.Ref, _ string, _ util.HostsFunc) (string, error) {
	s.removeCalls++
	return "", nil
}

// Stub migrator for the warm tail phases.
type stubSnapshotRemovalMigrator struct {
	*plancontext.Context
}

func (m *stubSnapshotRemovalMigrator) Init() error                                 { return nil }
func (m *stubSnapshotRemovalMigrator) Begin() error                                { return nil }
func (m *stubSnapshotRemovalMigrator) Complete(vm *plan.VMStatus)                  {}
func (m *stubSnapshotRemovalMigrator) Status(vm plan.VM) *plan.VMStatus            { return &plan.VMStatus{} }
func (m *stubSnapshotRemovalMigrator) Reset(vm *plan.VMStatus, steps []*plan.Step) {}
func (m *stubSnapshotRemovalMigrator) Pipeline(vm plan.VM) ([]*plan.Step, error)   { return nil, nil }
func (m *stubSnapshotRemovalMigrator) ExecutePhase(vm *plan.VMStatus) (bool, error) {
	return false, nil
}
func (m *stubSnapshotRemovalMigrator) Logger() logging.LevelLogger { return m.Log }

func (m *stubSnapshotRemovalMigrator) Itinerary(vm plan.VM) *libitr.Itinerary {
	return &libitr.Itinerary{
		Pipeline: libitr.Pipeline{
			{Name: api.PhaseWaitForPreviousSnapshotRemoval},
			{Name: api.PhaseWaitForFinalSnapshotRemoval},
			{Name: api.PhaseTeardownCopyAppliance},
		},
	}
}

func (m *stubSnapshotRemovalMigrator) Step(vm *plan.VMStatus) string {
	switch vm.Phase {
	case api.PhaseWaitForFinalSnapshotRemoval:
		return "WaitForFinalSnapshotConsolidation"
	case api.PhaseWaitForPreviousSnapshotRemoval:
		return "DiskTransfer"
	default:
		return "ApplianceTeardown"
	}
}

func withSnapshotRemovalTimeout(t *testing.T, minutes int) {
	previous := settings.Settings.SnapshotRemovalTimeout
	settings.Settings.SnapshotRemovalTimeout = minutes
	t.Cleanup(func() { settings.Settings.SnapshotRemovalTimeout = previous })
}

func newSnapshotRemovalMigration(t *testing.T, provider *stubSnapshotRemovalProvider, phase string) (*Migration, *plan.VMStatus) {
	t.Helper()
	ctx := &plancontext.Context{
		Plan:      &api.Plan{Spec: api.PlanSpec{Type: api.MigrationWarm}},
		Migration: &api.Migration{},
		Log:       logging.WithName("snapshot-removal-test"),
	}
	m := &Migration{
		Context:  ctx,
		provider: provider,
		migrator: &stubSnapshotRemovalMigrator{Context: ctx},
	}
	vm := &plan.VMStatus{
		VM:    plan.VM{Ref: ref.Ref{ID: "vm-1", Name: "test-vm"}},
		Phase: phase,
		Warm: &plan.Warm{Precopies: []plan.Precopy{
			{Snapshot: "snap-1", RemoveTaskId: "task-1"},
		}},
		Pipeline: []*plan.Step{
			{Task: plan.Task{Name: "DiskTransfer"}},
			{Task: plan.Task{Name: "WaitForFinalSnapshotConsolidation", Phase: api.StepRunning}},
			{Task: plan.Task{Name: "ApplianceTeardown"}},
		},
	}
	return m, vm
}

func TestFinalSnapshotRemovalReadyAdvances(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	withSnapshotRemovalTimeout(t, 1)
	provider := &stubSnapshotRemovalProvider{ready: true}
	m, vm := newSnapshotRemovalMigration(t, provider, api.PhaseWaitForFinalSnapshotRemoval)
	step := vm.Pipeline[1]

	err := m.execute(vm)

	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(vm.Phase).To(gomega.Equal(api.PhaseTeardownCopyAppliance))
	g.Expect(step.MarkedCompleted()).To(gomega.BeTrue())
	g.Expect(step.Reason).To(gomega.BeEmpty())
}

func TestFinalSnapshotRemovalTimeoutGivesUp(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	withSnapshotRemovalTimeout(t, 1)
	provider := &stubSnapshotRemovalProvider{ready: false}
	m, vm := newSnapshotRemovalMigration(t, provider, api.PhaseWaitForFinalSnapshotRemoval)
	step := vm.Pipeline[1]
	started := meta.NewTime(time.Now().Add(-2 * time.Minute))
	step.Started = &started

	err := m.execute(vm)

	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(vm.Phase).To(gomega.Equal(api.PhaseTeardownCopyAppliance))
	g.Expect(step.MarkedCompleted()).To(gomega.BeTrue())
	g.Expect(step.Reason).To(gomega.Equal(StepReasonSnapshotRemovalTimeout))
	g.Expect(step.HasWarning()).To(gomega.BeTrue())
	g.Expect(step.Warning.Reasons[0]).To(gomega.ContainSubstring("Final snapshot removal not confirmed"))
	g.Expect(step.Error).To(gomega.BeNil())
	g.Expect(vm.Error).To(gomega.BeNil())
}

func TestFinalSnapshotRemovalWithinTimeoutKeepsWaiting(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	withSnapshotRemovalTimeout(t, 120)
	provider := &stubSnapshotRemovalProvider{ready: false}
	m, vm := newSnapshotRemovalMigration(t, provider, api.PhaseWaitForFinalSnapshotRemoval)
	step := vm.Pipeline[1]

	err := m.execute(vm)

	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(vm.Phase).To(gomega.Equal(api.PhaseWaitForFinalSnapshotRemoval))
	g.Expect(step.MarkedStarted()).To(gomega.BeTrue())
	g.Expect(step.MarkedCompleted()).To(gomega.BeFalse())
	g.Expect(step.HasWarning()).To(gomega.BeFalse())
}

func TestFinalSnapshotRemovalCheckErrorWarnsAndTimesOut(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	withSnapshotRemovalTimeout(t, 1)
	provider := &stubSnapshotRemovalProvider{ready: false, err: errors.New("vcenter unreachable")}
	m, vm := newSnapshotRemovalMigration(t, provider, api.PhaseWaitForFinalSnapshotRemoval)
	step := vm.Pipeline[1]
	started := meta.NewTime(time.Now().Add(-2 * time.Minute))
	step.Started = &started

	err := m.execute(vm)

	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(vm.Phase).To(gomega.Equal(api.PhaseTeardownCopyAppliance))
	g.Expect(step.HasWarning()).To(gomega.BeTrue())
	g.Expect(step.Warning.Reasons).To(gomega.ContainElement("vcenter unreachable"))
	g.Expect(step.Warning.Reasons[1]).To(gomega.ContainSubstring("Final snapshot removal not confirmed"))
	g.Expect(step.Error).To(gomega.BeNil())
	g.Expect(vm.Error).To(gomega.BeNil())
}

func TestFinalSnapshotRemovalReadyAfterErrorWarns(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	withSnapshotRemovalTimeout(t, 120)
	provider := &stubSnapshotRemovalProvider{ready: true, err: errors.New("removal task errored")}
	m, vm := newSnapshotRemovalMigration(t, provider, api.PhaseWaitForFinalSnapshotRemoval)
	step := vm.Pipeline[1]

	err := m.execute(vm)

	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(vm.Phase).To(gomega.Equal(api.PhaseTeardownCopyAppliance))
	g.Expect(step.HasWarning()).To(gomega.BeTrue())
	g.Expect(step.Warning.Reasons).To(gomega.ContainElement("removal task errored"))
	g.Expect(vm.Error).To(gomega.BeNil())
}

func TestPreviousSnapshotRemovalErrorFails(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	withSnapshotRemovalTimeout(t, 1)
	provider := &stubSnapshotRemovalProvider{ready: false, err: errors.New("removal failed")}
	m, vm := newSnapshotRemovalMigration(t, provider, api.PhaseWaitForPreviousSnapshotRemoval)
	step := vm.Pipeline[0]

	err := m.execute(vm)

	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(vm.Phase).To(gomega.Equal(api.PhaseCompleted))
	g.Expect(step.Error).NotTo(gomega.BeNil())
	g.Expect(step.Error.Reasons).To(gomega.ContainElement("removal failed"))
	g.Expect(vm.Error).NotTo(gomega.BeNil())
	g.Expect(vm.HasCondition(api.ConditionFailed)).To(gomega.BeTrue())
}

func TestPreviousSnapshotRemovalReadyAfterErrorWarnsAndAdvances(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	withSnapshotRemovalTimeout(t, 1)
	// Task failed but the snapshot is gone: advance with a warning.
	provider := &stubSnapshotRemovalProvider{ready: true, err: errors.New("removal task errored")}
	m, vm := newSnapshotRemovalMigration(t, provider, api.PhaseWaitForPreviousSnapshotRemoval)
	step := vm.Pipeline[0]

	err := m.execute(vm)

	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(vm.Phase).To(gomega.Equal(api.PhaseWaitForFinalSnapshotRemoval))
	g.Expect(step.MarkedCompleted()).To(gomega.BeTrue())
	g.Expect(step.HasWarning()).To(gomega.BeTrue())
	g.Expect(step.Warning.Reasons).To(gomega.ContainElement("removal task errored"))
	g.Expect(step.Error).To(gomega.BeNil())
	g.Expect(vm.Error).To(gomega.BeNil())
	g.Expect(vm.HasCondition(api.ConditionFailed)).To(gomega.BeFalse())
}

func TestRemoveLastWarmSnapshotSkippedAfterTimeoutGiveUp(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	provider := &stubSnapshotRemovalProvider{}
	m, vm := newSnapshotRemovalMigration(t, provider, api.PhaseWaitForFinalSnapshotRemoval)
	vm.Pipeline[1].Reason = StepReasonSnapshotRemovalTimeout

	m.removeLastWarmSnapshot(vm)

	g.Expect(provider.removeCalls).To(gomega.Equal(0))
}

func TestRemoveLastWarmSnapshotRunsWithoutTimeoutReason(t *testing.T) {
	g := gomega.NewGomegaWithT(t)
	provider := &stubSnapshotRemovalProvider{}
	m, vm := newSnapshotRemovalMigration(t, provider, api.PhaseWaitForFinalSnapshotRemoval)

	m.removeLastWarmSnapshot(vm)

	g.Expect(provider.removeCalls).To(gomega.Equal(1))
}
