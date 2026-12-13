package conversion

import (
	"strings"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	convctx "github.com/kubev2v/forklift/pkg/controller/conversion/context"
	"github.com/kubev2v/forklift/pkg/settings"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestBuildVirtV2vConversionPodUsesTerminationLogFallback(t *testing.T) {
	pod := &core.Pod{
		ObjectMeta: meta.ObjectMeta{Labels: map[string]string{}},
		Spec: core.PodSpec{
			Containers: []core.Container{{}},
		},
	}

	if err := (&Builder{}).BuildVirtV2vConversionPod(pod, nil, nil); err != nil {
		t.Fatalf("BuildVirtV2vConversionPod() error = %v", err)
	}
	if got := pod.Spec.Containers[0].TerminationMessagePolicy; got != core.TerminationMessageFallbackToLogsOnError {
		t.Fatalf("termination message policy = %q, want %q", got, core.TerminationMessageFallbackToLogsOnError)
	}
}

// setVirtV2vContainerSettings provisions the container sizing settings
// GetVirtV2vPodSpec reads from the global settings when building pods.
func setVirtV2vContainerSettings(t *testing.T) {
	t.Helper()
	settings.Settings.VirtV2vContainerRequestsCpu = "1000m"
	settings.Settings.VirtV2vContainerRequestsMemory = "1Gi"
	settings.Settings.VirtV2vContainerLimitsCpu = "4000m"
	settings.Settings.VirtV2vContainerLimitsMemory = "8Gi"
}

func v2vSecret() *core.Secret {
	return &core.Secret{ObjectMeta: meta.ObjectMeta{Name: "v2v-secret"}}
}

func findInitContainer(pod *core.Pod, name string) *core.Container {
	for i := range pod.Spec.InitContainers {
		if pod.Spec.InitContainers[i].Name == name {
			return &pod.Spec.InitContainers[i]
		}
	}
	return nil
}

func findContainerMount(mounts []core.VolumeMount, path string) *core.VolumeMount {
	for i := range mounts {
		if mounts[i].MountPath == path {
			return &mounts[i]
		}
	}
	return nil
}

func buildVirtV2vPod(t *testing.T, cfg convctx.PodConfig) *core.Pod {
	t.Helper()
	setVirtV2vContainerSettings(t)
	pod, _, err := (&Builder{Config: cfg}).GetVirtV2vPodSpec(nil, nil, nil, nil, v2vSecret(), false)
	if err != nil {
		t.Fatalf("GetVirtV2vPodSpec() error = %v", err)
	}
	return pod
}

func TestGetVirtV2vPodSpecVddkSidecar(t *testing.T) {
	pod := buildVirtV2vPod(t, convctx.PodConfig{
		VDDKImage: "registry.example/vddk:latest",
	})

	if c := findInitContainer(pod, "vddk-side-car"); c == nil {
		t.Fatal("vddk-side-car init container missing")
	} else if c.Image != "registry.example/vddk:latest" {
		t.Fatalf("vddk-side-car image = %q", c.Image)
	}
	if m := findContainerMount(pod.Spec.Containers[0].VolumeMounts, nbdkitNfcPluginMountPath); m == nil {
		t.Fatalf("nbdkit nfc plugin overlay mount missing")
	} else if m.SubPath != nbdkitNfcPluginSubPath || m.Name != convctx.VddkVolumeName {
		t.Fatalf("unexpected plugin overlay mount: %+v", *m)
	}
}

func TestGetVirtV2vPodSpecGoNfcImageThroughVddkImageSetting(t *testing.T) {
	// The go-nfc image resolves through the vddkImage setting chain
	// (settings.GetVDDKImage falls back to GO_NFC_IMAGE), so the pod sees it
	// in PodConfig.VDDKImage and runs the single vddk-side-car with it.
	pod := buildVirtV2vPod(t, convctx.PodConfig{
		VDDKImage: "registry.example/go-nfc:latest",
	})

	if c := findInitContainer(pod, "vddk-side-car"); c == nil {
		t.Fatal("vddk-side-car init container missing")
	} else if c.Image != "registry.example/go-nfc:latest" {
		t.Fatalf("vddk-side-car image = %q", c.Image)
	} else if findContainerMount(c.VolumeMounts, "/opt") == nil {
		t.Fatal("the sidecar must expose its payload through /opt of the scratch volume")
	}
	if findContainerMount(pod.Spec.Containers[0].VolumeMounts, nbdkitNfcPluginMountPath) == nil {
		t.Fatal("nbdkit nfc plugin overlay mount missing")
	}
}

func TestGetVirtV2vPodSpecNoSidecarFallsBackToHttpsLegacy(t *testing.T) {
	// With neither VDDK nor go-nfc configured, no sidecar is added: the pod
	// streams source disks over the legacy libvirt https transport.
	pod := buildVirtV2vPod(t, convctx.PodConfig{})

	if len(pod.Spec.InitContainers) != 0 {
		t.Fatalf("expected no init containers, got %d", len(pod.Spec.InitContainers))
	}
	if findContainerMount(pod.Spec.Containers[0].VolumeMounts, nbdkitNfcPluginMountPath) != nil {
		t.Fatal("plugin overlay mount must not be present without a streaming image")
	}
}

func buildDeepInspectionPod(t *testing.T, cfg convctx.PodConfig) (*core.Pod, error) {
	t.Helper()
	return (&Builder{Config: cfg}).GetDeepInspectionPodSpec(nil, nil, nil, nil)
}

func TestGetDeepInspectionPodSpecRequiresStreamingImage(t *testing.T) {
	_, err := buildDeepInspectionPod(t, convctx.PodConfig{Image: "deep-inspection:latest"})
	if err == nil {
		t.Fatal("expected an error when neither VDDK nor go-nfc images are set")
	}
	if want := "GO_NFC_IMAGE"; !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q must mention %q", err.Error(), want)
	}
}

