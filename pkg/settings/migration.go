package settings

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// Environment variables.
const (
	MaxVmInFlight                          = "MAX_VM_INFLIGHT"
	MaxPopulatorInFlight                   = "MAX_POPULATOR_INFLIGHT"
	HookRetry                              = "HOOK_RETRY"
	ImporterRetry                          = "IMPORTER_RETRY"
	VirtV2vImage                           = "VIRT_V2V_IMAGE"
	VirtV2vImageXFS                        = "VIRT_V2V_IMAGE_XFS"
	DeepInspectionImage                    = "DEEP_INSPECTION_IMAGE"
	DeepInspectionImageXFS                 = "DEEP_INSPECTION_IMAGE_XFS"
	vddkImage                              = "VDDK_IMAGE"
	PrecopyInterval                        = "PRECOPY_INTERVAL"
	BlockerGracePeriodMinutes              = "BLOCKER_GRACE_PERIOD_MINUTES"
	VirtV2vDontRequestKVM                  = "VIRT_V2V_DONT_REQUEST_KVM"
	SnapshotRemovalTimeout                 = "SNAPSHOT_REMOVAL_TIMEOUT"
	SnapshotStatusCheckRate                = "SNAPSHOT_STATUS_CHECK_RATE"
	CDIExportTokenTTL                      = "CDI_EXPORT_TOKEN_TTL"
	FileSystemOverhead                     = "FILESYSTEM_OVERHEAD"
	BlockOverhead                          = "BLOCK_OVERHEAD"
	CleanupRetries                         = "CLEANUP_RETRIES"
	SnapshotRemovalCheckRetries            = "SNAPSHOT_REMOVAL_CHECK_RETRIES"
	OvirtOsConfigMap                       = "OVIRT_OS_MAP"
	VsphereOsConfigMap                     = "VSPHERE_OS_MAP"
	VirtCustomizeConfigMap                 = "VIRT_CUSTOMIZE_MAP"
	NAAOUIMapConfigMap                     = "NAA_OUI_MAP"
	VddkJobActiveDeadline                  = "VDDK_JOB_ACTIVE_DEADLINE"
	VirtV2vExtraArgs                       = "VIRT_V2V_EXTRA_ARGS"
	VirtV2vInspectorExtraArgs              = "VIRT_V2V_INSPECTOR_EXTRA_ARGS"
	VirtV2vExtraConfConfigMap              = "VIRT_V2V_EXTRA_CONF_CONFIG_MAP"
	VirtV2vMemSize                         = "VIRT_V2V_MEMSIZE"
	VirtV2vSmp                             = "VIRT_V2V_SMP"
	VirtV2vContainerLimitsCpu              = "VIRT_V2V_CONTAINER_LIMITS_CPU"
	VirtV2vContainerLimitsMemory           = "VIRT_V2V_CONTAINER_LIMITS_MEMORY"
	VirtV2vContainerRequestsCpu            = "VIRT_V2V_CONTAINER_REQUESTS_CPU"
	VirtV2vContainerRequestsMemory         = "VIRT_V2V_CONTAINER_REQUESTS_MEMORY"
	VirtV2vSeccompProfileType              = "VIRT_V2V_SECCOMP_PROFILE_TYPE"
	VirtV2vSeccompProfilePath              = "VIRT_V2V_SECCOMP_PROFILE_PATH"
	VirtV2vAppArmorProfileType             = "VIRT_V2V_APPARMOR_PROFILE_TYPE"
	VirtV2vAppArmorProfilePath             = "VIRT_V2V_APPARMOR_PROFILE_PATH"
	HooksContainerLimitsCpu                = "HOOKS_CONTAINER_LIMITS_CPU"
	HooksContainerLimitsMemory             = "HOOKS_CONTAINER_LIMITS_MEMORY"
	MultusNetworkNameAlwaysQualified       = "MULTUS_NETWORK_NAME_ALWAYS_QUALIFIED"
	HooksContainerRequestsCpu              = "HOOKS_CONTAINER_REQUESTS_CPU"
	HooksContainerRequestsMemory           = "HOOKS_CONTAINER_REQUESTS_MEMORY"
	OvaContainerLimitsCpu                  = "OVA_CONTAINER_LIMITS_CPU"
	OvaContainerLimitsMemory               = "OVA_CONTAINER_LIMITS_MEMORY"
	OvaContainerRequestsCpu                = "OVA_CONTAINER_REQUESTS_CPU"
	OvaContainerRequestsMemory             = "OVA_CONTAINER_REQUESTS_MEMORY"
	HyperVContainerLimitsCpu               = "HYPERV_CONTAINER_LIMITS_CPU"
	HyperVContainerLimitsMemory            = "HYPERV_CONTAINER_LIMITS_MEMORY"
	HyperVContainerRequestsCpu             = "HYPERV_CONTAINER_REQUESTS_CPU"
	HyperVContainerRequestsMemory          = "HYPERV_CONTAINER_REQUESTS_MEMORY"
	TlsConnectionTimeout                   = "TLS_CONNECTION_TIMEOUT"
	ControllerWindowsRebootTimeout         = "CONTROLLER_WINDOWS_REBOOT_TIMEOUT"
	MaxConcurrentReconciles                = "MAX_CONCURRENT_RECONCILES"
	MaxParentBackingRetries                = "MAX_PARENT_BACKING_RETRIES"
	HostLeaseNamespace                     = "HOST_LEASE_NAMESPACE"
	HostLeaseDurationSeconds               = "HOST_LEASE_DURATION_SECONDS"
	MigrationServiceAccount                = "MIGRATION_SERVICE_ACCOUNT"
	PVCNameTemplate                        = "PVC_NAME_TEMPLATE"
	OCPPVCNameTemplate                     = "OCP_PVC_NAME_TEMPLATE"
	NetAppShiftDiskPermsInitRequestsCpu    = "NETAPP_SHIFT_DISK_PERMS_INIT_REQUESTS_CPU"
	NetAppShiftDiskPermsInitRequestsMemory = "NETAPP_SHIFT_DISK_PERMS_INIT_REQUESTS_MEMORY"
	NetAppShiftDiskPermsInitLimitsCpu      = "NETAPP_SHIFT_DISK_PERMS_INIT_LIMITS_CPU"
	NetAppShiftDiskPermsInitLimitsMemory   = "NETAPP_SHIFT_DISK_PERMS_INIT_LIMITS_MEMORY"
	AAPURL                                 = "AAP_URL"
	AAPTokenSecretName                     = "AAP_TOKEN_SECRET_NAME"
	AAPTimeout                             = "AAP_TIMEOUT"
	AAPInsecureSkipVerify                  = "AAP_INSECURE_SKIP_VERIFY"
	AAPCASecretName                        = "AAP_CA_SECRET_NAME"
	WaitForFinalSnapshotConsolidation      = "WAIT_FOR_FINAL_SNAPSHOT_CONSOLIDATION"
	ConversionPodPendingTimeout            = "CONVERSION_POD_PENDING_TIMEOUT"
	StaleConversionTimeout                 = "STALE_CONVERSION_TIMEOUT"
	HyperVWarmCopyScratchFactor            = "HYPERV_WARM_COPY_SCRATCH_FACTOR"
)

