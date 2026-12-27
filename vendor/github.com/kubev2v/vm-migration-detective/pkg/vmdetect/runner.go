package vmdetect

import (
	"context"
	"fmt"
	"time"

	internalchecks "github.com/kubev2v/vm-migration-detective/internal/checks"
	"github.com/kubev2v/vm-migration-detective/internal/inspection"
	"github.com/kubev2v/vm-migration-detective/internal/persistent"
	"github.com/kubev2v/vm-migration-detective/internal/tlsconfig"
	"github.com/kubev2v/vm-migration-detective/internal/vsphere"
	"github.com/kubev2v/vm-migration-detective/pkg/checks"
	"github.com/kubev2v/vm-migration-detective/pkg/types"
	"github.com/sirupsen/logrus"
)

// Detector orchestrates VM detection operations including checks and information gathering
type Detector struct {
	inspector   persistent.InspectorInterface
	credentials Credentials
	logger      *logrus.Logger
	sslVerify   string // TLS verify option for virt-v2v-inspector vpx:// URL
}

// DetectorConfig contains configuration for creating a Detector
type DetectorConfig struct {
	// Credentials for vCenter access (required)
	Credentials Credentials
	// VDDKLibDir is the path to VDDK library directory (required, cannot be empty)
	VDDKLibDir string

	// VirtInspectorPath is the path to virt-inspector executable (optional, uses system PATH if nil)
	VirtInspectorPath *string
	// VirtV2vInspectorPath is the path to virt-v2v-inspector executable (optional, uses system PATH if nil)
	VirtV2vInspectorPath *string
	// Timeout is retained for source compatibility with existing callers.
	// Deprecated: virt-inspector timeout and cancellation are controlled by
	// the context passed to Detect.
	Timeout *time.Duration
	// Logger for logging (optional, can be nil)
	Logger *logrus.Logger
	// DB for persistent caching (optional, can be nil for memory-only caching)
	DB DB

	// V2VTimeout is retained for source compatibility with existing callers.
	// Deprecated: virt-v2v-inspector timeout and cancellation are controlled by
	// the context passed to Detect.
	V2VTimeout *time.Duration

	// SSLVerify controls TLS verification for the virt-v2v-inspector vpx:// URL
	// (e.g. "no_verify=1" or "cacert=/path/to/ca-bundle.crt").
	// Optional; defaults to "no_verify=1". Only used when a Detect call sets RunVirtV2v.
	SSLVerify *string
}

// NewDetector creates a new Detector with an internally managed inspector instance
// Returns an error if required configuration is missing or invalid
func NewDetector(config DetectorConfig) (*Detector, error) {
	// For local-path detection (e.g. Hyper-V), credentials and VDDK are not needed.
	// Only validate when they'll actually be used (vSphere path).
	if config.Credentials.VCenterURL != "" || config.VDDKLibDir != "" {
		if config.Credentials.VCenterURL == "" {
			return nil, fmt.Errorf("credentials.VCenterURL is required")
		}
		if config.Credentials.Username == "" {
			return nil, fmt.Errorf("credentials.Username is required")
		}
		if config.Credentials.Password == "" {
			return nil, fmt.Errorf("credentials.Password is required")
		}
		if config.VDDKLibDir == "" {
			return nil, fmt.Errorf("VDDKLibDir is required and cannot be empty")
		}
	}

	// Validate TLS configuration and log deprecation warnings
	if !config.Credentials.TLSInsecure &&
		config.Credentials.TLSCACert == "" &&
		config.Credentials.TLSThumbprint == "" {
		// Log loud deprecation warning
		tlsconfig.LogDeprecationWarning(config.Logger)
	} else if config.Credentials.TLSInsecure && config.Logger != nil {
		// Log explicit insecure warning
		config.Logger.Warn("TLS verification explicitly DISABLED (TLSInsecure=true)")
		config.Logger.Warn("This should only be used for testing/development")
		config.Logger.Warn("vCenter credentials are vulnerable to MITM attacks")
	}

	// Extract optional string parameters
	virtInspectorPath := ""
	if config.VirtInspectorPath != nil {
		virtInspectorPath = *config.VirtInspectorPath
	}

	virtV2vInspectorPath := ""
	if config.VirtV2vInspectorPath != nil {
		virtV2vInspectorPath = *config.VirtV2vInspectorPath
	}

	// Create the inspector internally
	inspector, err := persistent.NewInspector(
		virtInspectorPath,
		virtV2vInspectorPath,
		config.Credentials,
		config.Logger,
		config.DB,
		config.VDDKLibDir,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create inspector: %w", err)
	}

	sslVerify := "no_verify=1"
	if config.SSLVerify != nil {
		sslVerify = *config.SSLVerify
	}

	return &Detector{
		inspector:   inspector,
		credentials: config.Credentials,
		logger:      config.Logger,
		sslVerify:   sslVerify,
	}, nil
}

