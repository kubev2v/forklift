package conversion

import (
	"strings"
	"testing"

	convctx "github.com/kubev2v/forklift/pkg/controller/conversion/context"
	"github.com/kubev2v/forklift/pkg/settings"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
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

func TestValidateExtraInitContainersRejectsStopSignal(t *testing.T) {
	sigterm := core.Signal("SIGTERM")
	containers := []core.Container{{
		Name:      "extra-init",
		Lifecycle: &core.Lifecycle{StopSignal: &sigterm},
	}}
	if err := validateExtraInitContainers(containers); err == nil {
		t.Fatal("expected error for lifecycle.stopSignal in extra init container")
	}
	if err := validateExtraInitContainers(nil); err != nil {
		t.Fatalf("unexpected error for nil containers: %v", err)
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

// setDeepInspectionContainerSettings provisions the container sizing settings
// GetDeepInspectionPodSpec reads from the global settings when building pods.
func setDeepInspectionContainerSettings(t *testing.T) {
	t.Helper()
	settings.Settings.DeepInspectionContainerRequestsCpu = "100m"
	settings.Settings.DeepInspectionContainerRequestsMemory = "512Mi"
	settings.Settings.DeepInspectionContainerLimitsCpu = "2000m"
	settings.Settings.DeepInspectionContainerLimitsMemory = "4Gi"
}

func buildDeepInspectionPod(t *testing.T, cfg convctx.PodConfig) (*core.Pod, error) {
	t.Helper()
	setDeepInspectionContainerSettings(t)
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

func TestGetDeepInspectionPodSpecUsesConfiguredResources(t *testing.T) {
	settings.Settings.DeepInspectionContainerRequestsCpu = "250m"
	settings.Settings.DeepInspectionContainerRequestsMemory = "1Gi"
	settings.Settings.DeepInspectionContainerLimitsCpu = "3000m"
	settings.Settings.DeepInspectionContainerLimitsMemory = "6Gi"

	pod, err := (&Builder{Config: convctx.PodConfig{
		Image:     "deep-inspection:latest",
		VDDKImage: "registry.example/vddk:latest",
	}}).GetDeepInspectionPodSpec(nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("GetDeepInspectionPodSpec() error = %v", err)
	}

	res := pod.Spec.Containers[0].Resources
	if got := res.Requests[core.ResourceCPU]; !got.Equal(resource.MustParse("250m")) {
		t.Fatalf("requests cpu = %v, want 250m", got)
	}
	if got := res.Requests[core.ResourceMemory]; !got.Equal(resource.MustParse("1Gi")) {
		t.Fatalf("requests memory = %v, want 1Gi", got)
	}
	if got := res.Limits[core.ResourceCPU]; !got.Equal(resource.MustParse("3000m")) {
		t.Fatalf("limits cpu = %v, want 3000m", got)
	}
	if got := res.Limits[core.ResourceMemory]; !got.Equal(resource.MustParse("6Gi")) {
		t.Fatalf("limits memory = %v, want 6Gi", got)
	}
}