// DefaultHyperVWarmCopyScratchFactor is the ephemeral-storage *request*
// fraction of PVC capacity for delta staging (~30% daily churn).
const DefaultHyperVWarmCopyScratchFactor = 0.3

// DefaultPendingPodTimeoutMinutes is the default number of minutes a
// conversion pod may stay in Pending before the controller fails it.
const DefaultPendingPodTimeoutMinutes = 5

// DefaultStaleConversionTimeoutSeconds is the default number of seconds to
// wait for a stale conversion pod/CR to finish terminating before force-deleting it.
const DefaultStaleConversionTimeoutSeconds = 180

// Migration settings
type Migration struct {
	// Max VMs in-flight.
	MaxInFlight int
	// Hook fail/retry limit.
	HookRetry int
	// Importer pod retry limit.
	ImporterRetry int
	// Warm migration precopy interval in minutes
	PrecopyInterval int
	// How long Critical/Error blocker conditions must persist before failing an active migration
	BlockerGracePeriodMinutes int
	// Snapshot removal timeout in minutes
	SnapshotRemovalTimeout int
	// Snapshot status check rate in seconds
	SnapshotStatusCheckRate int
	// Virt-v2v image for guest conversion
	VirtV2vImage string
	// Virt-v2v image for guest conversion with XFSv4 support
	VirtV2vImageXFS string
	// Default image for deep inspection pods when Conversion spec.Image is empty
	DeepInspectionImage string
	// Deep inspection image built on RHEL9, used when XfsCompatibility is requested
	DeepInspectionImageXFS string
	// Virt-v2v require KVM flags for guest conversion
	VirtV2vDontRequestKVM bool
	// OCP Export token TTL minutes
	CDIExportTokenTTL int
	// FileSystem overhead in percantage
	FileSystemOverhead int
	// Block fixed overhead size
	BlockOverhead int64
	// Cleanup retries
	CleanupRetries int
	// SnapshotRemovalCheckRetries retries
	SnapshotRemovalCheckRetries int
	// oVirt OS config map name
	OvirtOsConfigMap string
	// vSphere OS config map name
	VsphereOsConfigMap string
	// vSphere OS config map name
	VirtCustomizeConfigMap string
	// NAA OUI map config map name (optional, for custom vendor→NAA mappings)
	NAAOUIMapConfigMap string
	// Active deadline for VDDK validation job
	VddkJobActiveDeadline int
	// Additional arguments for virt-v2v
	VirtV2vExtraArgs string
	// Additional arguments for virt-v2v-inspector
	VirtV2vInspectorExtraArgs string
	// Additional configuration for virt-v2v
	VirtV2vExtraConfConfigMap string
	// Memory (in MB) allocated for the virt-v2v conversion appliance
	VirtV2vMemSize int
	// Number of virtual CPUs used for the virt-v2v conversion appliance
	VirtV2vSmp                     int
	VirtV2vContainerLimitsCpu      string
	VirtV2vContainerLimitsMemory   string
	VirtV2vContainerRequestsCpu    string
	VirtV2vContainerRequestsMemory string
	// Empty means the platform default; see virtV2vSeccompProfile.
	VirtV2vSeccompProfileType string
	// Relative to the kubelet seccomp root. Localhost only.
	VirtV2vSeccompProfilePath string
	// Empty leaves the pod's AppArmor field unset.
	VirtV2vAppArmorProfileType string
	// Names a profile already loaded on the node. Localhost only.
	VirtV2vAppArmorProfilePath   string
	HooksContainerLimitsCpu      string
	HooksContainerLimitsMemory   string
	HooksContainerRequestsCpu    string
	HooksContainerRequestsMemory string
	OvaContainerLimitsCpu        string
	OvaContainerLimitsMemory     string
	OvaContainerRequestsCpu      string
	OvaContainerRequestsMemory   string
	// VDDK image for guest conversion
	VddkImage string
	// TlsConnectionTimeout is the timeout for TLS connections in seconds
	TlsConnectionTimeout int
	// WindowsRebootTimeout is the timeout in seconds for the Windows wait-for-reboot migration step.
	WindowsRebootTimeout int
	// MaxConcurrentReconciles is the limit of how many reconciles can run at once
	MaxConcurrentReconciles int
	// MaxParentBackingRetries is the limit of how many retries can happen while getting parent backing of a disk
	MaxParentBackingRetries int
	// HostLeaseNamespace is the namespace for host lease objects used in copy offload
	HostLeaseNamespace string
	// HostLeaseDurationSeconds is the host lease duration in seconds used in copy offload
	HostLeaseDurationSeconds string
	// ServiceAccount is the cluster-wide default ServiceAccount for migration pods
	ServiceAccount string
	// PVCNameTemplate is the cluster-wide default PVC name template for non-OCP providers.
	// Empty falls back to the hardcoded DefaultPVCNameTemplate.
	PVCNameTemplate string
	// OCPPVCNameTemplate is the cluster-wide default PVC name template for OCP sources.
	// Empty falls back to DefaultOCPPVCNameTemplate ("{{.SourcePVCName}}").
	OCPPVCNameTemplate string
	// NetAppShiftDiskPermsInit* are CPU/memory for the privileged NetApp Shift disk-perms init on virt-v2v conversion pods
	NetAppShiftDiskPermsInitRequestsCpu    string
	NetAppShiftDiskPermsInitRequestsMemory string
	NetAppShiftDiskPermsInitLimitsCpu      string
	NetAppShiftDiskPermsInitLimitsMemory   string
	// AAPURL is the Ansible Automation Platform base URL (ForkliftController aap_url).
	AAPURL string
	// AAPTokenSecretName is the name of the Secret in the controller namespace holding the AAP API token (key "token").
	AAPTokenSecretName string
	// AAPTimeoutSeconds is the default wall-clock timeout in seconds for AAP job polling when not set on the Hook.
	AAPTimeoutSeconds int
	// AAPInsecureSkipVerify skips TLS certificate verification when connecting to AAP.
	AAPInsecureSkipVerify bool
	// AAPCASecretName is the name of the Secret in the controller namespace holding a custom CA cert (key "ca.crt").
	AAPCASecretName string
	// Whether or not to wait for final snapshot removal and consolidation before finishing Plan.
	WaitForFinalSnapshotConsolidation bool
	// ConversionPodPendingTimeout is how long (in minutes) a conversion pod may stay
	// in Pending phase before the controller fails it. 0 means no timeout.
	ConversionPodPendingTimeout int
	// MultusNetworkNameAlwaysQualified controls whether Multus network names are always
	// qualified with namespace (true) or use unqualified names when NAD is in same namespace (false).
	MultusNetworkNameAlwaysQualified bool
	// StaleConversionTimeout is how long (in seconds) to wait for a stale
	// conversion pod/CR to finish terminating before force-deleting it
	// during resume-conversion. Default 180s (3 minutes).
	StaleConversionTimeout int
	// HyperVWarmCopyScratchFactor is the delta-staging ephemeral-storage
	// request as a fraction of largest PVC capacity (default 0.3).
	HyperVWarmCopyScratchFactor float64
}