// DetectParams contains parameters for running detection
type DetectParams struct {
	Ctx           context.Context
	VMMoref       string
	SnapshotMoref string

	// RunVirtV2v selects the virt-v2v-inspector migration-convertibility dry-run.
	// When true, virt-inspector, fstab, and disk-access checks are skipped,
	// and Detect's checkTypes argument is ignored. Results, OSInfo, Applications,
	// Filesystems, and Mountpoints remain unset. V2VOSInfo is populated on success,
	// and Passed reflects only the v2v outcome.
	// Default false runs virt-inspector and the requested standard checks.
	RunVirtV2v bool
}

// DetectResult contains the results of detection operations
type DetectResult struct {
	// Results contains individual check results
	Results []checks.CheckResult `json:"results"`
	// AllConcerns aggregates all concerns from all checks
	AllConcerns []checks.Concern `json:"all_concerns"`
	// Passed indicates if all executed checks passed (no concerns found).
	// In RunVirtV2v mode, it reflects only the virt-v2v-inspector outcome.
	Passed bool `json:"passed"`
	// OSInfo contains operating system metadata (without nested collections)
	OSInfo *OSInfo `json:"os_info,omitempty"`
	// Applications contains the list of installed applications
	Applications []types.Application `json:"applications,omitempty"`
	// Filesystems contains filesystem information
	Filesystems []types.Filesystem `json:"filesystems,omitempty"`
	// Mountpoints contains mountpoint information
	Mountpoints []types.Mountpoint `json:"mountpoints,omitempty"`
	// V2VOSInfo contains OS metadata from the virt-v2v-inspector pass.
	// Populated only when RunVirtV2v was true and the pass succeeded.
	V2VOSInfo *OSInfo `json:"v2v_os_info,omitempty"`
}

// OSInfo contains operating system metadata without nested collections
type OSInfo struct {
	Name              string `json:"name,omitempty"`
	Distro            string `json:"distro,omitempty"`
	MajorVersion      string `json:"major_version,omitempty"`
	MinorVersion      string `json:"minor_version,omitempty"`
	Architecture      string `json:"architecture,omitempty"`
	Hostname          string `json:"hostname,omitempty"`
	Product           string `json:"product,omitempty"`
	Root              string `json:"root,omitempty"`
	PackageFormat     string `json:"package_format,omitempty"`
	PackageManagement string `json:"package_management,omitempty"`
	OSInfo            string `json:"osinfo,omitempty"`
}

// CheckSelection carries optional per-run inspection toggles for the internal
// detect path. Public callers use DetectParams; this is the internal seam.
type CheckSelection struct {
	RunVirtV2v bool
}

// Detect executes validation checks on a VM snapshot
// When RunVirtV2v is false, an empty checkTypes runs all standard checks;
// otherwise, only the specified checks are executed.
// When RunVirtV2v is true, only virt-v2v-inspector runs and checkTypes is ignored.
func (r *Detector) Detect(params DetectParams, checkTypes ...checks.CheckType) (*DetectResult, error) {
	// Validate required parameters
	if params.Ctx == nil {
		return nil, fmt.Errorf("params.Ctx is required")
	}
	if params.VMMoref == "" {
		return nil, fmt.Errorf("params.VMMoref is required")
	}
	if params.SnapshotMoref == "" {
		return nil, fmt.Errorf("params.SnapshotMoref is required")
	}

	// Get snapshot disk info from vSphere
	diskInfo, err := r.getSnapshotDiskInfo(params.Ctx, params.VMMoref, params.SnapshotMoref)
	if err != nil {
		return nil, fmt.Errorf("failed to get snapshot disk info: %w", err)
	}

	return r.detectWithDiskInfo(params.Ctx, params.VMMoref, params.SnapshotMoref, diskInfo, CheckSelection{RunVirtV2v: params.RunVirtV2v}, checkTypes...)
}

