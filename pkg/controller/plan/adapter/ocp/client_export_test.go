package ocp

import (
	"strings"
	"testing"

	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	cnv "kubevirt.io/api/core/v1"
	export "kubevirt.io/api/export/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestPreTransferActions_ExportVolumeMismatch(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = cnv.AddToScheme(scheme)
	_ = export.AddToScheme(scheme)

	vm := &cnv.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: "test-ns"},
		Spec: cnv.VirtualMachineSpec{
			Template: &cnv.VirtualMachineInstanceTemplateSpec{
				Spec: cnv.VirtualMachineInstanceSpec{
					Volumes: []cnv.Volume{
						{Name: "disk-0", VolumeSource: cnv.VolumeSource{
							PersistentVolumeClaim: &cnv.PersistentVolumeClaimVolumeSource{
								PersistentVolumeClaimVolumeSource: corev1.PersistentVolumeClaimVolumeSource{ClaimName: "pvc-a"},
							},
						}},
						{Name: "disk-1", VolumeSource: cnv.VolumeSource{
							PersistentVolumeClaim: &cnv.PersistentVolumeClaimVolumeSource{
								PersistentVolumeClaimVolumeSource: corev1.PersistentVolumeClaimVolumeSource{ClaimName: "pvc-b"},
							},
						}},
					},
				},
			},
		},
	}
	vmExport := &export.VirtualMachineExport{
		ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: "test-ns"},
		Status: &export.VirtualMachineExportStatus{
			Phase: export.Ready,
			Links: &export.VirtualMachineExportLinks{
				External: &export.VirtualMachineExportLink{
					Volumes: []export.VirtualMachineExportVolume{{Name: "pvc-a"}},
				},
			},
		},
	}
	client := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(vm, vmExport).Build()
	c := &Client{
		Context: &plancontext.Context{
			Log: logging.WithName("ocp-client-test"),
		},
		sourceClient: client,
	}

	ready, err := c.PreTransferActions(ref.Ref{Name: "test-vm", Namespace: "test-ns"})
	if !ready {
		t.Fatal("expected ready=true when export is Ready (even on mismatch)")
	}
	if err == nil {
		t.Fatal("expected error when export lists fewer volumes than the VM")
	}
	if !strings.Contains(err.Error(), "listed 1 volumes but the VM has 2") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPreTransferActions_SkippedWithDisksErrors(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = cnv.AddToScheme(scheme)
	_ = export.AddToScheme(scheme)

	vm := &cnv.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: "test-ns"},
		Spec: cnv.VirtualMachineSpec{
			Template: &cnv.VirtualMachineInstanceTemplateSpec{
				Spec: cnv.VirtualMachineInstanceSpec{
					Volumes: []cnv.Volume{
						{Name: "disk-0", VolumeSource: cnv.VolumeSource{
							PersistentVolumeClaim: &cnv.PersistentVolumeClaimVolumeSource{
								PersistentVolumeClaimVolumeSource: corev1.PersistentVolumeClaimVolumeSource{ClaimName: "pvc-a"},
							},
						}},
					},
				},
			},
		},
	}
	vmExport := &export.VirtualMachineExport{
		ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: "test-ns"},
		Status: &export.VirtualMachineExportStatus{
			Phase: export.Skipped,
		},
	}
	client := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(vm, vmExport).Build()
	c := &Client{
		Context: &plancontext.Context{
			Log: logging.WithName("ocp-client-test"),
		},
		sourceClient: client,
	}

	ready, err := c.PreTransferActions(ref.Ref{Name: "test-vm", Namespace: "test-ns"})
	if !ready {
		t.Fatal("expected ready=true on Skipped mismatch")
	}
	if err == nil {
		t.Fatal("expected error when export is Skipped but VM has disks")
	}
}