// Load settings.
func (r *Migration) Load() (err error) {
	if r.MaxInFlight, err = getPositiveEnvLimit(MaxVmInFlight, 20); err != nil {
		return liberr.Wrap(err)
	}
	if r.HookRetry, err = getPositiveEnvLimit(HookRetry, 3); err != nil {
		return liberr.Wrap(err)
	}
	if r.ImporterRetry, err = getPositiveEnvLimit(ImporterRetry, 3); err != nil {
		return liberr.Wrap(err)
	}
	if r.PrecopyInterval, err = getPositiveEnvLimit(PrecopyInterval, 60); err != nil {
		return liberr.Wrap(err)
	}
	if r.BlockerGracePeriodMinutes, err = getPositiveEnvLimit(BlockerGracePeriodMinutes, 5); err != nil {
		return liberr.Wrap(err)
	}
	if r.SnapshotRemovalTimeout, err = getPositiveEnvLimit(SnapshotRemovalTimeout, 120); err != nil {
		return liberr.Wrap(err)
	}
	if r.SnapshotStatusCheckRate, err = getPositiveEnvLimit(SnapshotStatusCheckRate, 10); err != nil {
		return liberr.Wrap(err)
	}
	if virtCustomizeConfigMap, ok := os.LookupEnv(VirtCustomizeConfigMap); ok {
		r.VirtCustomizeConfigMap = virtCustomizeConfigMap
	} else if Settings.Has(MainRole) {
		return liberr.Wrap(fmt.Errorf("failed to find environment variable %s", VirtCustomizeConfigMap))
	}
	if val, found := os.LookupEnv(NAAOUIMapConfigMap); found {
		r.NAAOUIMapConfigMap = val
	}
	if r.CleanupRetries, err = getPositiveEnvLimit(CleanupRetries, 10); err != nil {
		return liberr.Wrap(err)
	}
	if r.SnapshotRemovalCheckRetries, err = getPositiveEnvLimit(SnapshotRemovalCheckRetries, 20); err != nil {
		return liberr.Wrap(err)
	}
	if virtV2vImage, ok := os.LookupEnv(VirtV2vImage); ok {
		r.VirtV2vImage = virtV2vImage
	} else if Settings.Has(MainRole) {
		return liberr.Wrap(fmt.Errorf("failed to find environment variable %s", VirtV2vImage))
	}
	if virtV2vImageXFS, ok := os.LookupEnv(VirtV2vImageXFS); ok {
		r.VirtV2vImageXFS = virtV2vImageXFS
	} else if Settings.Has(MainRole) {
		return liberr.Wrap(fmt.Errorf("failed to find environment variable %s", VirtV2vImageXFS))
	}
	if r.VirtV2vImageXFS == "" && Settings.Has(MainRole) {
		return liberr.Wrap(fmt.Errorf("environment variable %s was empty", VirtV2vImageXFS))
	}
	r.VirtV2vDontRequestKVM = getEnvBool(VirtV2vDontRequestKVM, false)

	// VDDK image for guest conversion
	if vddkImage, ok := os.LookupEnv(vddkImage); ok {
		r.VddkImage = vddkImage
	}

	// Set timeout to 12 hours instead of the default 2
	if r.CDIExportTokenTTL, err = getPositiveEnvLimit(CDIExportTokenTTL, 720); err != nil {
		return liberr.Wrap(err)
	}
	if r.FileSystemOverhead, err = getNonNegativeEnvLimit(FileSystemOverhead, 10); err != nil {
		return liberr.Wrap(err)
	}
	if overhead, ok := os.LookupEnv(BlockOverhead); ok {
		if quantity, err := resource.ParseQuantity(overhead); err != nil {
			return liberr.Wrap(err)
		} else if r.BlockOverhead, ok = quantity.AsInt64(); !ok {
			return fmt.Errorf("block overhead is invalid: %s", overhead)
		}
	}
	if val, found := os.LookupEnv(OvirtOsConfigMap); found {
		r.OvirtOsConfigMap = val
	} else if Settings.Has(MainRole) {
		return liberr.Wrap(fmt.Errorf("failed to find environment variable %s", OvirtOsConfigMap))
	}
	if val, found := os.LookupEnv(VsphereOsConfigMap); found {
		r.VsphereOsConfigMap = val
	} else if Settings.Has(MainRole) {
		return liberr.Wrap(fmt.Errorf("failed to find environment variable %s", VsphereOsConfigMap))
	}
	if r.VddkJobActiveDeadline, err = getPositiveEnvLimit(VddkJobActiveDeadline, 300); err != nil {
		return liberr.Wrap(err)
	}
	if r.TlsConnectionTimeout, err = getPositiveEnvLimit(TlsConnectionTimeout, 5); err != nil {
		return liberr.Wrap(err)
	}
	if r.WindowsRebootTimeout, err = getPositiveEnvLimit(ControllerWindowsRebootTimeout, 1800); err != nil {
		return liberr.Wrap(err)
	}
	r.VirtV2vExtraArgs = "[]"
	if val, found := os.LookupEnv(VirtV2vExtraArgs); found && len(val) > 0 {
		if encoded, jsonErr := json.Marshal(strings.Fields(val)); jsonErr == nil {
			r.VirtV2vExtraArgs = string(encoded)
		} else {
			return liberr.Wrap(jsonErr)
		}
	}
	r.VirtV2vInspectorExtraArgs = "[]"
	if val, found := os.LookupEnv(VirtV2vInspectorExtraArgs); found && len(val) > 0 {
		if encoded, jsonErr := json.Marshal(strings.Fields(val)); jsonErr == nil {
			r.VirtV2vInspectorExtraArgs = string(encoded)
		} else {
			return liberr.Wrap(jsonErr)
		}
	}
	if val, found := os.LookupEnv(VirtV2vExtraConfConfigMap); found {
		r.VirtV2vExtraConfConfigMap = val
	}
	if r.VirtV2vMemSize, err = getNonNegativeEnvLimit(VirtV2vMemSize, 0); err != nil {
		return liberr.Wrap(err)
	}
	if r.VirtV2vSmp, err = getNonNegativeEnvLimit(VirtV2vSmp, 0); err != nil {
		return liberr.Wrap(err)
	}
	// Containers configurations
	if val, found := os.LookupEnv(VirtV2vContainerLimitsCpu); found {
		r.VirtV2vContainerLimitsCpu = val
	} else {
		r.VirtV2vContainerLimitsCpu = "4000m"
	}
	if val, found := os.LookupEnv(VirtV2vContainerLimitsMemory); found {
		r.VirtV2vContainerLimitsMemory = val
	} else {
		r.VirtV2vContainerLimitsMemory = "8Gi"
	}
	if val, found := os.LookupEnv(VirtV2vContainerRequestsCpu); found {
		r.VirtV2vContainerRequestsCpu = val
	} else {
		r.VirtV2vContainerRequestsCpu = "1000m"
	}
	if val, found := os.LookupEnv(VirtV2vContainerRequestsMemory); found {
		r.VirtV2vContainerRequestsMemory = val
	} else {
		r.VirtV2vContainerRequestsMemory = "1Gi"
	}
	if err = r.loadVirtV2vSecurityProfiles(); err != nil {
		return liberr.Wrap(err)
	}
	if val, found := os.LookupEnv(HooksContainerLimitsCpu); found {
		r.HooksContainerLimitsCpu = val
	} else {
		r.HooksContainerLimitsCpu = "1000m"
	}
	if val, found := os.LookupEnv(HooksContainerLimitsMemory); found {
		r.HooksContainerLimitsMemory = val
	} else {
		r.HooksContainerLimitsMemory = "1Gi"
	}
	if val, found := os.LookupEnv(HooksContainerRequestsCpu); found {
		r.HooksContainerRequestsCpu = val
	} else {
		r.HooksContainerRequestsCpu = "100m"
	}
	if val, found := os.LookupEnv(HooksContainerRequestsMemory); found {
		r.HooksContainerRequestsMemory = val
	} else {
		r.HooksContainerRequestsMemory = "150Mi"
	}
	if val, found := os.LookupEnv(OvaContainerLimitsCpu); found {
		r.OvaContainerLimitsCpu = val
	} else {
		r.OvaContainerLimitsCpu = "1000m"
	}
	if val, found := os.LookupEnv(OvaContainerLimitsMemory); found {
		r.OvaContainerLimitsMemory = val
	} else {
		r.OvaContainerLimitsMemory = "1Gi"
	}
	if val, found := os.LookupEnv(OvaContainerRequestsCpu); found {
		r.OvaContainerRequestsCpu = val
	} else {
		r.OvaContainerRequestsCpu = "100m"
	}
	if val, found := os.LookupEnv(OvaContainerRequestsMemory); found {
		r.OvaContainerRequestsMemory = val
	} else {
		r.OvaContainerRequestsMemory = "512Mi"
	}
	r.MaxConcurrentReconciles, err = getPositiveEnvLimit(MaxConcurrentReconciles, 10)
	if err != nil {
		return liberr.Wrap(err)
	}
	r.MaxParentBackingRetries, err = getPositiveEnvLimit(MaxParentBackingRetries, 10)
	if err != nil {
		return liberr.Wrap(err)
	}
	// Host lease settings for copy offload
	r.HostLeaseNamespace = Lookup(HostLeaseNamespace, "openshift-mtv")
	r.HostLeaseDurationSeconds = Lookup(HostLeaseDurationSeconds, "10")
	if val, found := os.LookupEnv(MigrationServiceAccount); found {
		r.ServiceAccount = val
	}
	if val, found := os.LookupEnv(PVCNameTemplate); found {
		r.PVCNameTemplate = unescapeGoTemplate(val)
	}
	if val, found := os.LookupEnv(OCPPVCNameTemplate); found {
		r.OCPPVCNameTemplate = unescapeGoTemplate(val)
	}
	r.NetAppShiftDiskPermsInitRequestsCpu = Lookup(NetAppShiftDiskPermsInitRequestsCpu, "10m")
	r.NetAppShiftDiskPermsInitRequestsMemory = Lookup(NetAppShiftDiskPermsInitRequestsMemory, "32Mi")
	r.NetAppShiftDiskPermsInitLimitsCpu = Lookup(NetAppShiftDiskPermsInitLimitsCpu, "200m")
	r.NetAppShiftDiskPermsInitLimitsMemory = Lookup(NetAppShiftDiskPermsInitLimitsMemory, "64Mi")
	if val, found := os.LookupEnv(AAPURL); found {
		r.AAPURL = strings.TrimSpace(val)
	}
	if val, found := os.LookupEnv(AAPTokenSecretName); found {
		r.AAPTokenSecretName = strings.TrimSpace(val)
	}
	if val, found := os.LookupEnv(AAPTimeout); found {
		val = strings.TrimSpace(val)
		if val != "" {
			n, perr := strconv.Atoi(val)
			if perr != nil {
				return fmt.Errorf("invalid %s %q: %w", AAPTimeout, val, perr)
			}
			if n < 0 {
				return fmt.Errorf("%s must be non-negative, got %q", AAPTimeout, val)
			}
			r.AAPTimeoutSeconds = n
		}
	}
	r.AAPInsecureSkipVerify = getEnvBool(AAPInsecureSkipVerify, false)
	if val, found := os.LookupEnv(AAPCASecretName); found {
		r.AAPCASecretName = strings.TrimSpace(val)
	}
	if val, found := os.LookupEnv(DeepInspectionImage); found {
		r.DeepInspectionImage = strings.TrimSpace(val)
	}
	if val, found := os.LookupEnv(DeepInspectionImageXFS); found {
		r.DeepInspectionImageXFS = strings.TrimSpace(val)
	}
	r.WaitForFinalSnapshotConsolidation = getEnvBool(WaitForFinalSnapshotConsolidation, true)
	r.MultusNetworkNameAlwaysQualified = getEnvBool(MultusNetworkNameAlwaysQualified, false)
	if r.ConversionPodPendingTimeout, err = getEnvLimit(ConversionPodPendingTimeout, DefaultPendingPodTimeoutMinutes, 0); err != nil {
		return liberr.Wrap(err)
	}
	if r.StaleConversionTimeout, err = getPositiveEnvLimit(StaleConversionTimeout, DefaultStaleConversionTimeoutSeconds); err != nil {
		return liberr.Wrap(err)
	}
	if r.HyperVWarmCopyScratchFactor, err = getEnvFloat(HyperVWarmCopyScratchFactor, DefaultHyperVWarmCopyScratchFactor); err != nil {
		return liberr.Wrap(err)
	}
	if r.HyperVWarmCopyScratchFactor <= 0 ||
		math.IsNaN(r.HyperVWarmCopyScratchFactor) ||
		math.IsInf(r.HyperVWarmCopyScratchFactor, 0) {
		return liberr.New(HyperVWarmCopyScratchFactor + " must be a finite number > 0")
	}
	return
}

