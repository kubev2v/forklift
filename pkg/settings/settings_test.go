package settings

import (
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
)

// restoreSettings saves the global VDDK/go-nfc/copy-appliance settings and
// restores them when the test finishes.
func restoreSettings(t *testing.T) {
	t.Helper()
	restoredVddk := Settings.VddkImage
	restoredGoNfc := Settings.GoNFCImage
	restoredCopyAppliance := Settings.Features.CopyAppliance
	t.Cleanup(func() {
		Settings.VddkImage = restoredVddk
		Settings.GoNFCImage = restoredGoNfc
		Settings.Features.CopyAppliance = restoredCopyAppliance
	})
	Settings.VddkImage = ""
	Settings.GoNFCImage = ""
	Settings.Features.CopyAppliance = false
}

func TestGetVDDKImageProviderSettingPreferred(t *testing.T) {
	restoreSettings(t)
	Settings.VddkImage = "registry.example/vddk-global:latest"

	image := GetVDDKImage(map[string]string{api.VDDK: "registry.example/vddk-provider:latest"})
	if image != "registry.example/vddk-provider:latest" {
		t.Errorf("GetVDDKImage() = %q, want the provider setting", image)
	}
}

func TestGetVDDKImageGlobalFallback(t *testing.T) {
	restoreSettings(t)
	Settings.VddkImage = "registry.example/vddk-global:latest"

	image := GetVDDKImage(map[string]string{})
	if image != "registry.example/vddk-global:latest" {
		t.Errorf("GetVDDKImage() = %q, want the global VDDK image", image)
	}
}

func TestGetVDDKImageGoNfcNotIncluded(t *testing.T) {
	restoreSettings(t)
	Settings.GoNFCImage = "registry.example/go-nfc:latest"

	image := GetVDDKImage(map[string]string{})
	if image != "" {
		t.Errorf("GetVDDKImage() = %q, want empty: the go-nfc image must not leak into the VDDK-only resolution", image)
	}
}

// streamingPlan builds a plan referencing a provider with the given settings.
func streamingPlan(providerSettings map[string]string) *api.Plan {
	vsphere := api.VSphere
	return &api.Plan{
		Referenced: api.Referenced{
			Provider: struct{ Source, Destination *api.Provider }{
				Source: &api.Provider{Spec: api.ProviderSpec{Type: &vsphere, Settings: providerSettings}},
			},
		},
	}
}

func TestGetStreamingImageVddkPreferred(t *testing.T) {
	restoreSettings(t)
	Settings.VddkImage = "registry.example/vddk-global:latest"
	Settings.GoNFCImage = "registry.example/go-nfc:latest"

	image := GetStreamingImage(map[string]string{}, streamingPlan(nil))
	if image != "registry.example/vddk-global:latest" {
		t.Errorf("GetStreamingImage() = %q, want the VDDK image preferred over go-nfc", image)
	}
}

func TestGetStreamingImageGoNfcFallback(t *testing.T) {
	restoreSettings(t)
	Settings.GoNFCImage = "registry.example/go-nfc:latest"

	image := GetStreamingImage(map[string]string{}, streamingPlan(nil))
	if image != "registry.example/go-nfc:latest" {
		t.Errorf("GetStreamingImage() = %q, want the go-nfc image", image)
	}
}

func TestGetStreamingImageNoneConfigured(t *testing.T) {
	restoreSettings(t)

	image := GetStreamingImage(map[string]string{}, streamingPlan(nil))
	if image != "" {
		t.Errorf("GetStreamingImage() = %q, want empty when nothing is configured", image)
	}
}

func TestGetStreamingImageVddkWinsOverCopyAppliance(t *testing.T) {
	restoreSettings(t)
	Settings.Features.CopyAppliance = true
	providerSettings := map[string]string{api.VDDK: "registry.example/vddk-provider:latest"}

	if Settings.EnabledForPlan(streamingPlan(providerSettings)) {
		t.Fatal("expected the copy appliance to be disabled when a VDDK image is configured")
	}

	image := GetStreamingImage(providerSettings, streamingPlan(providerSettings))
	if image != "registry.example/vddk-provider:latest" {
		t.Errorf("GetStreamingImage() = %q, want the VDDK image to win over the copy appliance", image)
	}
}

func TestGetStreamingImageCopyApplianceWinsOverGoNfc(t *testing.T) {
	restoreSettings(t)
	Settings.Features.CopyAppliance = true
	Settings.GoNFCImage = "registry.example/go-nfc:latest"

	p := streamingPlan(nil)
	if !Settings.EnabledForPlan(p) {
		t.Fatal("expected the copy appliance to stay enabled when only the go-nfc image is configured")
	}

	image := GetStreamingImage(nil, p)
	if image != "" {
		t.Errorf("GetStreamingImage() = %q, want empty: the copy appliance must stream, not the go-nfc fallback", image)
	}
}
