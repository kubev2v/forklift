package settings

import (
	"fmt"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
)

// Env
const (
	OVAProviderServerImage               = "OVA_PROVIDER_SERVER_IMAGE"
	HyperVProviderServerImage            = "HYPERV_PROVIDER_SERVER_IMAGE"
	ProviderPendingTimeout               = "PROVIDER_PENDING_TIMEOUT_SECONDS"
	VsphereTagFetchConcurrencyEv         = "VSPHERE_TAG_FETCH_CONCURRENCY"
	VspherePostMigrationTagCategoryEv    = "VSPHERE_POST_MIGRATION_TAG_CATEGORY"
	VspherePostMigrationTagNameEv        = "VSPHERE_POST_MIGRATION_TAG_NAME"
	VspherePostMigrationTaggingEnabledEv = "VSPHERE_POST_MIGRATION_TAGGING_ENABLED"
)

// Defaults
const (
	DefaultOVACPULimit      = "1000m"
	DefaultOVACPURequest    = "100m"
	DefaultOVAMemoryLimit   = "1Gi"
	DefaultOVAMemoryRequest = "512Mi"

	DefaultHyperVCPULimit      = "1000m"
	DefaultHyperVCPURequest    = "100m"
	DefaultHyperVMemoryLimit   = "1Gi"
	DefaultHyperVMemoryRequest = "512Mi"

	DefaultProviderPendingTimeoutSeconds      = 120
	DefaultVsphereTagFetchConcurrency         = 10
	DefaultVspherePostMigrationTagCategory    = "Forklift"
	DefaultVspherePostMigrationTagName        = "migrated"
	DefaultVspherePostMigrationTaggingEnabled = true
)

// ProviderPodConfig defines common configuration for provider server pods
type ProviderPodConfig struct {
	ContainerImage string
	Resources      struct {
		CPU struct {
			Request string
			Limit   string
		}
		Memory struct {
			Request string
			Limit   string
		}
	}
}

type Providers struct {
	OVA                           ProviderPodConfig
	HyperV                        ProviderPodConfig
	ProviderPendingTimeoutSeconds int
	VsphereTagFetchConcurrency    int
	PostMigrationTagCategory      string
	PostMigrationTagName          string
	PostMigrationTaggingEnabled   bool
}

func (r *Providers) Load() error {
	// Load OVA settings
	r.OVA.Resources.CPU.Limit = Lookup(OvaContainerLimitsCpu, DefaultOVACPULimit)
	if _, err := resource.ParseQuantity(r.OVA.Resources.CPU.Limit); err != nil {
		return fmt.Errorf("invalid OVA CPU limit %q: %w", r.OVA.Resources.CPU.Limit, err)
	}
	r.OVA.Resources.CPU.Request = Lookup(OvaContainerRequestsCpu, DefaultOVACPURequest)
	if _, err := resource.ParseQuantity(r.OVA.Resources.CPU.Request); err != nil {
		return fmt.Errorf("invalid OVA CPU request %q: %w", r.OVA.Resources.CPU.Request, err)
	}
	r.OVA.Resources.Memory.Limit = Lookup(OvaContainerLimitsMemory, DefaultOVAMemoryLimit)
	if _, err := resource.ParseQuantity(r.OVA.Resources.Memory.Limit); err != nil {
		return fmt.Errorf("invalid OVA memory limit %q: %w", r.OVA.Resources.Memory.Limit, err)
	}
	r.OVA.Resources.Memory.Request = Lookup(OvaContainerRequestsMemory, DefaultOVAMemoryRequest)
	if _, err := resource.ParseQuantity(r.OVA.Resources.Memory.Request); err != nil {
		return fmt.Errorf("invalid OVA memory request %q: %w", r.OVA.Resources.Memory.Request, err)
	}
	r.OVA.ContainerImage = os.Getenv(OVAProviderServerImage)

	// Load HyperV settings
	r.HyperV.Resources.CPU.Limit = Lookup(HyperVContainerLimitsCpu, DefaultHyperVCPULimit)
	if _, err := resource.ParseQuantity(r.HyperV.Resources.CPU.Limit); err != nil {
		return fmt.Errorf("invalid HyperV CPU limit %q: %w", r.HyperV.Resources.CPU.Limit, err)
	}
	r.HyperV.Resources.CPU.Request = Lookup(HyperVContainerRequestsCpu, DefaultHyperVCPURequest)
	if _, err := resource.ParseQuantity(r.HyperV.Resources.CPU.Request); err != nil {
		return fmt.Errorf("invalid HyperV CPU request %q: %w", r.HyperV.Resources.CPU.Request, err)
	}
	r.HyperV.Resources.Memory.Limit = Lookup(HyperVContainerLimitsMemory, DefaultHyperVMemoryLimit)
	if _, err := resource.ParseQuantity(r.HyperV.Resources.Memory.Limit); err != nil {
		return fmt.Errorf("invalid HyperV memory limit %q: %w", r.HyperV.Resources.Memory.Limit, err)
	}
	r.HyperV.Resources.Memory.Request = Lookup(HyperVContainerRequestsMemory, DefaultHyperVMemoryRequest)
	if _, err := resource.ParseQuantity(r.HyperV.Resources.Memory.Request); err != nil {
		return fmt.Errorf("invalid HyperV memory request %q: %w", r.HyperV.Resources.Memory.Request, err)
	}
	r.HyperV.ContainerImage = os.Getenv(HyperVProviderServerImage)
	timeout, err := getPositiveEnvLimit(ProviderPendingTimeout, DefaultProviderPendingTimeoutSeconds)
	if err != nil {
		return fmt.Errorf("invalid provider pending timeout: %w", err)
	}
	r.ProviderPendingTimeoutSeconds = timeout

	tagConcurrency, err := getPositiveEnvLimit(VsphereTagFetchConcurrencyEv, DefaultVsphereTagFetchConcurrency)
	if err != nil {
		return fmt.Errorf("invalid vsphere tag fetch concurrency: %w", err)
	}
	r.VsphereTagFetchConcurrency = tagConcurrency

	r.PostMigrationTagCategory = strings.TrimSpace(Lookup(VspherePostMigrationTagCategoryEv, DefaultVspherePostMigrationTagCategory))
	r.PostMigrationTagName = strings.TrimSpace(Lookup(VspherePostMigrationTagNameEv, DefaultVspherePostMigrationTagName))
	if r.PostMigrationTagCategory == "" {
		return fmt.Errorf("invalid %s: must not be empty", VspherePostMigrationTagCategoryEv)
	}
	if r.PostMigrationTagName == "" {
		return fmt.Errorf("invalid %s: must not be empty", VspherePostMigrationTagNameEv)
	}
	r.PostMigrationTaggingEnabled = getEnvBool(VspherePostMigrationTaggingEnabledEv, DefaultVspherePostMigrationTaggingEnabled)

	return nil
}