// unescapeGoTemplate converts escaped Go template delimiters back to their
// original form. The ForkliftController CRD requires \{ and \} escaping to
// prevent Ansible's Jinja2 engine from interpreting Go template {{ }} syntax.
func unescapeGoTemplate(s string) string {
	s = strings.ReplaceAll(s, `\{`, `{`)
	s = strings.ReplaceAll(s, `\}`, `}`)
	s = strings.ReplaceAll(s, `\\`, `\`)
	return s
}

// Names of the profiles shipped in hack/seccomp/.
const (
	DefaultUnshareSeccompProfilePath = "profiles/unshare.json"
	DefaultUnshareAppArmorProfile    = "forklift-virt-v2v-unshare"
)

func (r *Migration) loadVirtV2vSecurityProfiles() error {
	var err error

	r.VirtV2vSeccompProfileType, r.VirtV2vSeccompProfilePath, err = securityProfile(
		VirtV2vSeccompProfileType, VirtV2vSeccompProfilePath, DefaultUnshareSeccompProfilePath, true)
	if err != nil {
		return err
	}

	r.VirtV2vAppArmorProfileType, r.VirtV2vAppArmorProfilePath, err = securityProfile(
		VirtV2vAppArmorProfileType, VirtV2vAppArmorProfilePath, DefaultUnshareAppArmorProfile, false)
	return err
}

// isPath distinguishes a seccomp profile, a file under the kubelet seccomp root,
// from an AppArmor one, a kernel profile name with no path shape to validate.
func securityProfile(typeVar, pathVar, defaultPath string, isPath bool) (profileType, profilePath string, err error) {
	profileType = strings.TrimSpace(os.Getenv(typeVar))
	profilePath = strings.TrimSpace(os.Getenv(pathVar))

	switch profileType {
	case "":
		if profilePath != "" {
			err = fmt.Errorf("%s is set but %s is not", pathVar, typeVar)
		}
	case string(core.SeccompProfileTypeLocalhost):
		if profilePath == "" {
			profilePath = defaultPath
		}
		// The kubelet rejects the pod outright rather than clamping the path.
		if isPath && (path.IsAbs(profilePath) || !filepath.IsLocal(profilePath)) {
			err = fmt.Errorf("%s must be a relative path below the kubelet seccomp root, got %q",
				pathVar, profilePath)
		}
	case string(core.SeccompProfileTypeRuntimeDefault), string(core.SeccompProfileTypeUnconfined):
		if profilePath != "" {
			err = fmt.Errorf("%s is only valid with %s=%s", pathVar, typeVar, core.SeccompProfileTypeLocalhost)
		}
	default:
		err = fmt.Errorf("%s must be one of %s, %s or %s, got %q",
			typeVar,
			core.SeccompProfileTypeRuntimeDefault,
			core.SeccompProfileTypeLocalhost,
			core.SeccompProfileTypeUnconfined,
			profileType)
	}
	if err != nil {
		return "", "", err
	}
	return profileType, profilePath, nil
}