// detectWithDiskInfo runs either the standard checks or the
// virt-v2v-inspector dry-run using pre-fetched disk info. It is the
// internal seam that keeps the public Detect signature unchanged while
// remaining directly testable.
//
// When RunVirtV2v is true, ONLY the virt-v2v-inspector dry-run runs — the
// standard virt-inspector and checks (fstab, disk access) are skipped because
// the two tracks are independent: separate endpoints, pools, and user actions.
func (r *Detector) detectWithDiskInfo(ctx context.Context, vmMoref, snapshotMoref string, diskInfo *types.SnapshotDiskInfo, sel CheckSelection, checkTypes ...checks.CheckType) (*DetectResult, error) {
	if sel.RunVirtV2v {
		return r.detectV2VOnly(ctx, vmMoref, snapshotMoref, diskInfo)
	}
	return r.detectStandard(ctx, vmMoref, snapshotMoref, diskInfo, checkTypes...)
}

// detectStandard runs virt-inspector and the standard checks (fstab, disk access).
func (r *Detector) detectStandard(ctx context.Context, vmMoref, snapshotMoref string, diskInfo *types.SnapshotDiskInfo, checkTypes ...checks.CheckType) (*DetectResult, error) {
	inspectorData, err := r.inspector.InspectWithVirt(ctx, vmMoref, snapshotMoref, diskInfo)
	if err != nil {
		return nil, fmt.Errorf("failed to get inspection data: %w", err)
	}

	checksToRun := checkTypes
	if len(checksToRun) == 0 {
		checksToRun = checks.AllCheckTypes()
	}

	inspectionParams := internalchecks.InspectionParams{
		Ctx:           ctx,
		VMMoref:       vmMoref,
		SnapshotMoref: snapshotMoref,
		DiskInfo:      diskInfo,
		Inspector:     r.inspector,
	}

	results := make([]checks.CheckResult, 0, len(checksToRun))
	allConcerns := []checks.Concern{}
	allPassed := true

	for _, checkType := range checksToRun {
		// virt-v2v-inspector is the expensive final preflight. Do not start it
		// after an earlier check has already found a blocking concern.
		if checkType == checks.CheckTypeVirtV2VInspector && !allPassed {
			if r.logger != nil {
				r.logger.Info("Skipping virt-v2v-inspector because an earlier check failed")
			}
			continue
		}

		var check internalchecks.Check
		var result checks.CheckResult

		switch checkType {
		case checks.CheckTypeFstab:
			check = internalchecks.NewFstabCheck()
		case checks.CheckTypeDiskAccess:
			check = internalchecks.NewDiskAccessCheck()
		case checks.CheckTypeBSOD:
			check = internalchecks.NewBSODCheck()
		case checks.CheckTypeVirtV2VInspector:
			check = internalchecks.NewVirtV2VInspectorCheck()
		default:
			continue
		}

		checkResult := check.Run(inspectionParams)
		if checkResult.CheckType == checks.CheckTypeNotApplicable {
			continue
		}

		result = checks.CheckResult{
			CheckType: checkType,
			Passed:    checkResult.Passed,
			Concerns:  checkResult.Concerns,
			Error:     checkResult.Error,
		}

		results = append(results, result)
		allConcerns = append(allConcerns, result.Concerns...)

		if !result.Passed {
			allPassed = false
		}
	}

	var osInfo *OSInfo
	var applications []types.Application
	var filesystems []types.Filesystem
	var mountpoints []types.Mountpoint

	if inspectorData != nil && len(inspectorData.Operatingsystems) > 0 {
		os := inspectorData.Operatingsystems[0]
		osInfo = &OSInfo{
			Name:              os.Name,
			Distro:            os.Distro,
			MajorVersion:      os.MajorVersion,
			MinorVersion:      os.MinorVersion,
			Architecture:      os.Architecture,
			Hostname:          os.Hostname,
			Product:           os.Product,
			Root:              os.Root,
			PackageFormat:     os.PackageFormat,
			PackageManagement: os.PackageManagement,
			OSInfo:            os.OSInfo,
		}

		if len(os.Applications.Application) > 0 {
			applications = os.Applications.Application
		}
		if len(os.Filesystems.Filesystem) > 0 {
			filesystems = os.Filesystems.Filesystem
		}
		if len(os.Mountpoints.Mountpoint) > 0 {
			mountpoints = os.Mountpoints.Mountpoint
		}
	}

	return &DetectResult{
		Results:      results,
		AllConcerns:  allConcerns,
		Passed:       allPassed,
		OSInfo:       osInfo,
		Applications: applications,
		Filesystems:  filesystems,
		Mountpoints:  mountpoints,
	}, nil
}