func TestGetDeepInspectionPodSpecGoNfcImageThroughVddkImageSetting(t *testing.T) {
	// The go-nfc image reaches the pod through the vddkImage setting chain
	// and runs as the single vddk-side-car init container.
	pod, err := buildDeepInspectionPod(t, convctx.PodConfig{
		Image:     "deep-inspection:latest",
		VDDKImage: "registry.example/go-nfc:latest",
	})
	if err != nil {
		t.Fatalf("GetDeepInspectionPodSpec() error = %v", err)
	}

	c := findInitContainer(pod, "vddk-side-car")
	if c == nil {
		t.Fatal("vddk-side-car init container missing")
	}
	if c.Image != "registry.example/go-nfc:latest" {
		t.Fatalf("vddk-side-car image = %q", c.Image)
	}
	if findContainerMount(pod.Spec.Containers[0].VolumeMounts, "/opt") == nil {
		t.Fatal("deep inspection container must read the sidecar payload from /opt")
	}
}

func TestGetDeepInspectionPodSpecVddkSidecar(t *testing.T) {
	pod, err := buildDeepInspectionPod(t, convctx.PodConfig{
		Image:     "deep-inspection:latest",
		VDDKImage: "registry.example/vddk:latest",
	})
	if err != nil {
		t.Fatalf("GetDeepInspectionPodSpec() error = %v", err)
	}

	if c := findInitContainer(pod, "vddk-side-car"); c == nil {
		t.Fatal("vddk-side-car init container missing")
	} else if c.Image != "registry.example/vddk:latest" {
		t.Fatalf("vddk-side-car image = %q", c.Image)
	}
}

func setDeepInspectionImage(t *testing.T, image, imageXFS string) {
	t.Helper()
	prevImage, prevXFS := settings.Settings.DeepInspectionImage, settings.Settings.DeepInspectionImageXFS
	settings.Settings.DeepInspectionImage, settings.Settings.DeepInspectionImageXFS = image, imageXFS
	t.Cleanup(func() {
		settings.Settings.DeepInspectionImage, settings.Settings.DeepInspectionImageXFS = prevImage, prevXFS
	})
}

