package settings

import (
	"fmt"
	"os"
	"strconv"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
)

// Global
var Settings = ControllerSettings{}

const (
	OpenShift        = "OPENSHIFT"
	Development      = "DEVELOPMENT"
	OpenShiftVersion = "OPENSHIFT_VERSION"
)

// Settings
type ControllerSettings struct {
	// Roles.
	Role
	// Metrics settings.
	Metrics
	// Inventory settings.
	Inventory
	// Migration settings.
	Migration
	// Policy agent settings.
	PolicyAgent
	// Logging settings.
	Logging
	// Profiler settings.
	Profiler
	// Feature gates.
	Features
	// Provider settings.
	Providers
	// Copy appliance settings.
	CopyAppliance
	// CopyApplianceTemplate settings.
	CopyApplianceTemplate
	OpenShift   bool
	Development bool
}

// Load settings.
func (r *ControllerSettings) Load() error {
	err := r.Role.Load()
	if err != nil {
		return err
	}
	err = r.Metrics.Load()
	if err != nil {
		return err
	}
	err = r.Inventory.Load()
	if err != nil {
		return err
	}
	err = r.Migration.Load()
	if err != nil {
		return err
	}
	err = r.PolicyAgent.Load()
	if err != nil {
		return err
	}
	err = r.Logging.Load()
	if err != nil {
		return err
	}
	err = r.Profiler.Load()
	if err != nil {
		return err
	}
	err = r.Features.Load()
	if err != nil {
		return err
	}
	err = r.Providers.Load()
	if err != nil {
		return err
	}
	err = r.CopyAppliance.Load()
	if err != nil {
		return err
	}
	err = r.CopyApplianceTemplate.Load()
	if err != nil {
		return err
	}
	r.OpenShift = getEnvBool(OpenShift, false)
	r.Development = getEnvBool(Development, false)
	return nil
}

// Get positive integer limit from the environment
// using the specified variable name and default.
func getPositiveEnvLimit(name string, def int) (int, error) {
	return getEnvLimit(name, def, 1)
}

// Get non-negative integer limit from the environment
// using the specified variable name and default.
func getNonNegativeEnvLimit(name string, def int) (int, error) {
	return getEnvLimit(name, def, 0)
}

// Get an integer limit from the environment
// using the specified variable name and default.
func getEnvLimit(name string, def, minimum int) (int, error) {
	limit := 0
	if s, found := os.LookupEnv(name); found {
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0, liberr.New(name + " must be an integer")
		}
		if n < minimum {
			return 0, liberr.New(fmt.Sprintf(name+" must be >= %d", minimum))
		}
		limit = n
	} else {
		limit = def
	}

	return limit, nil
}

// LookupBool reads a boolean environment variable.
func LookupBool(name string, def bool) bool {
	boolean := def
	if s, found := os.LookupEnv(name); found {
		parsed, err := strconv.ParseBool(s)
		if err == nil {
			boolean = parsed
		}
	}
	return boolean
}

// LookupInt reads an integer environment variable.
func LookupInt(name string, def int) int {
	if s, found := os.LookupEnv(name); found {
		n, err := strconv.Atoi(s)
		if err == nil {
			return n
		}
	}
	return def
}

// Get boolean.
func getEnvBool(name string, def bool) bool {
	return LookupBool(name, def)
}

// getEnvFloat reads a float64 environment variable, or returns def when unset.
func getEnvFloat(name string, def float64) (float64, error) {
	if s, found := os.LookupEnv(name); found {
		n, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, liberr.New(name + " must be a number")
		}
		return n, nil
	}
	return def, nil
}

// GetVDDKImage gets the VDDK image from provider spec settings with fall back to global settings.
// It resolves the VDDK image only — the go-nfc fallback is not included, so
// callers that must not be disabled by GO_NFC_IMAGE (like the copy appliance
// check) can rely on it.
func GetVDDKImage(providerSpecSettings map[string]string) string {
	vddkImage := providerSpecSettings[api.VDDK]
	if vddkImage == "" && Settings.VddkImage != "" {
		vddkImage = Settings.VddkImage
	}

	return vddkImage
}

// GetStreamingImage resolves the disk-streaming init image for a plan.
// A configured VDDK image (provider spec.settings.vddkInitImage or the global
// VDDK_IMAGE) takes priority. Without one, the go-nfc image (GO_NFC_IMAGE)
// streams the disks — unless the copy appliance is enabled for the plan, which
// then takes priority over the go-nfc fallback and exports the disks over NBD,
// so no streaming image is needed. The image carried in the vddkImage setting
// can be either a VDDK image or the go-nfc image; consumers detect which
// payload the image copies into /opt at runtime. When nothing resolves,
// conversions fall back to the legacy libvirt https transport.
func GetStreamingImage(providerSpecSettings map[string]string, p *api.Plan) string {
	if vddkImage := GetVDDKImage(providerSpecSettings); vddkImage != "" {
		return vddkImage
	}
	if Settings.EnabledForPlan(p) {
		return ""
	}
	return Settings.GoNFCImage
}

// ControllerNamespace returns the namespace where the forklift-controller
// pod is deployed (set via fieldRef in the deployment template).
func ControllerNamespace() string {
	return os.Getenv("POD_NAMESPACE")
}

// Lookup the value of an environment variable and
// return a fallback value if it isn't found.
func Lookup(env string, fallback string) string {
	if val, found := os.LookupEnv(env); found {
		return val
	} else {
		return fallback
	}
}