// detectV2VOnly runs only the virt-v2v-inspector dry-run, without the standard
// virt-inspector or checks. The two tracks are independent: v2v does not need
// virt-inspector data, and its concerns should not include standard check results.
func (r *Detector) detectV2VOnly(ctx context.Context, vmMoref, snapshotMoref string, diskInfo *types.SnapshotDiskInfo) (*DetectResult, error) {
	result := &DetectResult{Passed: true}

	v2vData, v2vErr := r.inspector.InspectWithVirtV2v(ctx, vmMoref, snapshotMoref, diskInfo, r.sslVerify)
	if v2vErr != nil {
		result.AllConcerns = append(result.AllConcerns, checks.Concern{
			ID:       "virt-v2v-dry-run-failed",
			Category: checks.ConcernCategoryCritical,
			Label:    "virt-v2v dry-run failed",
			Message:  fmt.Sprintf("virt-v2v-inspector dry-run failed: %v", v2vErr),
		})
		result.Passed = false
	} else {
		result.V2VOSInfo = osInfoFromV2V(v2vData)
	}

	return result, nil
}

// osInfoFromV2V maps the single OS in a virt-v2v-inspector result to *OSInfo.
// virt-v2v XML reports one OS (not a list) and has no hostname field.
func osInfoFromV2V(x *types.VirtV2VInspectorXML) *OSInfo {
	if x == nil {
		return nil
	}
	os := x.OS
	return &OSInfo{
		Name:              os.Name,
		Distro:            os.Distro,
		MajorVersion:      os.MajorVersion,
		MinorVersion:      os.MinorVersion,
		Architecture:      os.Arch,
		Product:           os.ProductName,
		Root:              os.Root,
		PackageFormat:     os.PackageFormat,
		PackageManagement: os.PackageManagement,
		OSInfo:            os.Osinfo,
	}
}

// ExtractGuestFile copies a file from the guest VM disk to a host directory.
// rootDevice is the guest partition device (e.g., "/dev/sda2") from virt-inspector.
func (r *Detector) ExtractGuestFile(
	ctx context.Context,
	vmMoref string,
	snapshotMoref string,
	diskInfo *types.SnapshotDiskInfo,
	guestPath string,
	destDir string,
	rootDevice string,
) error {
	return r.inspector.ExtractFileFromGuest(ctx, vmMoref, snapshotMoref, diskInfo, guestPath, destDir, rootDevice)
}

// getSnapshotDiskInfo queries vSphere for snapshot disk information
func (r *Detector) getSnapshotDiskInfo(ctx context.Context, vmMoref, snapshotMoref string) (*types.SnapshotDiskInfo, error) {
	// Build TLS config from credentials
	tlsConfig, err := tlsconfig.FromCredentials(r.credentials, r.logger)
	if err != nil {
		return nil, fmt.Errorf("invalid TLS configuration: %w", err)
	}

	// Create vSphere client with TLS configuration
	vsphereClient, err := vsphere.NewClient(
		ctx,
		r.credentials.VCenterURL,
		r.credentials.Username,
		r.credentials.Password,
		tlsConfig,
		r.logger,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to vSphere: %w", err)
	}
	defer vsphereClient.Close()

	// Get snapshot disk info
	info, err := vsphereClient.GetSnapshotDiskInfo(ctx, vmMoref, snapshotMoref)
	if err != nil {
		return nil, err
	}

	// Convert internal type to public type
	return &types.SnapshotDiskInfo{
		VMMoref:             info.VMMoref,
		VMName:              info.VMName,
		SnapshotMoref:       info.SnapshotMoref,
		DiskPaths:           nil, // Library queries these internally
		BaseDiskPaths:       nil, // Library queries these internally
		ComputeResourcePath: info.ComputeResourcePath,
	}, nil
}

// DetectLocalParams specifies locally-mounted disk paths for inspection
type DetectLocalParams struct {
	Ctx       context.Context
	DiskPaths []string // e.g. ["/hyperv/vm/disk.vhdx"]
	Formats   []string // e.g. ["vhdx"] or ["vpc"] (maps to qemu format names)
}