func TestGetDeepInspectionPodSpecRequiresImage(t *testing.T) {
	setDeepInspectionImage(t, "", "")

	_, err := (&Builder{Config: convctx.PodConfig{TargetNamespace: "target"}}).GetDeepInspectionPodSpec(nil, nil, nil, nil)
	if err == nil {
		t.Fatal("expected error when the deep inspection image is not set")
	}
	if got := err.Error(); !strings.Contains(got, "deep inspection container image is not set") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestGetDeepInspectionPodSpecRequiresVDDKImageForVSphere(t *testing.T) {
	setDeepInspectionImage(t, "example/di:latest", "")

	_, err := (&Builder{Config: convctx.PodConfig{TargetNamespace: "target"}}).GetDeepInspectionPodSpec(nil, nil, nil, nil)
	if err == nil {
		t.Fatal("expected error when the VDDK image is missing for a vSphere source")
	}
	if got := err.Error(); !strings.Contains(got, "disk streaming image is required") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestGetDeepInspectionPodSpecHyperVSourceNeedsNoVDDK(t *testing.T) {
	setDeepInspectionImage(t, "example/di:latest", "")

	pod, err := (&Builder{Config: convctx.PodConfig{
		TargetNamespace: "target",
		Environment:     []core.EnvVar{{Name: "V2V_SOURCE", Value: "hyperv"}},
	}}).GetDeepInspectionPodSpec(nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, v := range pod.Spec.Volumes {
		if v.Name == convctx.VddkVolumeName {
			t.Errorf("Hyper-V pod must not carry a vddk volume")
		}
	}
	if len(pod.Spec.InitContainers) != 0 {
		t.Errorf("Hyper-V pod must not carry the vddk init sidecar")
	}
}

func TestGetDeepInspectionPodSpecNbdSourceNeedsNoVDDK(t *testing.T) {
	setDeepInspectionImage(t, "example/di:latest", "")

	pod, err := (&Builder{Config: convctx.PodConfig{
		TargetNamespace: "target",
		Environment:     []core.EnvVar{{Name: "V2V_nbdDisks", Value: "nbd://nbdlib.example.com"}},
	}}).GetDeepInspectionPodSpec(nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, v := range pod.Spec.Volumes {
		if v.Name == convctx.VddkVolumeName {
			t.Errorf("NBD pod must not carry a vddk volume")
		}
	}
}

func TestGetDeepInspectionPodSpecAddsVDDKSidecar(t *testing.T) {
	setDeepInspectionImage(t, "example/di:latest", "")

	pod, err := (&Builder{Config: convctx.PodConfig{
		TargetNamespace: "target",
		VDDKImage:       "example/vddk:latest",
	}}).GetDeepInspectionPodSpec(nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var vddkVol *core.Volume
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == convctx.VddkVolumeName {
			vddkVol = &pod.Spec.Volumes[i]
		}
	}
	if vddkVol == nil {
		t.Fatal("expected a vddk volume")
	}
	if vddkVol.EmptyDir == nil {
		t.Errorf("expected an emptyDir vddk volume, got %+v", vddkVol.VolumeSource)
	}
	foundSidecar := false
	for _, c := range pod.Spec.InitContainers {
		if c.Name == "vddk-side-car" {
			foundSidecar = true
			if c.Image != "example/vddk:latest" {
				t.Errorf("sidecar image = %q", c.Image)
			}
			for _, m := range c.VolumeMounts {
				if m.MountPath != "/opt" {
					t.Errorf("sidecar mount path = %q, want /opt", m.MountPath)
				}
			}
		}
	}
	if !foundSidecar {
		t.Errorf("expected a vddk-side-car init container")
	}
}

func TestGetDeepInspectionPodSpecRespectsProvidedVDDKVolume(t *testing.T) {
	setDeepInspectionImage(t, "example/di:latest", "")

	volumes := []core.Volume{
		{Name: convctx.VddkVolumeName, VolumeSource: core.VolumeSource{EmptyDir: &core.EmptyDirVolumeSource{}}},
	}
	pod, err := (&Builder{Config: convctx.PodConfig{
		TargetNamespace: "target",
		VDDKImage:       "example/vddk:latest",
	}}).GetDeepInspectionPodSpec(volumes, nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	count := 0
	for _, v := range pod.Spec.Volumes {
		if v.Name == convctx.VddkVolumeName {
			count++
		}
	}
	if count != 1 {
		t.Errorf("expected exactly one vddk volume, got %d", count)
	}
}

func TestGetDeepInspectionPodSpecCopiesTransferNetworkAndPodAnnotations(t *testing.T) {
	setDeepInspectionImage(t, "example/di:latest", "")

	pod, err := (&Builder{Config: convctx.PodConfig{
		TargetNamespace:            "target",
		VDDKImage:                  "example/vddk:latest",
		TransferNetworkAnnotations: map[string]string{"k8s.v1.cni.cncf.io/networks": `[{"name":"test-nad","namespace":"test-ns","gatewayRequest":["192.168.1.1"]}]`},
		PodAnnotations:             map[string]string{"another": "annotation"},
	}}).GetDeepInspectionPodSpec(nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := pod.Annotations["k8s.v1.cni.cncf.io/networks"]; got == "" {
		t.Errorf("expected transfer network annotation on the pod, annotations = %v", pod.Annotations)
	}
	if got := pod.Annotations["another"]; got != "annotation" {
		t.Errorf("expected pod annotation to be copied, annotations = %v", pod.Annotations)
	}
}

func TestBuildDeepInspectionPodEnvironment(t *testing.T) {
	clevis := api.DiskEncryption{Type: api.DiskEncryptionTypeClevis}

	tests := []struct {
		name        string
		vm          *plan.VMStatus
		config      convctx.PodConfig
		wantAbsent  []string
		wantPresent map[string]string
	}{
		{
			name:        "vm id is exported as VM_MOREF",
			vm:          &plan.VMStatus{VM: plan.VM{Ref: ref.Ref{ID: "vm-123"}}},
			wantPresent: map[string]string{"VM_MOREF": "vm-123"},
		},
		{
			name:        "no vm means no VM_MOREF",
			vm:          nil,
			wantPresent: map[string]string{},
			wantAbsent:  []string{"VM_MOREF"},
		},
		{
			name: "snapshot moref wins over config env",
			vm:   &plan.VMStatus{VM: plan.VM{Ref: ref.Ref{ID: "vm-123"}}},
			config: convctx.PodConfig{
				Environment:                 []core.EnvVar{{Name: "SNAPSHOT_MOREF", Value: "snapshot-7"}},
				DeepInspectionSnapshotMoref: "snapshot-9",
			},
			wantPresent: map[string]string{"SNAPSHOT_MOREF": "snapshot-9"},
		},
		{
			name: "clevis disk encryption is exported",
			vm:   &plan.VMStatus{VM: plan.VM{Ref: ref.Ref{ID: "vm-123"}}},
			config: convctx.PodConfig{
				DiskEncryption: &clevis,
			},
			wantPresent: map[string]string{"V2V_NBDE_CLEVIS": "true"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := &Builder{Config: tt.config}
			env := b.BuildDeepInspectionPodEnvironment(tt.vm)
			got := map[string]string{}
			for _, e := range env {
				got[e.Name] = e.Value
			}
			for name, want := range tt.wantPresent {
				if got[name] != want {
					t.Errorf("env[%q] = %q, want %q (env: %v)", name, got[name], want, env)
				}
			}
			for _, name := range tt.wantAbsent {
				if _, found := got[name]; found {
					t.Errorf("env[%q] is present, want absent (env: %v)", name, env)
				}
			}
			if snapshot, ok := got["SNAPSHOT_MOREF"]; ok && tt.config.Environment != nil {
				// Environments that already carry SNAPSHOT_MOREF must not leak it through.
				if snapshot == tt.config.Environment[0].Value {
					t.Errorf("SNAPSHOT_MOREF from Config.Environment leaked into the pod environment")
				}
			}
		})
	}
}

func TestBuildDeepInspectionPodSetsNameAndLabel(t *testing.T) {
	setDeepInspectionImage(t, "example/di:latest", "")

	b := &Builder{Config: convctx.PodConfig{
		GenerateName: "di-",
		VDDKImage:    "example/vddk:latest",
	}}
	vm := &plan.VMStatus{VM: plan.VM{Ref: ref.Ref{ID: "vm-123"}}}
	pod, err := b.BuildDeepInspectionPod(vm, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pod.GenerateName != "di-deep-inspection-" {
		t.Errorf("GenerateName = %q, want %q", pod.GenerateName, "di-deep-inspection-")
	}
	if pod.Labels[convctx.LabelApp] != "deep-inspection" {
		t.Errorf("label %q = %q, want deep-inspection", convctx.LabelApp, pod.Labels[convctx.LabelApp])
	}
	foundVM := false
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == "VM_MOREF" && e.Value == "vm-123" {
			foundVM = true
		}
	}
	if !foundVM {
		t.Errorf("expected VM_MOREF=vm-123 in the deep inspection container env")
	}
}