// DetectLocal runs checks on locally-mounted disk files using virt-inspector
// directly. Used for Hyper-V cold preflight.
func (r *Detector) DetectLocal(params DetectLocalParams) (*DetectResult, error) {
	if params.Ctx == nil {
		return nil, fmt.Errorf("params.Ctx is required")
	}
	if len(params.DiskPaths) == 0 {
		return nil, fmt.Errorf("at least one disk path is required")
	}

	args := localInspectorArgs(params.DiskPaths, params.Formats)

	// Run virt-inspector on the local disk(s) and parse output
	inspectorData, err := r.inspector.InspectLocal(params.Ctx, args)
	if err != nil {
		return nil, fmt.Errorf("local disk inspection failed: %w", err)
	}

	// For local inspection we already have the data, run validations directly
	// rather than through InspectWithVirt.
	results := make([]checks.CheckResult, 0, 2)
	allConcerns := []checks.Concern{}
	allPassed := true

	// DiskAccess: if InspectLocal succeeded, disk is accessible
	diskAccessResult := checks.CheckResult{
		CheckType: checks.CheckTypeDiskAccess,
		Passed:    true,
	}
	results = append(results, diskAccessResult)

	// Fstab: validate using the inspection data we already have
	fstabResult := internalchecks.ValidateMigrateableFstab(inspectorData)
	fstabCheckResult := checks.CheckResult{
		CheckType: checks.CheckTypeFstab,
		Passed:    fstabResult.Passed,
		Concerns:  fstabResult.Concerns,
		Error:     fstabResult.Error,
	}
	results = append(results, fstabCheckResult)
	allConcerns = append(allConcerns, fstabCheckResult.Concerns...)
	if !fstabCheckResult.Passed {
		allPassed = false
	}

	// Extract OS info from inspection data
	var osInfo *OSInfo
	var applications []types.Application
	var filesystems []types.Filesystem
	var mountpoints []types.Mountpoint

	if inspectorData != nil && len(inspectorData.Operatingsystems) > 0 {
		os := inspectorData.Operatingsystems[0]
		osInfo = &OSInfo{
			Name:              os.Name,
			Distro:            os.Distro,
			MajorVersion:      os.MajorVersion,
			MinorVersion:      os.MinorVersion,
			Architecture:      os.Architecture,
			Hostname:          os.Hostname,
			Product:           os.Product,
			Root:              os.Root,
			PackageFormat:     os.PackageFormat,
			PackageManagement: os.PackageManagement,
			OSInfo:            os.OSInfo,
		}
		if len(os.Applications.Application) > 0 {
			applications = os.Applications.Application
		}
		if len(os.Filesystems.Filesystem) > 0 {
			filesystems = os.Filesystems.Filesystem
		}
		if len(os.Mountpoints.Mountpoint) > 0 {
			mountpoints = os.Mountpoints.Mountpoint
		}
	}

	return &DetectResult{
		Results:      results,
		AllConcerns:  allConcerns,
		Passed:       allPassed,
		OSInfo:       osInfo,
		Applications: applications,
		Filesystems:  filesystems,
		Mountpoints:  mountpoints,
	}, nil
}

// DetectNBDParams specifies caller-owned NBD URLs.
type DetectNBDParams struct {
	Ctx             context.Context
	NBDURLs         []string
	TLSCertificates string // required for nbds://
}

// DetectNBD inspects pre-existing NBD exports. nbds:// is proxied via nbdkit-nbd.
func (r *Detector) DetectNBD(params DetectNBDParams) (*DetectResult, error) {
	if params.Ctx == nil {
		return nil, fmt.Errorf("params.Ctx is required")
	}
	if len(params.NBDURLs) == 0 {
		return nil, fmt.Errorf("at least one NBD URL is required")
	}
	urls, closer, err := inspection.ResolveNBDURLsForInspector(params.Ctx, params.NBDURLs, params.TLSCertificates, r.logger)
	if err != nil {
		return nil, err
	}
	defer closer()
	formats := make([]string, len(urls))
	for i := range formats {
		formats[i] = "raw"
	}
	return r.DetectLocal(DetectLocalParams{Ctx: params.Ctx, DiskPaths: urls, Formats: formats})
}

// localInspectorArgs builds virt-inspector disk args. --format must precede
// its matching -a so qemu opens VHD/VHDX with the right driver.
func localInspectorArgs(diskPaths, formats []string) []string {
	var args []string
	for i, diskPath := range diskPaths {
		if i < len(formats) && formats[i] != "" {
			args = append(args, "--format="+formats[i])
		}
		args = append(args, "-a", diskPath)
	}
	return args
}
