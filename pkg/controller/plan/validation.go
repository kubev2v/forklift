package plan

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	k8snet "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	apisplan "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	refapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	"github.com/kubev2v/forklift/pkg/controller/copyappliance"
	"github.com/kubev2v/forklift/pkg/controller/plan/adapter"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	modelbase "github.com/kubev2v/forklift/pkg/controller/provider/model/base"
	model "github.com/kubev2v/forklift/pkg/controller/provider/model/ocp"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	"github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/validation"
	libaap "github.com/kubev2v/forklift/pkg/lib/aap"
	ocp "github.com/kubev2v/forklift/pkg/lib/client/openshift"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libref "github.com/kubev2v/forklift/pkg/lib/ref"
	vmwtvalidator "github.com/kubev2v/forklift/pkg/provider/vmwaretemplate/controller/validator"
	"github.com/kubev2v/forklift/pkg/settings"
	"github.com/kubev2v/forklift/pkg/templateutil"
	batchv1 "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Types
const (
	WarmMigrationNotReady           = "WarmMigrationNotReady"
	MigrationTypeNotValid           = "MigrationTypeNotValid"
	NamespaceNotValid               = "NamespaceNotValid"
	TransferNetNotValid             = "TransferNetworkNotValid"
	TransferNetMissingDefaultRoute  = "TransferNetworkMissingDefaultRoute"
	NetRefNotValid                  = "NetworkMapRefNotValid"
	NetMapNotReady                  = "NetworkMapNotReady"
	NetMapPreservingIPsOnPodNetwork = "NetMapPreservingIPsOnPodNetwork"
	DsMapNotReady                   = "StorageMapNotReady"
	DsRefNotValid                   = "StorageRefNotValid"
	OffloadProvidersDisagree        = "OffloadProvidersDisagree"
	VMRefNotValid                   = "VMRefNotValid"
	VMNotFound                      = "VMNotFound"
	VMInstanceTypeNotFound          = "VMInstanceTypeNotFound"
	VMPreferenceNotFound            = "VMPreferenceNotFound"
	VMAlreadyExists                 = "VMAlreadyExists"
	VMNetworksNotMapped             = "VMNetworksNotMapped"
	VMStorageNotMapped              = "VMStorageNotMapped"
	VMStorageNotSupported           = "VMStorageNotSupported"
	VMMultiplePodNetworkMappings    = "VMMultiplePodNetworkMappings"
	VMMissingGuestIPs               = "VMMissingGuestIPs"
	VMIpNotMatchingUdnSubnet        = "VMIpNotMatchingUdnSubnet"
	VMMissingChangedBlockTracking   = "VMMissingChangedBlockTracking"
	CopyApplianceTemplateNotReady   = "CopyApplianceTemplateNotReady"
	VMHasSnapshots                  = "VMHasSnapshots"
	VMConsolidationNeeded           = "VMConsolidationNeeded"
	HostNotReady                    = "HostNotReady"
	DuplicateVM                     = "DuplicateVM"
	SharedDisks                     = "SharedDisks"
	SharedWarnDisks                 = "SharedWarnDisks"
	ExcludeWarnDisks                = "ExcludeWarnDisks"
	NameNotValid                    = "TargetNameNotValid"
	HookNotValid                    = "HookNotValid"
	HookNotReady                    = "HookNotReady"
	HookStepNotValid                = "HookStepNotValid"
	Executing                       = "Executing"
	Succeeded                       = "Succeeded"
	Failed                          = "Failed"
	Canceled                        = "Canceled"
	ConversionHasWarnings           = "ConversionHasWarnings"
	InspectionHasConcerns           = "InspectionHasConcerns"
	Deleted                         = "Deleted"
	Paused                          = "Paused"
	Archived                        = "Archived"
	InvalidDiskSizes                = "InvalidDiskSizes"
	MacConflicts                    = "MacConflicts"
	MissingPvcForOnlyConversion     = "MissingPvcForOnlyConversion"
	LuksAndClevisIncompatibility    = "LuksAndClevisIncompatibility"
	UnsupportedUdn                  = "UnsupportedUserDefinedNetwork"
	unsupportedVersion              = "UnsupportedVersion"
	VDDKInvalid                     = "VDDKInvalid"
	ValidatingVDDK                  = "ValidatingVDDK"
	VDDKInitImageNotReady           = "VDDKInitImageNotReady"
	VDDKInitImageUnavailable        = "VDDKInitImageUnavailable"
	UnsupportedOVFExportSource      = "UnsupportedOVFExportSource"
	VMPowerStateUnsupported         = "VMPowerStateUnsupported"
	VMMigrationTypeUnsupported      = "VMMigrationTypeUnsupported"
	GuestToolsIssue                 = "GuestToolsIssue"
	VDDKAndOffloadMixedUsage        = "VDDKAndOffloadMixedUsage"
	ServiceAccountNotValid          = "ServiceAccountNotValid"
	HookServiceAccountNotValid      = "HookServiceAccountNotValid"
	RestrictedPodSecurity           = "RestrictedPodSecurity"
	NetMapDestinationNADNotValid    = "NetMapDestinationNADNotValid"
	VMCriticalConcerns              = "VMCriticalConcerns"
	RDMDiskWarning                  = "RDMDiskWarning"
	IndependentDiskWarning          = "IndependentDiskWarning"
	ExcludeDisks                    = "ExcludeDisks"
	VolumesNotExportable            = "VolumesNotExportable"
	// NetAppShift (Advisory) reports whether the plan's storage map uses a NetApp Shift/Trident class.
	NetAppShift = "NetAppShift"
	// NetAppShiftWarmNotSupported (Critical) blocks warm migration when the storage map uses NetApp Shift.
	NetAppShiftWarmNotSupported = "NetAppShiftWarmNotSupported"
	// NetAppShiftDatastoreNASMissing (Critical) blocks when a disk maps to NetApp Shift but the source
	// datastore lacks NAS export details in inventory (required for MTV annotations).
	NetAppShiftDatastoreNASMissing = "NetAppShiftDatastoreNASMissing"
	// NfsOffloadDiskNotNFS (Critical) blocks when a disk maps to the NFS offload plugin
	// but its source datastore is not NFS.
	NfsOffloadDiskNotNFS = "NfsOffloadDiskNotNFS"
	// XcopyOffloadDiskNotVMFS (Critical) blocks when a disk maps to the XCOPY offload plugin
	// but its source datastore is NFS.
	XcopyOffloadDiskNotVMFS = "XcopyOffloadDiskNotVMFS"
	ConversionResumable     = "ConversionResumable"
	// PreCopyRequiresBlockStorage (Critical) blocks Hyper-V preCopySourceDisks when a mapped
	// destination StorageClass has no Block claim property on its CDI StorageProfile.
	PreCopyRequiresBlockStorage = "PreCopyRequiresBlockStorage"
	// NicMacAddressFlagsConflict (Critical) blocks when both skipNicMacAddress
	// and regenerateNicMacAddress are set on the plan.
	NicMacAddressFlagsConflict = "NicMacAddressFlagsConflict"
	// RegenerateNicMacRequiresConversion (Critical) blocks regenerateNicMacAddress
	// with skipGuestConversion (RawCopy) because guest remap needs conversion.
	RegenerateNicMacRequiresConversion = "RegenerateNicMacRequiresConversion"
	// RegenerateNicMacUnsupportedUdn (Critical) blocks regenerateNicMacAddress when
	// the destination is a primary UDN without MAC pinning support.
	RegenerateNicMacUnsupportedUdn = "RegenerateNicMacUnsupportedUdn"
	// RegenerateNicMacUnsupportedProvider (Critical) blocks regenerateNicMacAddress
	// for source providers that do not implement MAC regeneration.
	RegenerateNicMacUnsupportedProvider = "RegenerateNicMacUnsupportedProvider"
)

// Categories
const (
	Required = libcnd.Required
	Advisory = libcnd.Advisory
	Critical = libcnd.Critical
	Error    = libcnd.Error
	Warn     = libcnd.Warn
)

// Network types
const (
	Pod     = "pod"
	Multus  = "multus"
	Ignored = "ignored"
)

// Reasons
const (
	Started                     = "Started"
	NotSet                      = "NotSet"
	NotFound                    = "NotFound"
	NotUnique                   = "NotUnique"
	NotSupported                = "NotSupported"
	Ambiguous                   = "Ambiguous"
	NotValid                    = "NotValid"
	Modified                    = "Modified"
	UserRequested               = "UserRequested"
	InMaintenanceMode           = "InMaintenanceMode"
	MissingGuestInfo            = "MissingGuestInformation"
	MissingChangedBlockTracking = "MissingChangedBlockTracking"
	ConsolidationNeeded         = "ConsolidationNeeded"
)

// Statuses
const (
	True  = libcnd.True
	False = libcnd.False
)

const (
	Shareable = "shareable"
)

// Validate the plan resource.
func (r *Reconciler) validate(plan *api.Plan) error {
	// Provider.
	pv := validation.ProviderPair{Client: r}
	conditions, err := pv.Validate(plan.Spec.Provider)
	if err != nil {
		return liberr.Wrap(err)
	}

	plan.Status.SetCondition(conditions.List...)
	if plan.Status.HasCondition(validation.SourceProviderNotReady) {
		return nil
	}

	plan.Provider.Source = pv.Referenced.Source
	plan.Provider.Destination = pv.Referenced.Destination

	if err = r.ensureSecretForProvider(plan); err != nil {
		return err
	}

	if err = r.validateTargetNamespace(plan); err != nil {
		return err
	}

	r.validateNicMacAddressFlags(plan)
	r.validateRegenerateNicMacAddress(plan)
	r.validateRegenerateNicMacProvider(plan)

	if err = r.validateNetworkMap(plan); err != nil {
		return err
	}

	if err = r.validateStorageMap(plan); err != nil {
		return err
	}

	// If critical conditions were found (e.g. missing network/storage maps),
	// context may not be available, skip the validations that require context.
	// The blocker conditions have already been set, reconciler will not try to execute the plan.
	if plan.Status.HasBlockerCondition() {
		return nil
	}

	var ctx *plancontext.Context
	ctx, err = plancontext.New(r, plan, r.Log)
	if err != nil {
		return err
	}

	if err = r.validateUserDefinedNetwork(ctx); err != nil {
		return err
	}

	if err = r.validateRegenerateNicMacUdn(plan); err != nil {
		return err
	}

	err = r.validateNetAppShift(ctx)
	if err != nil {
		return err
	}

	if err = r.validateWarmMigration(ctx); err != nil {
		return err
	}

	if err = r.validateCopyAppliance(ctx); err != nil {
		return err
	}

	if err = r.validateMigrationType(ctx); err != nil {
		return err
	}

	if err = r.validateVM(plan, ctx); err != nil {
		return err
	}

	if err = r.validateTransferNetwork(plan); err != nil {
		return err
	}

	if err = r.validateServiceAccount(plan); err != nil {
		return err
	}

	if err = r.validateHooks(plan); err != nil {
		return err
	}

	if err = r.validateVddkImage(plan); err != nil {
		return err
	}

	// Validate version only if migration is OCP to OCP
	if err = r.validateOpenShiftVersion(plan); err != nil {
		return err
	}

	// Validate volume name template
	if err = r.validateVolumeNameTemplate(plan); err != nil {
		return err
	}

	// Validate network name template
	if err = r.validateNetworkNameTemplate(plan); err != nil {
		return err
	}

	// Validate SSH readiness for plans using xcopy with SSH-enabled providers
	if err = r.validateSSHReadiness(plan); err != nil {
		return err
	}

	// Validate ESXi host credentials for plans using xcopy with the api clone method
	if err = r.validateHostCredentials(ctx); err != nil {
		return err
	}

	// Validate conversion temp storage configuration
	if err = r.validateConversionTempStorage(plan); err != nil {
		return err
	}

	if err = r.validatePreCopySourceDisks(ctx); err != nil {
		return err
	}

	// Validate pod security policies (non-blocking warning)
	if err = r.validatePodSecurity(plan); err != nil {
		// Log error but don't block validation
		r.Log.V(1).Info("Failed to validate pod security policies", "error", err)
	}

	return nil
}

func (r *Reconciler) validateVolumeNameTemplate(plan *api.Plan) error {
	if err := r.IsValidVolumeNameTemplate(plan.Spec.VolumeNameTemplate); err != nil {
		invalidPVCNameTemplate := libcnd.Condition{
			Type:     NotValid,
			Status:   True,
			Category: api.CategoryCritical,
			Message:  "Volume name template is invalid.",
			Items:    []string{},
		}

		plan.Status.SetCondition(invalidPVCNameTemplate)

		r.Log.Info("Volume name template is invalid", "error", err.Error(), "plan", plan.Name, "namespace", plan.Namespace)
	}

	return nil
}

func (r *Reconciler) validateNetworkNameTemplate(plan *api.Plan) error {
	if err := r.IsValidNetworkNameTemplate(plan.Spec.NetworkNameTemplate); err != nil {
		invalidPVCNameTemplate := libcnd.Condition{
			Type:     NotValid,
			Status:   True,
			Category: api.CategoryCritical,
			Message:  "Network name template is invalid.",
			Items:    []string{},
		}

		plan.Status.SetCondition(invalidPVCNameTemplate)

		r.Log.Info("Network name template is invalid", "error", err.Error(), "plan", plan.Name, "namespace", plan.Namespace)
	}

	return nil
}

func (r *Reconciler) validateOpenShiftVersion(plan *api.Plan) error {
	source := plan.Provider.Source
	if source == nil {
		return nil
	}

	destination := plan.Provider.Destination
	if destination == nil {
		return nil
	}

	if source.Type() == api.OpenShift && destination.Type() == api.OpenShift {
		unsupportedVersion := libcnd.Condition{
			Type:     unsupportedVersion,
			Status:   True,
			Reason:   NotSupported,
			Category: api.CategoryCritical,
			Message:  "Source version is not supported.",
			Items:    []string{},
		}

		restCfg := ocp.RestCfg(source, plan.Secret)
		clientset, err := kubernetes.NewForConfig(restCfg)
		if err != nil {
			return liberr.Wrap(err)
		}

		err = r.checkOCPVersion(clientset)
		if err != nil {
			r.Log.Error(err, "check ocp version failed", "plan", plan)
			plan.Status.SetCondition(unsupportedVersion)
		}
	}

	return nil
}

func (r *Reconciler) ensureSecretForProvider(plan *api.Plan) error {
	if plan.Provider.Source != nil &&
		plan.Secret == nil &&
		!plan.Provider.Source.IsHost() {
		err := r.setupSecret(plan)
		if err != nil {
			return err
		}
	}

	return nil
}

// validatePreCopySourceDisks requires mapped destination StorageClasses to support Block
// volume mode when Hyper-V preCopySourceDisks is enabled (blank Block DataVolumes).
func (r *Reconciler) validatePreCopySourceDisks(ctx *plancontext.Context) error {
	plan := ctx.Plan
	if !plan.Spec.PreCopySourceDisks || !plan.IsSourceProviderHyperV() || plan.Map.Storage == nil {
		return nil
	}
	seen := map[string]bool{}
	var unsupported []string
	for _, pair := range plan.Map.Storage.Spec.Map {
		sc := pair.Destination.StorageClass
		if sc == "" || seen[sc] {
			continue
		}
		seen[sc] = true
		supports, err := storageProfileSupportsBlock(ctx.Destination.Client, sc)
		if err != nil {
			if k8serr.IsNotFound(err) {
				unsupported = append(unsupported, fmt.Sprintf("%s (StorageProfile not found)", sc))
				continue
			}
			return liberr.Wrap(err, "check StorageProfile for Block support", "storageClass", sc)
		}
		if !supports {
			unsupported = append(unsupported, sc)
		}
	}
	if len(unsupported) == 0 {
		return nil
	}
	plan.Status.SetCondition(libcnd.Condition{
		Type:     PreCopyRequiresBlockStorage,
		Status:   True,
		Category: api.CategoryCritical,
		Reason:   NotSupported,
		Message: fmt.Sprintf(
			"preCopySourceDisks requires destination StorageClass(es) that support Block volume mode, not supported: %s",
			strings.Join(unsupported, ", ")),
		Items: unsupported,
	})
	return nil
}

// storageProfileSupportsBlock is true when the CDI StorageProfile for the StorageClass
// advertises at least one ClaimPropertySet with VolumeMode=Block.
func storageProfileSupportsBlock(c client.Client, storageClassName string) (bool, error) {
	sp := &cdi.StorageProfile{}
	err := c.Get(context.TODO(), client.ObjectKey{Name: storageClassName}, sp)
	if err != nil {
		return false, err
	}
	for _, cps := range sp.Status.ClaimPropertySets {
		if cps.VolumeMode != nil && *cps.VolumeMode == core.PersistentVolumeBlock {
			return true, nil
		}
	}
	return false, nil
}

// validateNetAppShift checks plan-level NetApp Shift constraints (warm migration blocker)
// and returns whether the plan uses Shift storage so callers can pass the flag forward.
func (r *Reconciler) validateNetAppShift(ctx *plancontext.Context) (err error) {
	plan := ctx.Plan
	src := plan.Provider.Source
	if src == nil || src.Type() != api.VSphere || plan.Map.Storage == nil {
		return nil
	}
	shift, err := plan.Map.Storage.HasNetAppShiftDestination(ctx.Destination.Client)
	if err != nil {
		return liberr.Wrap(err, "check NetApp Shift storage")
	}
	plan.Status.NetAppShiftDestination = shift
	if !shift {
		return nil
	}
	if plan.IsWarm() {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     NetAppShiftWarmNotSupported,
			Status:   True,
			Category: api.CategoryCritical,
			Reason:   NotSupported,
			Message:  "NetApp Shift/Trident destination storage is not supported for warm migration. Use a cold migration plan, or map disks to a non-Shift StorageClass.",
		})
	}
	return nil
}

// hasShiftDiskMissingNAS checks whether any Shift-mapped disk on the VM lacks NAS export
// details on its backing datastore. Returns true on the first missing entry found.
func hasShiftDiskMissingNAS(vm *vsphere.VM, storageMap *api.StorageMap, inventory web.Client, destClient client.Client) (string, error) {
	for _, disk := range vm.SortedDisksAsVmware() {
		pair, found := storageMap.FindStorage(disk.Datastore.ID)
		if !found {
			continue
		}
		diskShift, err := pair.Destination.IsNetAppShiftStorageClass(destClient)
		if err != nil {
			return "", err
		}
		if !diskShift {
			continue
		}
		ds := &vsphere.Datastore{}
		if err := inventory.Find(ds, refapi.Ref{ID: disk.Datastore.ID}); err != nil {
			return "", liberr.Wrap(err, "datastore", disk.Datastore.ID)
		}
		nfsServer := ds.NasRemoteHost
		if hn := len(ds.NasRemoteHostNames); hn > 0 {
			nfsServer = ds.NasRemoteHostNames[hn-1]
		}
		if ds.NasRemotePath == "" || nfsServer == "" {
			label := ds.Name
			if label == "" {
				label = disk.Datastore.ID
			}
			return label, nil
		}
	}
	return "", nil
}

// hasNfsOffloadDiskNotNFS returns the label of the first datastore mapped to the NFS
// offload plugin that is not NFS. The array file copy cannot read any other datastore.
func hasNfsOffloadDiskNotNFS(vm *vsphere.VM, storageMap *api.StorageMap, inventory web.Client) (string, error) {
	for _, disk := range vm.SortedDisksAsVmware() {
		pair, found := storageMap.FindStorage(disk.Datastore.ID)
		if !found {
			continue
		}
		if pair.OffloadPlugin == nil || pair.OffloadPlugin.VSphereNfsCopyPluginConfig == nil {
			continue
		}
		ds := &vsphere.Datastore{}
		if err := inventory.Find(ds, refapi.Ref{ID: disk.Datastore.ID}); err != nil {
			return "", liberr.Wrap(err, "datastore", disk.Datastore.ID)
		}
		// Only a NAS datastore carries an export, so these are empty for VMFS and VVol.
		if ds.NasRemotePath == "" && ds.NasRemoteHost == "" && len(ds.NasRemoteHostNames) == 0 {
			label := ds.Name
			if label == "" {
				label = disk.Datastore.ID
			}
			return label, nil
		}
	}
	return "", nil
}

// hasXcopyOffloadDiskNotVMFS returns the label of the first datastore mapped to the XCOPY
// offload plugin that is NFS. The clone resolves initiators from the source VMFS extent.
func hasXcopyOffloadDiskNotVMFS(vm *vsphere.VM, storageMap *api.StorageMap, inventory web.Client) (string, error) {
	for _, disk := range vm.SortedDisksAsVmware() {
		pair, found := storageMap.FindStorage(disk.Datastore.ID)
		if !found {
			continue
		}
		if pair.OffloadPlugin == nil || pair.OffloadPlugin.VSphereXcopyPluginConfig == nil {
			continue
		}
		ds := &vsphere.Datastore{}
		if err := inventory.Find(ds, refapi.Ref{ID: disk.Datastore.ID}); err != nil {
			return "", liberr.Wrap(err, "datastore", disk.Datastore.ID)
		}
		// Only a NAS datastore carries an export, so these are empty for VMFS and VVol.
		if ds.NasRemotePath != "" || ds.NasRemoteHost != "" || len(ds.NasRemoteHostNames) > 0 {
			label := ds.Name
			if label == "" {
				label = disk.Datastore.ID
			}
			return label, nil
		}
	}
	return "", nil
}

// Validate that warm migration is supported from the source provider.
func planUsesCopyAppliance(plan *api.Plan) bool {
	return settings.Settings.EnabledForPlan(plan)
}

func (r *Reconciler) validateCopyAppliance(ctx *plancontext.Context) error {
	plan := ctx.Plan
	if !planUsesCopyAppliance(plan) {
		return nil
	}

	provider := plan.Provider.Source
	if provider == nil {
		return nil
	}
	if _, err := copyappliance.GetDatacenter(provider); err != nil {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     validation.SourceProviderNotValid,
			Status:   True,
			Category: api.CategoryCritical,
			Reason:   NotSet,
			Message:  err.Error(),
		})
		//nolint:nilerr
		return nil
	}
	copyApplianceTemplate, err := copyApplianceTemplateForProvider(r.Client, provider)
	if err != nil {
		if k8serr.IsNotFound(err) {
			plan.Status.SetCondition(libcnd.Condition{
				Type:     CopyApplianceTemplateNotReady,
				Status:   True,
				Category: api.CategoryCritical,
				Reason:   NotFound,
				Message:  fmt.Sprintf("No copy appliance template was found for provider %q.", provider.Name),
			})
			return nil
		}
		return err
	}
	if copyApplianceTemplate.Status.Phase != api.CopyApplianceTemplatePhaseSucceeded {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     CopyApplianceTemplateNotReady,
			Status:   True,
			Category: api.CategoryCritical,
			Reason:   NotValid,
			Message:  fmt.Sprintf("Copy appliance template %q is not ready (phase=%s).", copyApplianceTemplate.Name, copyApplianceTemplate.Status.Phase),
		})
	}

	return nil
}

func (r *Reconciler) validateWarmMigration(ctx *plancontext.Context) (err error) {
	if !ctx.Plan.IsWarm() {
		return
	}
	provider := ctx.Plan.Provider.Source
	if provider == nil {
		return nil
	}
	pAdapter, err := adapter.New(provider)
	if err != nil {
		return err
	}
	validator, err := pAdapter.Validator(ctx)
	if err != nil {
		return err
	}
	if !validator.WarmMigration() {
		ctx.Plan.Status.SetCondition(libcnd.Condition{
			Type:     WarmMigrationNotReady,
			Status:   True,
			Category: api.CategoryCritical,
			Reason:   NotSupported,
			Message:  "Warm migration from the source provider is not supported.",
		})
	}
	return
}

func (r *Reconciler) validateMigrationType(ctx *plancontext.Context) (err error) {
	provider := ctx.Plan.Provider.Source
	if provider == nil {
		return nil
	}
	pAdapter, err := adapter.New(provider)
	if err != nil {
		return err
	}
	validator, err := pAdapter.Validator(ctx)
	if err != nil {
		return err
	}
	if !validator.MigrationType() {
		ctx.Plan.Status.SetCondition(libcnd.Condition{
			Type:     MigrationTypeNotValid,
			Status:   True,
			Category: Critical,
			Reason:   NotSupported,
			Message:  fmt.Sprintf("`%s` migration from the source provider is not supported.", ctx.Plan.Spec.Type),
		})
	}
	// Template migration rules (vSphere-only, not combinable with warm) live
	// in the templates provider tree.
	for _, cnd := range vmwtvalidator.MigrationTypeConditions(ctx.Plan) {
		ctx.Plan.Status.SetCondition(cnd)
	}
	return
}

// Validate the target namespace.
func (r *Reconciler) validateTargetNamespace(plan *api.Plan) (err error) {
	newCnd := libcnd.Condition{
		Type:     NamespaceNotValid,
		Status:   True,
		Category: api.CategoryCritical,
		Message:  "Target namespace is not valid.",
	}
	if plan.Spec.TargetNamespace == "" {
		newCnd.Reason = NotSet
		plan.Status.SetCondition(newCnd)
		return
	}
	if len(k8svalidation.IsDNS1123Subdomain(plan.Spec.TargetNamespace)) > 0 {
		newCnd.Reason = NotValid
		plan.Status.SetCondition(newCnd)
	}
	return
}

// validateNicMacAddressFlags rejects skipNicMacAddress combined with regenerateNicMacAddress.
func (r *Reconciler) validateNicMacAddressFlags(plan *api.Plan) {
	if plan.Spec.SkipNicMacAddress && plan.Spec.RegenerateNicMacAddress {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     NicMacAddressFlagsConflict,
			Status:   True,
			Category: Critical,
			Reason:   NotValid,
			Message:  "skipNicMacAddress and regenerateNicMacAddress are mutually exclusive.",
		})
	}
}

// validateRegenerateNicMacAddress rejects RawCopy with regenerateNicMacAddress.
func (r *Reconciler) validateRegenerateNicMacAddress(plan *api.Plan) {
	if plan.Spec.RegenerateNicMacAddress && plan.Spec.SkipGuestConversion {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     RegenerateNicMacRequiresConversion,
			Status:   True,
			Category: Critical,
			Reason:   NotValid,
			Message:  "regenerateNicMacAddress requires guest conversion and cannot be used with skipGuestConversion.",
		})
	}
}

// validateRegenerateNicMacProvider rejects regenerateNicMacAddress for source
// providers that do not implement MAC regeneration.
func (r *Reconciler) validateRegenerateNicMacProvider(plan *api.Plan) {
	if !plan.Spec.RegenerateNicMacAddress || plan.Provider.Source == nil {
		return
	}
	switch plan.Provider.Source.Type() {
	case api.EC2, api.Azure:
		plan.Status.SetCondition(libcnd.Condition{
			Type:     RegenerateNicMacUnsupportedProvider,
			Status:   True,
			Category: Critical,
			Reason:   NotSupported,
			Message:  "regenerateNicMacAddress is not supported for this source provider.",
		})
	}
}

// validateRegenerateNicMacUdn rejects regenerateNicMacAddress on primary UDN
// destinations when the cluster does not support UDN MAC pinning.
func (r *Reconciler) validateRegenerateNicMacUdn(plan *api.Plan) error {
	if !plan.Spec.RegenerateNicMacAddress || settings.Settings.UdnSupportsMac {
		return nil
	}
	hasUDN, err := plan.DestinationHasUdnNetworkErr(r.Client)
	if err != nil {
		return liberr.Wrap(err)
	}
	if hasUDN {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     RegenerateNicMacUnsupportedUdn,
			Status:   True,
			Category: Critical,
			Reason:   NotSupported,
			Message:  "regenerateNicMacAddress requires UDN MAC address support.",
		})
	}
	return nil
}

// Validate unsupported User Defined Network configurations in the destination namespace.
func (r *Reconciler) validateUserDefinedNetwork(ctx *plancontext.Context) (err error) {
	nads, err := r.getDestinationNamespaceNads(ctx)
	if err != nil {
		return err
	}

	for _, nad := range nads.Items {
		var networkConfig model.NetworkConfig
		err = json.Unmarshal([]byte(nad.Spec.Config), &networkConfig)
		if err != nil {
			r.Log.Info("Skipping NAD: failed to parse network config", "namespace", nad.Namespace, "name", nad.Name, "error", err.Error())
			continue
		}
		if networkConfig.Type != model.OvnOverlayType {
			continue
		}
		if networkConfig.Topology == model.TopologyLayer3 {
			// CNV does not support l3
			ctx.Plan.Status.SetCondition(libcnd.Condition{
				Type:     UnsupportedUdn,
				Status:   True,
				Reason:   NotSupported,
				Category: api.CategoryCritical,
				Message:  "UserDefinedNetwork Layer3 is not supported, please use Layer2",
			})
		}
	}
	return
}

func (r *Reconciler) getDestinationNamespaceNads(ctx *plancontext.Context) (*k8snet.NetworkAttachmentDefinitionList, error) {
	nadList := &k8snet.NetworkAttachmentDefinitionList{}
	listOpts := []client.ListOption{
		client.InNamespace(ctx.Plan.Spec.TargetNamespace),
		client.MatchingLabels{"k8s.ovn.org/user-defined-network": ""},
	}

	err := ctx.Destination.List(context.TODO(), nadList, listOpts...)
	if err != nil {
		return nil, err
	}
	return nadList, nil
}

// Validate network mapping ref.
func (r *Reconciler) validateNetworkMap(plan *api.Plan) (err error) {
	ref := plan.Spec.Map.Network
	newCnd := libcnd.Condition{
		Type:     NetRefNotValid,
		Status:   True,
		Category: api.CategoryCritical,
		Message:  "Map.Network is not valid.",
	}
	if !libref.RefSet(&ref) {
		newCnd.Reason = NotSet
		plan.Status.SetCondition(newCnd)
		return
	}
	key := client.ObjectKey{
		Namespace: ref.Namespace,
		Name:      ref.Name,
	}
	mp := &api.NetworkMap{}
	err = r.Get(context.TODO(), key, mp)
	if k8serr.IsNotFound(err) {
		err = nil
		newCnd.Reason = NotFound
		plan.Status.SetCondition(newCnd)
		return
	}
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	if !mp.Status.HasCondition(libcnd.Ready) {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     NetMapNotReady,
			Status:   True,
			Category: api.CategoryCritical,
			Message:  "Map.Network does not have Ready condition.",
		})
	}
	// Check if we are preserving static IPs and give warning if we are mapping to Pod Network.
	// The Pod network has different subnet than the source provider so the VMs might not be accessible.
	if plan.Provider.Source != nil && plan.Provider.Source.SupportsPreserveStaticIps() && plan.Spec.PreserveStaticIPs {
		var hasMappingToPodNetwork bool
		for _, networkMap := range mp.Spec.Map {
			if networkMap.Destination.Type == Pod {
				hasMappingToPodNetwork = true
				break
			}
		}
		// The UDNs can be valid network for which there are additional validations to check the subnet ranges per VM
		if hasMappingToPodNetwork && !plan.DestinationHasUdnNetwork(r.Client) {
			plan.Status.SetCondition(libcnd.Condition{
				Type:     NetMapPreservingIPsOnPodNetwork,
				Status:   True,
				Category: api.CategoryWarn,
				Message:  "Your migration plan preserves the static IPs of VMs and uses Pod Networking target network mapping. This combination isn't supported, because VM IPs aren't preserved in Pod Networking migrations.",
			})
		}
	}

	for _, pair := range mp.Spec.Map {
		if pair.Destination.Type != Multus {
			continue
		}

		if pair.Destination.Namespace != plan.Spec.TargetNamespace &&
			pair.Destination.Namespace != core.NamespaceDefault {
			plan.Status.SetCondition(libcnd.Condition{
				Type:     NetMapDestinationNADNotValid,
				Status:   True,
				Category: api.CategoryCritical,
				Reason:   NotValid,
				Message: fmt.Sprintf(
					"Destination NAD %s/%s must be in either the target namespace (%s) or the default namespace. "+
						"Pods cannot reference network attachment definitions from other namespaces.",
					pair.Destination.Namespace,
					pair.Destination.Name,
					plan.Spec.TargetNamespace),
			})
			return
		}
	}
	plan.Map.Network = mp

	return
}

// Validate storage mapping ref.
func (r *Reconciler) validateStorageMap(plan *api.Plan) (err error) {
	ref := plan.Spec.Map.Storage
	newCnd := libcnd.Condition{
		Type:     DsRefNotValid,
		Status:   True,
		Category: api.CategoryCritical,
		Message:  "Map.Storage is not valid.",
	}
	// Ignore mapping for only conversion mode
	if plan.Spec.Type == api.MigrationOnlyConversion {
		return
	}
	if !libref.RefSet(&ref) {
		newCnd.Reason = NotSet
		plan.Status.SetCondition(newCnd)
		return
	}
	key := client.ObjectKey{
		Namespace: ref.Namespace,
		Name:      ref.Name,
	}
	mp := &api.StorageMap{}
	err = r.Get(context.TODO(), key, mp)
	if k8serr.IsNotFound(err) {
		err = nil
		newCnd.Reason = NotFound
		plan.Status.SetCondition(newCnd)
		return
	}
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	if !mp.Status.HasCondition(libcnd.Ready) {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     DsMapNotReady,
			Status:   True,
			Category: api.CategoryCritical,
			Message:  "Map.Storage does not have Ready condition.",
		})
	}

	// Admission may have allowed a plan before the map enabled offload, or
	// before the map existed. The builder resolves offload secretRefs in the
	// plan source provider's namespace, so a map admitted against a different
	// provider pair must not proceed to copy those secrets.
	if mp.IsUsingOffloadPlugin() && !offloadProvidersMatch(plan, mp) {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     OffloadProvidersDisagree,
			Status:   True,
			Category: api.CategoryCritical,
			Message:  "Map.Storage configures copy offload for a different provider pair than the plan.",
		})
	}

	plan.Map.Storage = mp

	return
}

// offloadProvidersMatch is true when the storage map's provider pair is the
// same as the plan's. An empty map source provider is treated as a mismatch.
func offloadProvidersMatch(plan *api.Plan, storageMap *api.StorageMap) bool {
	pair := storageMap.Spec.Provider
	if pair.Source.Name == "" || pair.Source.Namespace == "" {
		return false
	}
	return pair.Source.Namespace == plan.Spec.Provider.Source.Namespace &&
		pair.Source.Name == plan.Spec.Provider.Source.Name &&
		pair.Destination.Namespace == plan.Spec.Provider.Destination.Namespace &&
		pair.Destination.Name == plan.Spec.Provider.Destination.Name
}

// aggregateCriticalConcerns appends critical-category concerns from an
// inventory VM to the vmCriticalConcerns condition.
func aggregateCriticalConcerns(v interface{}, vmRef string, vmCriticalConcerns *libcnd.Condition) {
	ch, ok := v.(modelbase.ConcernHolder)
	if !ok {
		return
	}
	for _, concern := range ch.GetConcerns() {
		if concern.Category == "Critical" {
			vmCriticalConcerns.Items = append(vmCriticalConcerns.Items,
				fmt.Sprintf("%s (%s)", vmRef, concern.Label))
		}
	}
}

// aggregateWarningConcerns appends well-known warning concerns from an
// inventory VM to the matching conditions (e.g. unsupported OVA source).
func aggregateWarningConcerns(v interface{}, vmRef string, unsupportedOVFExportSource *libcnd.Condition) {
	ch, ok := v.(modelbase.ConcernHolder)
	if !ok {
		return
	}
	for _, concern := range ch.GetConcerns() {
		if concern.Id == "ova.source.unsupported" {
			unsupportedOVFExportSource.Items = append(unsupportedOVFExportSource.Items, vmRef)
		}
	}
}

// Validate listed VMs.
func (r *Reconciler) validateVM(plan *api.Plan, ctx *plancontext.Context) error {
	if plan.Status.HasCondition(Executing) {
		return nil
	}
	notFound := libcnd.Condition{
		Type:     VMNotFound,
		Status:   True,
		Reason:   NotFound,
		Category: api.CategoryCritical,
		Message:  "VM not found.",
		Items:    []string{},
	}
	instanceTypeNotFound := libcnd.Condition{
		Type:     VMInstanceTypeNotFound,
		Status:   True,
		Reason:   NotFound,
		Category: api.CategoryCritical,
		Message:  "Instance type was not found in the target namespace or as a cluster resource.",
		Items:    []string{},
	}
	preferenceNotFound := libcnd.Condition{
		Type:     VMPreferenceNotFound,
		Status:   True,
		Reason:   NotFound,
		Category: api.CategoryCritical,
		Message:  "Preference was not found in the target namespace or as a cluster resource.",
		Items:    []string{},
	}
	notUnique := libcnd.Condition{
		Type:     DuplicateVM,
		Status:   True,
		Reason:   NotUnique,
		Category: api.CategoryCritical,
		Message:  "Duplicate (source) VM.",
		Items:    []string{},
	}
	ambiguous := libcnd.Condition{
		Type:     DuplicateVM,
		Status:   True,
		Reason:   Ambiguous,
		Category: api.CategoryCritical,
		Message:  "VM reference is ambiguous.",
		Items:    []string{},
	}
	nameNotValid := libcnd.Condition{
		Type:     NameNotValid,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryWarn,
		Message:  "Target VM name does not comply with DNS1123 RFC, will be automatically changed.",
		Items:    []string{},
	}
	alreadyExists := libcnd.Condition{
		Type:     VMAlreadyExists,
		Status:   True,
		Reason:   NotUnique,
		Category: api.CategoryCritical,
		Message:  "Target VM already exists.",
		Items:    []string{},
	}
	unmappedNetwork := libcnd.Condition{
		Type:     VMNetworksNotMapped,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "VM has unmapped networks.",
		Items:    []string{},
	}
	unmappedStorage := libcnd.Condition{
		Type:     VMStorageNotMapped,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "VM has unmapped storage.",
		Items:    []string{},
	}
	unsupportedStorage := libcnd.Condition{
		Type:     VMStorageNotSupported,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "VM has unsupported storage. Migration of Direct LUN/FC from oVirt is supported as from version 4.5.2.1",
		Items:    []string{},
	}
	maintenanceMode := libcnd.Condition{
		Type:     HostNotReady,
		Status:   True,
		Reason:   InMaintenanceMode,
		Category: api.CategoryWarn,
		Message:  "VM host is in maintenance mode.",
		Items:    []string{},
	}
	multiplePodNetworkMappings := libcnd.Condition{
		Type:     VMMultiplePodNetworkMappings,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "VM has more than one interface mapped to the pod network.",
		Items:    []string{},
	}
	missingStaticIPs := libcnd.Condition{
		Type:     VMMissingGuestIPs,
		Status:   True,
		Reason:   MissingGuestInfo,
		Category: api.CategoryWarn,
		Message:  missingStaticIPsMessage(plan),
		Items:    []string{},
	}
	vmIpDoesNotMatchUdnSubnet := libcnd.Condition{
		Type:     VMIpNotMatchingUdnSubnet,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryWarn,
		Message:  "VM IP does not match with the primary UDN subnet",
		Items:    []string{},
	}
	missingCbtForWarm := libcnd.Condition{
		Type:     VMMissingChangedBlockTracking,
		Status:   True,
		Reason:   MissingChangedBlockTracking,
		Category: api.CategoryCritical,
		Message:  "Changed Block Tracking (CBT) has not been enabled on some VM. This feature is a prerequisite for VM warm migration.",
		Items:    []string{},
	}
	vmHasSnapshotsForWarm := libcnd.Condition{
		Type:     VMHasSnapshots,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "VM has pre-existing snapshots which are incompatible with warm migration.",
		Items:    []string{},
	}
	pvcNameInvalid := libcnd.Condition{
		Type:     NotValid,
		Status:   True,
		Category: api.CategoryCritical,
		Message:  "VM PVC name template is invalid.",
		Items:    []string{},
	}
	volumeNameInvalid := libcnd.Condition{
		Type:     NotValid,
		Status:   True,
		Category: api.CategoryCritical,
		Message:  "VM volume name template is invalid.",
		Items:    []string{},
	}
	networkNameInvalid := libcnd.Condition{
		Type:     NotValid,
		Status:   True,
		Category: api.CategoryCritical,
		Message:  "VM network name template is invalid.",
		Items:    []string{},
	}
	targetNameInvalid := libcnd.Condition{
		Type:     NotValid,
		Status:   True,
		Category: api.CategoryCritical,
		Message:  "TargetName is invalid.",
		Items:    []string{},
	}
	targetNameNotUnique := libcnd.Condition{
		Type:     DuplicateVM,
		Status:   True,
		Reason:   NotUnique,
		Category: api.CategoryCritical,
		Message:  "Duplicate targetName.",
		Items:    []string{},
	}
	unsupportedOVFExportSource := libcnd.Condition{
		Type:     UnsupportedOVFExportSource,
		Status:   True,
		Category: api.CategoryWarn,
		Message:  "VM appears to have been exported from an unsupported OVF source, and may have issues during import.",
		Items:    []string{},
	}
	powerStateUnsupported := libcnd.Condition{
		Type:     VMPowerStateUnsupported,
		Status:   True,
		Reason:   NotSupported,
		Category: api.CategoryCritical,
		Message:  "VM power state is incompatible with the selected migration type.",
		Items:    []string{},
	}
	vmMigrationTypeUnsupported := libcnd.Condition{
		Type:     VMMigrationTypeUnsupported,
		Status:   True,
		Reason:   NotSupported,
		Category: api.CategoryCritical,
		Message:  "VM is incompatible with the selected migration type.",
		Items:    []string{},
	}
	guestToolsIssue := libcnd.Condition{
		Type:     GuestToolsIssue,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "VMware Tools issues detected. This may impact migration performance, guest OS detection, and network configuration. Ensure VMware Tools are properly installed and running before migration. If this is an encrypted VM, please turn the VM off manually before migration.",
		Items:    []string{},
	}
	invalidDiskSizes := libcnd.Condition{
		Type:     InvalidDiskSizes,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "VM has disks with invalid sizes.",
		Items:    []string{},
	}
	macConflicts := libcnd.Condition{
		Type:     MacConflicts,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "",
	}
	missingPvcForOnlyConversion := libcnd.Condition{
		Type:     MissingPvcForOnlyConversion,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "Missing required PVCs for conversion-only mode. Ensure vendor-provided PVCs exist in the target namespace and are labeled with vmID and vmUUID.",
		Items:    []string{},
	}
	luksAndClevisIncompatibility := libcnd.Condition{
		Type:     LuksAndClevisIncompatibility,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryWarn,
		Message:  "LUKS keys and Clevis cannot be configured together; Clevis will be used.",
		Items:    []string{},
	}
	vddkAndOffloadMixedUsage := libcnd.Condition{
		Type:     VDDKAndOffloadMixedUsage,
		Status:   True,
		Reason:   NotSupported,
		Category: api.CategoryCritical,
		Message:  "Copy offload is enabled. MTV does not support mixed copy methods. Each migration plan can use one migration strategy, either VDDK or copy offload. Check your storage map and VMs to ensure they are using the same migration strategy.",
		Items:    []string{},
	}
	nfsOffloadDiskNotNFS := libcnd.Condition{
		Type:     NfsOffloadDiskNotNFS,
		Status:   True,
		Reason:   NotSupported,
		Category: api.CategoryCritical,
		Message:  "The NFS offload plugin is mapped to a datastore that is not NFS. The storage array copies the disk file between its own NFS exports, so the source datastore must be NFS. Map these datastores to the vSphere XCOPY plugin instead.",
		Items:    []string{},
	}
	xcopyOffloadDiskNotVMFS := libcnd.Condition{
		Type:     XcopyOffloadDiskNotVMFS,
		Status:   True,
		Reason:   NotSupported,
		Category: api.CategoryCritical,
		Message:  "The vSphere XCOPY plugin is mapped to a datastore that is NFS. The clone resolves the host initiators from the source datastore's VMFS extent, which an NFS datastore does not have. Map these datastores to the NFS offload plugin instead.",
		Items:    []string{},
	}
	vmCriticalConcerns := libcnd.Condition{
		Type:     VMCriticalConcerns,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "One or more VMs in the plan have critical concerns that block migration.",
		Items:    []string{},
	}
	consolidationNeeded := libcnd.Condition{
		Type:     VMConsolidationNeeded,
		Status:   True,
		Reason:   ConsolidationNeeded,
		Category: api.CategoryWarn,
		Message:  "VM has snapshots that require consolidation. This may cause long delays between precopies.",
		Items:    []string{},
	}
	rdmDiskWarning := libcnd.Condition{
		Type:     RDMDiskWarning,
		Status:   True,
		Reason:   NotSupported,
		Category: api.CategoryWarn,
		Message:  "VM has RDM disks which are not supported with VDDK transfer. Enable copy-offload (XCOPY) in the storage mapping to migrate RDM disks.",
		Items:    []string{},
	}
	independentDiskWarning := libcnd.Condition{
		Type:     IndependentDiskWarning,
		Status:   True,
		Reason:   NotSupported,
		Category: api.CategoryCritical,
		Message:  "VM has independent disks which are not supported with VDDK transfer. Enable copy-offload (XCOPY) in the storage mapping to migrate independent disks, or change them to 'Dependent' mode in VMware.",
		Items:    []string{},
	}

	shiftSnapshotVMs := libcnd.Condition{
		Type:     VMHasSnapshots,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "NetApp Shift plans require VMs to have no VMware snapshots. Remove snapshots before migration.",
		Items:    []string{},
	}
	shiftNASMissing := libcnd.Condition{
		Type:     NetAppShiftDatastoreNASMissing,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "Datastore is missing NAS export details required for NetApp Shift.",
		Items:    []string{},
	}
	var vmNotATemplateItems, vmIsATemplateItems []string
	var templateExcludedDisksItems, templateSharedDisksItems []string
	var sharedDisksConditions []libcnd.Condition
	var excludeDisksConditions []libcnd.Condition
	var volumesNotExportableConditions []libcnd.Condition
	setOf := map[string]bool{}
	setOfEffectiveName := map[string]bool{}

	// Check if plan uses storage offload (vSphere only)
	source := plan.Provider.Source
	checkMixedUsage := source != nil && source.Type() == api.VSphere && settings.Settings.CopyOffload
	planUsesOffload := checkMixedUsage && plan.IsUsingOffloadPlugin()
	netAppShift := plan.HasNetAppShiftDestination()

	sourceProvider := plan.Provider.Source
	if sourceProvider == nil {
		return nil
	}
	pAdapter, err := adapter.New(sourceProvider)
	if err != nil {
		return err
	}

	// Referenced VMs.
	for i := range plan.Spec.VMs {
		vm := &plan.Spec.VMs[i]
		ref := &vm.Ref

		// Skip VMs that have already succeeded - no validation needed
		if status, found := plan.Status.Migration.FindVM(*ref); found {
			if status.HasCondition(api.ConditionSucceeded) {
				continue
			}
		}

		if ref.NotSet() {
			plan.Status.SetCondition(libcnd.Condition{
				Type:     VMRefNotValid,
				Status:   True,
				Reason:   NotSet,
				Category: api.CategoryCritical,
				Message:  "Either `ID` or `Name` required.",
			})
			continue
		}
		// Source.
		v, pErr := ctx.Source.Inventory.VM(ref)
		if pErr != nil {
			if errors.As(pErr, &web.NotFoundError{}) {
				notFound.Items = append(notFound.Items, ref.String())
				continue
			}
			if errors.As(pErr, &web.RefNotUniqueError{}) {
				ambiguous.Items = append(ambiguous.Items, ref.String())
				continue
			}
			return liberr.Wrap(pErr)
		}
		if vm.TargetName == "" {
			if len(k8svalidation.IsDNS1123Subdomain(ref.Name)) > 0 {
				// if source VM name is not valid
				nameNotValid.Items = append(nameNotValid.Items, ref.String())
			}
		} else {
			if len(k8svalidation.IsDNS1123Subdomain(vm.TargetName)) > 0 {
				// if a manually assigned target name is not valid
				targetNameInvalid.Items = append(targetNameInvalid.Items, ref.String())
			}
		}
		// check if vm ID is unique
		if _, found := setOf[ref.ID]; found {
			notUnique.Items = append(notUnique.Items, ref.String())
		} else {
			setOf[ref.ID] = true
		}
		// Check the effective destination name (explicit targetName, or the
		// DNS1123-compatible source name) is unique. Runtime-generated names
		// are not checkable here.
		switch candidate := effectiveTargetName(ref.Name, vm.TargetName); candidate {
		case "":
		default:
			if _, found := setOfEffectiveName[candidate]; found {
				targetNameNotUnique.Items = append(targetNameNotUnique.Items, ref.String())
			} else {
				setOfEffectiveName[candidate] = true
			}
		}
		aggregateCriticalConcerns(v, ref.String(), &vmCriticalConcerns)
		aggregateWarningConcerns(v, ref.String(), &unsupportedOVFExportSource)
		// Template/regular-VM exclusivity for the selected migration type.
		// The rule lives in the templates provider tree.
		switch vmwtvalidator.ClassifyVM(v, plan.Spec.Type) {
		case vmwtvalidator.ExclusivityNotATemplate:
			vmNotATemplateItems = append(vmNotATemplateItems, ref.String())
		case vmwtvalidator.ExclusivityForeign:
			vmNotATemplateItems = append(vmNotATemplateItems, fmt.Sprintf("%s (not a vSphere VM)", ref.String()))
		case vmwtvalidator.ExclusivityIsATemplate:
			vmIsATemplateItems = append(vmIsATemplateItems, ref.String())
		}
		// Template plans do not support excluded or shared disks: the
		// destination build requires a PVC per disk.
		if vmwtvalidator.TemplateTypeRequested(plan) {
			if len(vm.ExcludeDisks) > 0 {
				templateExcludedDisksItems = append(templateExcludedDisksItems, ref.String())
			}
			if vsphereVM, ok := v.(*vsphere.VM); ok && vsphereVM.HasSharedDisk() {
				templateSharedDisksItems = append(templateSharedDisksItems, ref.String())
			}
		}
		if netAppShift {
			if vsphereVM, ok := v.(*vsphere.VM); ok {
				if vsphereVM.Snapshot.ID != "" {
					shiftSnapshotVMs.Items = append(shiftSnapshotVMs.Items, ref.String())
				}
				if label, sErr := hasShiftDiskMissingNAS(vsphereVM, plan.Map.Storage, ctx.Source.Inventory, ctx.Destination.Client); sErr != nil {
					return sErr
				} else if label != "" {
					shiftNASMissing.Items = append(shiftNASMissing.Items, label)
				}
			}
		}
		if plan.Spec.Type == api.MigrationOnlyConversion {
			if vm, ok := v.(*vsphere.VM); ok {
				pvcs, err := r.getVmPVCs(plan, vm)
				if err != nil {
					return err
				}
				if len(pvcs) != len(vm.Disks) {
					missingPvcForOnlyConversion.Items = append(missingPvcForOnlyConversion.Items, ref.String())
				}
			}
		}

		// Check for mixed VDDK/Offload usage (vSphere only)
		// If plan uses offload, add VMs with VDDK disks to the condition
		// TODO: Also validate VMDK disks on CSI-import-only datastores (no xcopy).
		// CSI import only supports VVol and RDM — VMDK disks require xcopy.
		if planUsesOffload {
			if vsphereVM, ok := v.(*vsphere.VM); ok {
				storageMap := plan.Map.Storage
				if storageMap != nil {
					if label, nErr := hasNfsOffloadDiskNotNFS(vsphereVM, storageMap, ctx.Source.Inventory); nErr != nil {
						return nErr
					} else if label != "" {
						nfsOffloadDiskNotNFS.Items = append(nfsOffloadDiskNotNFS.Items, label)
					}
					if label, xErr := hasXcopyOffloadDiskNotVMFS(vsphereVM, storageMap, ctx.Source.Inventory); xErr != nil {
						return xErr
					} else if label != "" {
						xcopyOffloadDiskNotVMFS.Items = append(xcopyOffloadDiskNotVMFS.Items, label)
					}
					curVMHasVddk, err := r.vmUsesVddk(storageMap, vsphereVM, vm.Name)
					if err != nil {
						return err
					}
					if curVMHasVddk {
						vddkAndOffloadMixedUsage.Items = append(vddkAndOffloadMixedUsage.Items, ref.String())
					}
				}
			}
		}
		validator, err := pAdapter.Validator(ctx)
		if err != nil {
			return err
		}
		if plan.Map.Network != nil {
			ok, err := validator.NetworksMapped(*ref)
			if err != nil {
				return err
			}
			if !ok {
				unmappedNetwork.Items = append(unmappedNetwork.Items, ref.String())
			}
			nicRefs, nErr := validator.NICNetworkRefs(*ref)
			if nErr != nil {
				return nErr
			}
			if planbase.ValidatePodNetworkDuplicates(nicRefs, plan.Map.Network) {
				multiplePodNetworkMappings.Items = append(multiplePodNetworkMappings.Items, ref.String())
			}
		}
		if plan.Map.Storage != nil {
			ok, err := validator.StorageMapped(*ref)
			if err != nil {
				return err
			}
			if !ok {
				unmappedStorage.Items = append(unmappedStorage.Items, ref.String())
			}
			ok, err = validator.DirectStorage(*ref)
			if err != nil {
				return err
			}
			if !ok {
				unsupportedStorage.Items = append(unsupportedStorage.Items, ref.String())
			}
		}
		ok, err := validator.MaintenanceMode(*ref)
		if err != nil {
			return err
		}
		if !ok {
			maintenanceMode.Items = append(maintenanceMode.Items, ref.String())
		}
		ok, err = validator.StaticIPs(*ref)
		if err != nil {
			return err
		}
		if !ok {
			missingStaticIPs.Items = append(missingStaticIPs.Items, ref.String())
		}
		ok, err = validator.PowerState(*ref)
		if err != nil {
			return err
		}
		if !ok {
			powerStateUnsupported.Items = append(powerStateUnsupported.Items, ref.String())
		}
		ok, err = validator.VMMigrationType(*ref)
		if err != nil {
			return err
		}
		if !ok {
			vmMigrationTypeUnsupported.Items = append(vmMigrationTypeUnsupported.Items, ref.String())
		}
		if vm.LUKS.Name != "" && vm.NbdeClevis {
			luksAndClevisIncompatibility.Items = append(luksAndClevisIncompatibility.Items, ref.String())
		}
		// Guest tools validation (provider-specific)
		ok, err = validator.GuestToolsInstalled(*ref)
		if err != nil {
			return err
		}
		if !ok {
			guestToolsIssue.Items = append(guestToolsIssue.Items, ref.String())
		}
		invalidSizes, err := validator.InvalidDiskSizes(*ref)
		if err != nil {
			return err
		}
		if len(invalidSizes) > 0 {
			invalidDiskSizes.Items = append(invalidDiskSizes.Items, ref.String())
		}

		// Template instances get fresh MACs at render time, so source-template
		// MACs never reach the destination and conflict checks do not apply.
		if !vmwtvalidator.TemplateTypeRequested(plan) {
			conflicts, err := validator.MacConflicts(*ref)
			if err != nil {
				return err
			}
			if len(conflicts) > 0 {
				macConflicts.Items = append(macConflicts.Items, ref.String())
				// Group conflicts by destination VM for this specific source VM
				vmConflictsByVM := make(map[string][]string)
				for _, conflict := range conflicts {
					vmConflictsByVM[conflict.DestinationVM] = append(vmConflictsByVM[conflict.DestinationVM], conflict.MAC)
				}

				// Build detailed message with grouped conflicts
				var conflictDetails []string
				for destinationVM, macs := range vmConflictsByVM {
					conflictDetails = append(conflictDetails, fmt.Sprintf("MACs %s conflict with destination VM %s", strings.Join(macs, ", "), destinationVM))
				}
				if macConflicts.Message != "" {
					macConflicts.Message += "; "
				}
				macConflicts.Message = fmt.Sprintf("VM %s has MAC address conflicts: %s", ref.String(), strings.Join(conflictDetails, "; "))
			}
		}

		// RDM and independent disk checks (vSphere only)
		if !planUsesOffload {
			if vsphereVM, ok := v.(*vsphere.VM); ok {
				isWarm := plan.IsWarm()
				for _, disk := range vsphereVM.Disks {
					if disk.RDM && (!isWarm || disk.PhysicalMode) {
						rdmDiskWarning.Items = append(rdmDiskWarning.Items, ref.String())
						break
					}
				}
				for _, disk := range vsphereVM.Disks {
					if disk.Mode == "independent_persistent" || disk.Mode == "independent_nonpersistent" {
						independentDiskWarning.Items = append(independentDiskWarning.Items, ref.String())
						break
					}
				}
			}
		}

		ok, msg, category, err := validator.SharedDisks(*ref, ctx.Destination.Client)
		if err != nil {
			return err
		}
		if !ok {
			sharedDisks := libcnd.Condition{
				Type:     SharedWarnDisks,
				Status:   True,
				Category: category,
				Message:  "VMs with shared disk can not be migrated.", // This should be set by the provider validator
				Items:    []string{ref.String()},
			}
			if msg != "" {
				sharedDisks.Message = msg
			}
			if category == validation.Warn {
				sharedDisks.Type = SharedWarnDisks
			} else {
				sharedDisks.Type = SharedDisks
			}
			sharedDisks.Type = fmt.Sprintf("%s-%s", sharedDisks.Type, ref.ID)
			sharedDisksConditions = append(sharedDisksConditions, sharedDisks)
		}

		exOk, exMsg, exCategory, exErr := validator.ExcludedDisks(*ref)
		if exErr != nil {
			return exErr
		}
		if !exOk {
			excludeDisks := libcnd.Condition{
				Type:     ExcludeDisks,
				Status:   True,
				Category: exCategory,
				Message:  "VM excludeDisks configuration is invalid.",
				Items:    []string{ref.String()},
			}
			if exMsg != "" {
				excludeDisks.Message = exMsg
			}
			if exCategory == validation.Warn {
				excludeDisks.Type = ExcludeWarnDisks
			} else {
				excludeDisks.Type = ExcludeDisks
			}
			excludeDisks.Type = fmt.Sprintf("%s-%s", excludeDisks.Type, ref.ID)
			excludeDisksConditions = append(excludeDisksConditions, excludeDisks)
		}

		expOk, expMsg, expCategory, expErr := validator.ExportableVolumes(*ref)
		if expErr != nil {
			return expErr
		}
		if !expOk {
			volumesNotExportable := libcnd.Condition{
				Type:     fmt.Sprintf("%s-%s", VolumesNotExportable, ref.ID),
				Status:   True,
				Category: expCategory,
				Message:  "VM has volumes that cannot be exported for migration.",
				Items:    []string{ref.String()},
			}
			if expMsg != "" {
				volumesNotExportable.Message = expMsg
			}
			volumesNotExportableConditions = append(volumesNotExportableConditions, volumesNotExportable)
		}
		if settings.Settings.StaticUdnIpAddresses && plan.Spec.PreserveStaticIPs && plan.DestinationHasUdnNetwork(r.Client) {
			ok, err = validator.UdnStaticIPs(*ref, ctx.Destination.Client)
			if err != nil {
				return err
			}
			if !ok {
				vmIpDoesNotMatchUdnSubnet.Items = append(vmIpDoesNotMatchUdnSubnet.Items, ref.String())
			}
		}
		// Destination.
		if plan.Provider.Destination == nil {
			return nil
		}
		vmName := ref.Name
		if vm.TargetName != "" {
			// if target name is provided, use it to look for existing VMs
			vmName = vm.TargetName
		}
		vmRef := &refapi.Ref{
			Name:      vmName,
			Namespace: plan.Spec.TargetNamespace,
		}
		// Template plans publish a VMTemplate, not a VirtualMachine. Names
		// are unique per kind, so only a same-named VMTemplate collides.
		if vmwtvalidator.TemplateTypeRequested(plan) {
			exists, lookupErr := vmwtvalidator.FindVMTemplate(ctx.Destination.Client, *vmRef)
			if lookupErr != nil {
				return liberr.Wrap(lookupErr)
			}
			if exists {
				if _, found := plan.Status.Migration.FindVM(*ref); !found {
					// This VMTemplate is preexisting or is being managed by a
					// different migration plan.
					alreadyExists.Items = append(
						alreadyExists.Items,
						ref.String())
				}
			}
		} else {
			_, pErr = ctx.Destination.Inventory.VM(vmRef)
			if pErr == nil {
				if _, found := plan.Status.Migration.FindVM(*ref); !found {
					// This VM is preexisting or is being managed by a
					// different migration plan.
					alreadyExists.Items = append(
						alreadyExists.Items,
						ref.String())
				}
			} else {
				if !errors.As(pErr, &web.NotFoundError{}) {
					return liberr.Wrap(pErr)
				}
			}
		}
		// Warm migration.
		if plan.IsWarm() {
			enabled, err := validator.ChangeTrackingEnabled(*ref)
			if err != nil {
				return err
			}
			if !enabled {
				missingCbtForWarm.Items = append(missingCbtForWarm.Items, ref.String())
			}

			ok, msg, _, err := validator.HasSnapshot(*ref)
			if err != nil {
				return err
			}
			if !ok {
				vmHasSnapshotsForWarm.Items = append(vmHasSnapshotsForWarm.Items, ref.String())
				if msg != "" {
					vmHasSnapshotsForWarm.Message = msg
				}
			}

			// Check for "consolidation needed"
			consolidation, err := validator.ConsolidationNeeded(*ref)
			if err != nil {
				return err
			}
			if consolidation {
				consolidationNeeded.Items = append(consolidationNeeded.Items, ref.String())
			}
		}
		if vm.InstanceType != "" {
			_, lookupErr := planbase.LookupInstancetype(ctx.Destination, plan.Spec.TargetNamespace, vm.InstanceType)
			if lookupErr != nil {
				if k8serr.IsNotFound(lookupErr) {
					instanceTypeNotFound.Items = append(instanceTypeNotFound.Items, fmt.Sprintf("%s %s", ref.String(), vm.InstanceType))
				} else {
					return lookupErr
				}
			}
		}
		if vm.Preference != "" {
			_, lookupErr := planbase.LookupPreference(ctx.Destination, plan.Spec.TargetNamespace, vm.Preference)
			if lookupErr != nil {
				if k8serr.IsNotFound(lookupErr) {
					preferenceNotFound.Items = append(preferenceNotFound.Items, fmt.Sprintf("%s %s", ref.String(), vm.Preference))
				} else {
					return lookupErr
				}
			}
		}
		// validate pvc name template (VM → Plan → controller global → hardcoded)
		pvcNameTemplate := planbase.GetPVCNameTemplate(plan, vm.ID)
		if pvcNameTemplate != "" {
			if _, err := validator.PVCNameTemplate(vm.Ref, pvcNameTemplate); err != nil {
				r.Log.Info("PVC name template is invalid", "error", err.Error(), "template", pvcNameTemplate, "plan", plan.Name, "namespace", plan.Namespace)

				conditionItem := fmt.Sprintf("%s template:%s error:%s", ref.String(), pvcNameTemplate, err.Error())
				pvcNameInvalid.Items = append(pvcNameInvalid.Items, conditionItem)
			}
		}
		// validate volume name template
		if vm.VolumeNameTemplate != "" {
			if err := r.IsValidVolumeNameTemplate(vm.VolumeNameTemplate); err != nil {
				volumeNameInvalid.Items = append(volumeNameInvalid.Items, ref.String())
			}
		}
		// validate network name template
		if vm.NetworkNameTemplate != "" {
			if err := r.IsValidNetworkNameTemplate(vm.NetworkNameTemplate); err != nil {
				networkNameInvalid.Items = append(networkNameInvalid.Items, ref.String())
			}
		}
	}
	if len(notFound.Items) > 0 {
		plan.Status.SetCondition(notFound)
	}
	if len(instanceTypeNotFound.Items) > 0 {
		plan.Status.SetCondition(instanceTypeNotFound)
	}
	if len(preferenceNotFound.Items) > 0 {
		plan.Status.SetCondition(preferenceNotFound)
	}
	if len(notUnique.Items) > 0 {
		plan.Status.SetCondition(notUnique)
	}
	if len(alreadyExists.Items) > 0 {
		plan.Status.SetCondition(alreadyExists)
	}
	if len(nameNotValid.Items) > 0 {
		plan.Status.SetCondition(nameNotValid)
	}
	if len(ambiguous.Items) > 0 {
		plan.Status.SetCondition(ambiguous)
	}
	if len(unmappedNetwork.Items) > 0 {
		plan.Status.SetCondition(unmappedNetwork)
	}
	if len(unmappedStorage.Items) > 0 {
		plan.Status.SetCondition(unmappedStorage)
	}
	if len(unsupportedStorage.Items) > 0 {
		plan.Status.SetCondition(unsupportedStorage)
	}
	if len(maintenanceMode.Items) > 0 {
		plan.Status.SetCondition(maintenanceMode)
	}
	if len(multiplePodNetworkMappings.Items) > 0 {
		plan.Status.SetCondition(multiplePodNetworkMappings)
	}
	if len(missingStaticIPs.Items) > 0 {
		plan.Status.SetCondition(missingStaticIPs)
	}
	if len(sharedDisksConditions) > 0 {
		plan.Status.SetCondition(sharedDisksConditions...)
	}
	if len(excludeDisksConditions) > 0 {
		plan.Status.SetCondition(excludeDisksConditions...)
	}
	if len(volumesNotExportableConditions) > 0 {
		plan.Status.SetCondition(volumesNotExportableConditions...)
	}
	if len(missingCbtForWarm.Items) > 0 {
		plan.Status.SetCondition(missingCbtForWarm)
	}
	if len(vmIpDoesNotMatchUdnSubnet.Items) > 0 {
		plan.Status.SetCondition(vmIpDoesNotMatchUdnSubnet)
	}
	if len(vmHasSnapshotsForWarm.Items) > 0 {
		plan.Status.SetCondition(vmHasSnapshotsForWarm)
	}
	if len(pvcNameInvalid.Items) > 0 {
		plan.Status.SetCondition(pvcNameInvalid)
	}
	if len(volumeNameInvalid.Items) > 0 {
		plan.Status.SetCondition(volumeNameInvalid)
	}
	if len(networkNameInvalid.Items) > 0 {
		plan.Status.SetCondition(networkNameInvalid)
	}
	if len(targetNameInvalid.Items) > 0 {
		plan.Status.SetCondition(targetNameInvalid)
	}
	if len(targetNameNotUnique.Items) > 0 {
		plan.Status.SetCondition(targetNameNotUnique)
	}
	if len(unsupportedOVFExportSource.Items) > 0 {
		plan.Status.SetCondition(unsupportedOVFExportSource)
	}
	for _, cnd := range vmwtvalidator.ExclusivityConditions(vmNotATemplateItems, vmIsATemplateItems) {
		plan.Status.SetCondition(cnd)
	}
	for _, cnd := range vmwtvalidator.UnsupportedFeatureConditions(templateExcludedDisksItems, templateSharedDisksItems) {
		plan.Status.SetCondition(cnd)
	}
	if len(powerStateUnsupported.Items) > 0 {
		plan.Status.SetCondition(powerStateUnsupported)
	}
	if len(vmMigrationTypeUnsupported.Items) > 0 {
		plan.Status.SetCondition(vmMigrationTypeUnsupported)
	}
	if len(guestToolsIssue.Items) > 0 {
		plan.Status.SetCondition(guestToolsIssue)
	}
	if len(invalidDiskSizes.Items) > 0 {
		plan.Status.SetCondition(invalidDiskSizes)
	}
	if len(macConflicts.Items) > 0 {
		plan.Status.SetCondition(macConflicts)
	}
	if len(missingPvcForOnlyConversion.Items) > 0 {
		plan.Status.SetCondition(missingPvcForOnlyConversion)
	}
	if len(luksAndClevisIncompatibility.Items) > 0 {
		plan.Status.SetCondition(luksAndClevisIncompatibility)
	}

	// Set the condition if any VMs with VDDK disks were found when plan uses offload
	if len(vddkAndOffloadMixedUsage.Items) > 0 {
		plan.Status.SetCondition(vddkAndOffloadMixedUsage)
	}
	if len(nfsOffloadDiskNotNFS.Items) > 0 {
		plan.Status.SetCondition(nfsOffloadDiskNotNFS)
	}
	if len(xcopyOffloadDiskNotVMFS.Items) > 0 {
		plan.Status.SetCondition(xcopyOffloadDiskNotVMFS)
	}
	if len(vmCriticalConcerns.Items) > 0 {
		plan.Status.SetCondition(vmCriticalConcerns)
	}
	if len(consolidationNeeded.Items) > 0 {
		plan.Status.SetCondition(consolidationNeeded)
	}
	if len(shiftSnapshotVMs.Items) > 0 {
		plan.Status.SetCondition(shiftSnapshotVMs)
	}
	if len(shiftNASMissing.Items) > 0 {
		plan.Status.SetCondition(shiftNASMissing)
	}
	if len(rdmDiskWarning.Items) > 0 {
		plan.Status.SetCondition(rdmDiskWarning)
	}
	if len(independentDiskWarning.Items) > 0 {
		plan.Status.SetCondition(independentDiskWarning)
	}

	return nil
}

// Return PersistentVolumeClaims associated with a VM.
func (r *Reconciler) getVmPVCs(plan *api.Plan, vm *vsphere.VM) (pvcs []*core.PersistentVolumeClaim, err error) {
	// Add VM uuid
	labelSelector := map[string]string{
		kVM:     vm.ID,
		kVmUuid: vm.UUID,
	}
	var ctx *plancontext.Context
	ctx, err = plancontext.New(r, plan, r.Log)
	if err != nil {
		return
	}
	pvcsList := &core.PersistentVolumeClaimList{}
	err = ctx.Destination.List(
		context.TODO(),
		pvcsList,
		&client.ListOptions{
			LabelSelector: labels.SelectorFromSet(labelSelector),
			Namespace:     plan.Spec.TargetNamespace,
		},
	)

	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	pvcs = make([]*core.PersistentVolumeClaim, len(pvcsList.Items))
	for i, pvc := range pvcsList.Items {
		// loopvar
		pvc := pvc
		pvcs[i] = &pvc
	}

	return
}

// Validate transfer network selection.
func (r *Reconciler) validateTransferNetwork(plan *api.Plan) (err error) {
	if plan.Spec.TransferNetwork == nil {
		return
	}
	notFound := libcnd.Condition{
		Type:     TransferNetNotValid,
		Status:   True,
		Category: api.CategoryCritical,
		Reason:   NotFound,
		Message:  "Transfer network is not valid.",
	}
	notValid := libcnd.Condition{
		Type:     TransferNetNotValid,
		Status:   True,
		Category: api.CategoryCritical,
		Reason:   NotValid,
		Message:  "Transfer network default route annotation is not a valid IP address.",
	}
	missingDefaultRoute := libcnd.Condition{
		Type:     TransferNetMissingDefaultRoute,
		Status:   True,
		Category: api.CategoryWarn,
		Reason:   NotValid,
		Message:  "Transfer network missing default route annotation.",
	}
	key := client.ObjectKey{
		Namespace: plan.Spec.TransferNetwork.Namespace,
		Name:      plan.Spec.TransferNetwork.Name,
	}
	netAttachDef := &k8snet.NetworkAttachmentDefinition{}
	err = r.Get(context.TODO(), key, netAttachDef)
	if k8serr.IsNotFound(err) {
		err = nil
		plan.Status.SetCondition(notFound)
		return
	}
	if err != nil {
		err = liberr.Wrap(err)
		return
	}

	if plan.Spec.TransferNetwork.Namespace != plan.Spec.TargetNamespace &&
		plan.Spec.TransferNetwork.Namespace != core.NamespaceDefault {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     TransferNetNotValid,
			Status:   True,
			Category: api.CategoryCritical,
			Reason:   NotValid,
			Message: fmt.Sprintf(
				"Transfer network %s/%s is in a different namespace than the target namespace %s. "+
					"Pods cannot reference network attachment definitions across namespaces.",
				plan.Spec.TransferNetwork.Namespace,
				plan.Spec.TransferNetwork.Name,
				plan.Spec.TargetNamespace),
		})
		return
	}
	route, found := netAttachDef.Annotations[AnnForkliftNetworkRoute]
	if !found {
		plan.Status.SetCondition(missingDefaultRoute)
		return
	}
	// Handle case where user explicitly requested not to have a default route
	if route != AnnForkliftRouteValueNone {
		ip := net.ParseIP(route)
		if ip == nil {
			plan.Status.SetCondition(notValid)
		}
	}

	return
}

// Validate that the specified ServiceAccount exists in the target namespace
// and, when the plan has hooks, also in the plan namespace (where hook pods run).
func (r *Reconciler) validateServiceAccount(plan *api.Plan) (err error) {
	sa := resolveServiceAccount(plan)
	if sa == "" {
		return
	}
	key := client.ObjectKey{
		Namespace: plan.Spec.TargetNamespace,
		Name:      sa,
	}
	serviceAccount := &core.ServiceAccount{}
	err = r.Get(context.TODO(), key, serviceAccount)
	if k8serr.IsNotFound(err) {
		err = nil
		plan.Status.SetCondition(libcnd.Condition{
			Type:     ServiceAccountNotValid,
			Status:   True,
			Category: api.CategoryCritical,
			Reason:   NotFound,
			Message: fmt.Sprintf(
				"ServiceAccount '%s' not found in target namespace '%s'.",
				sa, plan.Spec.TargetNamespace),
		})
		return
	}
	if err != nil {
		err = liberr.Wrap(err)
		return
	}

	if r.planHasLocalHookPods(plan) && plan.Namespace != plan.Spec.TargetNamespace {
		key.Namespace = plan.Namespace
		err = r.Get(context.TODO(), key, serviceAccount)
		if k8serr.IsNotFound(err) {
			err = nil
			plan.Status.SetCondition(libcnd.Condition{
				Type:     ServiceAccountNotValid,
				Status:   True,
				Category: api.CategoryCritical,
				Reason:   NotFound,
				Message: fmt.Sprintf(
					"ServiceAccount '%s' not found in plan namespace '%s' (required for hook pods).",
					sa, plan.Namespace),
			})
		} else if err != nil {
			err = liberr.Wrap(err)
		}
	}
	return
}

// planHasLocalHookPods returns true if any referenced hook runs a workload in the cluster
// (local image hook). AAP-only hooks do not need a ServiceAccount in the plan namespace.
func (r *Reconciler) planHasLocalHookPods(plan *api.Plan) bool {
	for _, vm := range plan.Spec.VMs {
		for _, href := range vm.Hooks {
			if !libref.RefSet(&href.Hook) {
				continue
			}
			hook := &api.Hook{}
			err := r.Get(
				context.TODO(),
				client.ObjectKey{Namespace: href.Hook.Namespace, Name: href.Hook.Name},
				hook)
			if err != nil {
				continue
			}
			if hook.Spec.AAP != nil {
				continue
			}
			if strings.TrimSpace(hook.Spec.Image) != "" {
				return true
			}
		}
	}
	return false
}

// planHookValidSteps is the set of pipeline steps that may reference a Hook.
var planHookValidSteps = map[string]struct{}{
	api.PhasePreHook:  {},
	api.PhasePostHook: {},
}

const (
	planHookStepDescriptionFmt  = "VM: %s step: %s"
	planHookVMRefDescriptionFmt = "VM: %s hook: %s"
	planHookVMOnlyFmt           = "VM: %s"
)

func planHookStepDescription(vm apisplan.VM, step string) string {
	return fmt.Sprintf(planHookStepDescriptionFmt, vm.String(), step)
}

func planHookVMRefDescription(vm apisplan.VM, href apisplan.HookRef) string {
	return fmt.Sprintf(planHookVMRefDescriptionFmt, vm.String(), href.Hook.String())
}

// Validate referenced hooks.
func (r *Reconciler) validateHooks(plan *api.Plan) (err error) {
	notSet := libcnd.Condition{
		Type:     HookNotValid,
		Status:   True,
		Reason:   NotSet,
		Category: api.CategoryCritical,
		Message:  "Hook specified by: `namespace` and `name`.",
		Items:    []string{},
	}
	notFound := libcnd.Condition{
		Type:     HookNotValid,
		Status:   True,
		Reason:   NotFound,
		Category: api.CategoryCritical,
		Message:  "Hook not found.",
		Items:    []string{},
	}
	notReady := libcnd.Condition{
		Type:     HookNotReady,
		Status:   True,
		Reason:   NotFound,
		Category: api.CategoryCritical,
		Message:  "Hook does not have `Ready` condition.",
		Items:    []string{},
	}
	stepNotValid := libcnd.Condition{
		Type:     HookStepNotValid,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "Hook step not valid.",
		Items:    []string{},
	}
	hookNotExecutable := libcnd.Condition{
		Type:     HookNotValid,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message:  "Hook must set spec.aap or spec.image for a local hook (playbook optional).",
		Items:    []string{},
	}
	hookSANotFound := libcnd.Condition{
		Type:     HookServiceAccountNotValid,
		Status:   True,
		Reason:   NotFound,
		Category: api.CategoryCritical,
		Message:  "Hook ServiceAccount not found in plan namespace.",
		Items:    []string{},
	}
	for _, vm := range plan.Spec.VMs {
		for _, ref := range vm.Hooks {
			if _, ok := planHookValidSteps[ref.Step]; !ok {
				stepNotValid.Items = append(stepNotValid.Items, planHookStepDescription(vm, ref.Step))
			}
			if !libref.RefSet(&ref.Hook) {
				notSet.Items = append(notSet.Items, fmt.Sprintf(planHookVMOnlyFmt, vm.String()))
				continue
			}
			hook := &api.Hook{}
			err = r.Get(
				context.TODO(),
				client.ObjectKey{
					Namespace: ref.Hook.Namespace,
					Name:      ref.Hook.Name,
				},
				hook)
			if err != nil {
				if !k8serr.IsNotFound(err) {
					return
				}
				notFound.Items = append(notFound.Items, planHookVMRefDescription(vm, ref))
				continue
			}
			plan.Hooks = append(plan.Hooks, hook)
			hookRefDesc := planHookVMRefDescription(vm, ref)
			if !api.HookExecutionConfigValid(hook) {
				hookNotExecutable.Items = append(hookNotExecutable.Items, hookRefDesc)
			} else if hook.Spec.AAP != nil && !libaap.HookAAPRunnableFromMigrationSettings(hook) {
				hookNotExecutable.Items = append(hookNotExecutable.Items, hookRefDesc)
			}
			if !hook.Status.HasCondition(libcnd.Ready) {
				notReady.Items = append(notReady.Items, hookRefDesc)
			}
			if sa := hook.Spec.ServiceAccount; sa != "" && hook.Spec.AAP == nil {
				saKey := client.ObjectKey{
					Namespace: plan.Namespace,
					Name:      sa,
				}
				if saErr := r.Get(context.TODO(), saKey, &core.ServiceAccount{}); saErr != nil {
					if k8serr.IsNotFound(saErr) {
						hookSANotFound.Items = append(hookSANotFound.Items,
							fmt.Sprintf("VM: %s hook: %s ServiceAccount '%s' not found in namespace '%s'",
								vm.String(), ref.Hook.String(), sa, plan.Namespace))
					} else {
						err = liberr.Wrap(saErr)
						return
					}
				}
			}
		}
	}
	for _, cnd := range []libcnd.Condition{notSet, notFound, notReady, stepNotValid, hookNotExecutable, hookSANotFound} {
		if len(cnd.Items) > 0 {
			plan.Status.SetCondition(cnd)
		}
	}

	return
}

func (r *Reconciler) validateVddkImage(plan *api.Plan) (err error) {
	source := plan.Provider.Source
	if source == nil {
		return liberr.New("source provider is not set")
	}
	destination := plan.Provider.Destination
	if destination == nil {
		return liberr.New("destination provider is not set")
	}

	if source.Type() != api.VSphere {
		// VDDK is not used for other provider types
		return
	}

	vddkImage := settings.GetStreamingImage(source.Spec.Settings, plan)
	if vddkImage != "" {
		var job *batchv1.Job
		if job, err = r.ensureVddkImageValidationJob(plan); err != nil {
			return
		}
		err = r.validateVddkImageJob(job, plan)
	}
	if plan.IsWarm() && vddkImage == "" && !planUsesCopyAppliance(plan) {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     VDDKInitImageUnavailable,
			Status:   True,
			Reason:   NotSet,
			Category: api.CategoryCritical,
			Message:  "A disk streaming image (VDDK or go-nfc) is required for warm migration. Set it on the source provider or configure a global VDDK_IMAGE or GO_NFC_IMAGE.",
		})
	}
	if plan.Spec.SkipGuestConversion && vddkImage == "" && !plan.IsUsingOffloadPlugin() {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     VDDKInitImageUnavailable,
			Status:   True,
			Reason:   NotSet,
			Category: api.CategoryCritical,
			Message:  "A disk streaming image (VDDK or go-nfc) is required for raw copy mode migration. Set it on the source provider or configure a global VDDK_IMAGE or GO_NFC_IMAGE.",
		})
	}

	return
}

func missingStaticIPsMessage(plan *api.Plan) string {
	guestTools := "guest tools"
	source := plan.Provider.Source
	if source != nil {
		switch source.Type() {
		case api.VSphere:
			guestTools = "VMware Tools"
		case api.HyperV:
			guestTools = "Hyper-V Integration Services"
		case api.Nutanix:
			guestTools = "Nutanix Guest Tools"
		case api.OVirt:
			guestTools = "QEMU Guest Agent"
		}
	}
	return fmt.Sprintf("Guest information on vNICs is missing, cannot preserve static IPs. Make sure %s is installed and the VM is running.", guestTools)
}

func jobExceedsDeadline(job *batchv1.Job) bool {
	ActiveDeadlineSeconds := settings.Settings.VddkJobActiveDeadline

	if job.Status.StartTime == nil {
		return false
	}
	return meta.Now().Sub(job.Status.StartTime.Time).Seconds() > float64(ActiveDeadlineSeconds)
}

func (r *Reconciler) validateVddkImageJob(job *batchv1.Job, plan *api.Plan) (err error) {
	image := settings.GetStreamingImage(plan.Provider.Source.Spec.Settings, plan)
	vddkInvalid := libcnd.Condition{
		Type:     VDDKInvalid,
		Status:   True,
		Reason:   NotSet,
		Category: api.CategoryCritical,
		Message:  "VDDK init image is invalid",
	}
	vddkValidationInProgress := libcnd.Condition{
		Type:     ValidatingVDDK,
		Status:   True,
		Reason:   Started,
		Category: api.CategoryAdvisory,
		Message:  "Validating VDDK init image",
	}

	if len(job.Status.Conditions) == 0 {
		r.Log.Info("validation of VDDK job is in progress", "image", image)
		plan.Status.SetCondition(vddkValidationInProgress)
	}
	var ctx *plancontext.Context
	ctx, err = plancontext.New(r, plan, r.Log)
	if err != nil {
		return
	}
	// check if a pod exists for the job
	pods := &core.PodList{}
	if err = ctx.Destination.List(context.TODO(), pods, &client.ListOptions{
		Namespace:     plan.Spec.TargetNamespace,
		LabelSelector: labels.SelectorFromSet(map[string]string{"job-name": job.Name}),
	}); err != nil {
		return
	}
	if len(pods.Items) > 0 {
		pod := pods.Items[0]
		if len(pod.Status.InitContainerStatuses) == 0 {
			// Pod exists but init container statuses haven't been populated yet.
			// This is normal when the pod was just created. Log it and
			// let the next reconcile check again.
			r.Log.Info("Validation pod init container statuses not yet available, will requeue",
				"pod", pod.Name, "phase", pod.Status.Phase)
			plan.Status.SetCondition(vddkValidationInProgress)
			return
		}
		waiting := pod.Status.InitContainerStatuses[0].State.Waiting
		if waiting != nil {
			if jobExceedsDeadline(job) {
				// If we've exceeded the deadline, set a `warning` condition to increase
				// severity. Don't set it as `critical` because the job will continue retrying
				// indefinitely until the pull succeeds or the provider's vddk init image URL is
				// updated.
				plan.Status.SetCondition(libcnd.Condition{
					Type:     VDDKInitImageUnavailable,
					Status:   True,
					Reason:   waiting.Reason,
					Category: api.CategoryCritical,
					Message:  "Unable to Pull VDDK init image. Check that the image URL is correct.",
				})
			} else {
				plan.Status.SetCondition(libcnd.Condition{
					Type:     VDDKInitImageNotReady,
					Status:   True,
					Reason:   waiting.Reason,
					Category: api.CategoryAdvisory,
					Message:  waiting.Message,
				})
			}
		} else {
			plan.Status.DeleteCondition(VDDKInitImageNotReady)
		}
	}
	for _, condition := range job.Status.Conditions {
		switch condition.Type {
		case batchv1.JobComplete:
			r.Log.Info("validate VDDK job completed", "image", image)
			err = nil
			return
		case batchv1.JobFailed:
			plan.Status.SetCondition(vddkInvalid)
			err = nil
			return
		default:
			err = liberr.New("validation of VDDK job has an unexpected condition", "type", condition.Type)
		}
	}

	return
}

// Cancel all other vddk validation jobs that are currently running for the
// plan. This is necessary because validation jobs do not have a deadline,
// so they will keep trying indefinitely if they can't pull the image. If the
// VDDK URL is later changed, we will launch a new validation job, and the old
// validation job is no longer relevant, so we can just kill it.
func (r *Reconciler) cancelOtherActiveVddkCheckJobs(plan *api.Plan) (err error) {
	ctx, err := plancontext.New(r, plan, r.Log)
	if err != nil {
		return
	}
	jobLabels := getVddkImageValidationJobLabels(ctx.Plan)

	queryLabels := make(map[string]string, 1)
	queryLabels["plan"] = jobLabels["plan"]
	delete(queryLabels, "vddk")

	jobs := &batchv1.JobList{}
	if err = ctx.Destination.List(
		context.TODO(),
		jobs,
		&client.ListOptions{
			LabelSelector: labels.SelectorFromSet(queryLabels),
			Namespace:     plan.Spec.TargetNamespace,
		},
	); err != nil {
		return
	}

	for _, job := range jobs.Items {
		if _, found := job.Labels["vddk"]; !found {
			continue
		}
		if job.Status.Active > 0 && job.Labels["vddk"] != jobLabels["vddk"] {
			r.Log.Info("Another validation job is active for this plan. Stopping...", "job", job)
			// make sure to delete the pod associated with this job so that it doesn't
			// become orphaned while trying to pull its image indefinitely
			fg := meta.DeletePropagationForeground
			opts := &client.DeleteOptions{PropagationPolicy: &fg}
			if err = ctx.Destination.Delete(context.TODO(), &job, opts); err != nil {
				return
			}
		}
	}

	return nil
}

func (r *Reconciler) ensureVddkImageValidationJob(plan *api.Plan) (*batchv1.Job, error) {
	ctx, err := plancontext.New(r, plan, r.Log)
	if err != nil {
		return nil, err
	}

	if err = r.ensureNamespace(ctx); err != nil {
		return nil, liberr.Wrap(err)
	}

	if err := r.cancelOtherActiveVddkCheckJobs(ctx.Plan); err != nil {
		return nil, liberr.Wrap(err)
	}

	jobLabels := getVddkImageValidationJobLabels(ctx.Plan)
	jobs := &batchv1.JobList{}
	err = ctx.Destination.List(
		context.TODO(),
		jobs,
		&client.ListOptions{
			LabelSelector: labels.SelectorFromSet(jobLabels),
			Namespace:     plan.Spec.TargetNamespace,
		},
	)
	switch {
	case err != nil:
		return nil, err
	case len(jobs.Items) == 0:
		job := createVddkCheckJob(ctx.Plan)
		err = ctx.Destination.Create(context.Background(), job)
		if err != nil {
			return nil, err
		}
		return job, nil
	default:
		return &jobs.Items[0], nil
	}
}

func (r *Reconciler) ensureNamespace(ctx *plancontext.Context) error {
	err := ensureNamespace(ctx.Plan, ctx.Destination.Client)
	if err == nil {
		r.Log.Info(
			"Created namespace.",
			"import",
			ctx.Plan.Spec.TargetNamespace)
	}
	return err
}

func getVddkImageValidationJobLabels(plan *api.Plan) map[string]string {
	image := settings.GetStreamingImage(plan.Provider.Source.Spec.Settings, plan)
	sum := md5.Sum([]byte(image))
	return map[string]string{
		"plan": string(plan.UID),
		"vddk": hex.EncodeToString(sum[:]),
	}
}

func createVddkCheckJob(plan *api.Plan) *batchv1.Job {
	image := settings.GetStreamingImage(plan.Provider.Source.Spec.Settings, plan)

	mount := core.VolumeMount{
		Name:      VddkVolumeName,
		MountPath: "/opt",
	}
	initContainers := []core.Container{
		{
			Name:            "vddk-side-car",
			Image:           image,
			ImagePullPolicy: core.PullIfNotPresent,
			VolumeMounts:    []core.VolumeMount{mount},
			SecurityContext: &core.SecurityContext{
				AllowPrivilegeEscalation: ptr.To(false),
				Capabilities: &core.Capabilities{
					Drop: []core.Capability{"ALL"},
				},
			},
			Resources: core.ResourceRequirements{
				Requests: core.ResourceList{
					core.ResourceCPU:    resource.MustParse("100m"),
					core.ResourceMemory: resource.MustParse("150Mi"),
				},
				Limits: core.ResourceList{
					core.ResourceCPU:    resource.MustParse("1000m"),
					core.ResourceMemory: resource.MustParse("500Mi"),
				},
			},
		},
	}

	volumes := []core.Volume{
		{
			Name: VddkVolumeName,
			VolumeSource: core.VolumeSource{
				EmptyDir: &core.EmptyDirVolumeSource{},
			},
		},
	}
	psc := &core.PodSecurityContext{
		SeccompProfile: &core.SeccompProfile{
			Type: core.SeccompProfileTypeRuntimeDefault,
		},
	}
	if !Settings.OpenShift {
		psc.RunAsNonRoot = ptr.To(true)
		psc.RunAsUser = ptr.To(qemuUser)
	}
	job := &batchv1.Job{
		ObjectMeta: meta.ObjectMeta{
			GenerateName: fmt.Sprintf("vddk-validator-%s", plan.Name),
			Namespace:    plan.Spec.TargetNamespace,
			Labels:       getVddkImageValidationJobLabels(plan),
			Annotations: map[string]string{
				"provider": plan.Provider.Source.Name,
				"vddk":     image,
				"plan":     plan.Name,
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: ptr.To[int32](2),
			Completions:  ptr.To[int32](1),
			Template: core.PodTemplateSpec{
				Spec: core.PodSpec{
					SecurityContext: psc,
					RestartPolicy:   core.RestartPolicyNever,
					InitContainers:  initContainers,
					Containers: []core.Container{
						{
							Name: "validator",
							Resources: core.ResourceRequirements{
								Requests: core.ResourceList{
									core.ResourceCPU:    resource.MustParse("100m"),
									core.ResourceMemory: resource.MustParse("150Mi"),
								},
								Limits: core.ResourceList{
									core.ResourceCPU:    resource.MustParse("1000m"),
									core.ResourceMemory: resource.MustParse("500Mi"),
								},
							},
							// Always the operator-configured image;
							// never a plan-chosen one.
							Image: Settings.VirtV2vImage,
							SecurityContext: &core.SecurityContext{
								AllowPrivilegeEscalation: ptr.To(false),
								Capabilities: &core.Capabilities{
									Drop: []core.Capability{"ALL"},
								},
							},
							VolumeMounts: []core.VolumeMount{mount},
							Command: []string{"/bin/sh", "-c",
								"file -E /opt/vmware-vix-disklib-distrib/lib64/libvixDiskLib.so" +
									" || file -E /opt/nbdkit-nfc-plugin.so" +
									" || file -E /usr/lib64/nbdkit/plugins/nbdkit-nfc-plugin.so"},
						},
					},
					Volumes: volumes,
				},
			},
		},
	}
	// Operator-configured service account, or the namespace default;
	// never a plan-chosen one.
	if sa := Settings.ServiceAccount; sa != "" {
		job.Spec.Template.Spec.ServiceAccountName = sa
	}
	return job
}

func (r *Reconciler) setupSecret(plan *api.Plan) (err error) {
	secret := core.Secret{}
	key, err := plan.Provider.Source.SecretKey()
	if err != nil {
		return
	}
	err = r.Get(context.TODO(), key, &secret)
	if err != nil {
		return
	}

	plan.Secret = &secret
	return
}

func (r *Reconciler) checkOCPVersion(clientset kubernetes.Interface) error {
	discoveryClient := clientset.Discovery()
	version, err := discoveryClient.ServerVersion()
	if err != nil {
		return liberr.Wrap(err)
	}

	major, err := strconv.Atoi(version.Major)
	if err != nil {
		return liberr.Wrap(err)
	}

	minor, err := strconv.Atoi(version.Minor)
	if err != nil {
		return liberr.Wrap(err)
	}

	if major < 1 || (major == 1 && minor < 26) {
		return liberr.New("source provider version is not supported")
	}

	return nil
}

func (r *Reconciler) IsValidTemplate(templateStr string, testData interface{}) (string, error) {
	// Execute the template with test data
	result, err := templateutil.ExecuteTemplate(templateStr, testData)
	if err != nil {
		return "", liberr.Wrap(err, "template", templateStr)
	}

	// Empty output is not valid
	if result == "" {
		return "", liberr.New("Template output is empty", "template", templateStr)
	}

	return result, nil
}

func (r *Reconciler) IsValidVolumeNameTemplate(volumeNameTemplate string) error {
	if volumeNameTemplate == "" {
		return nil
	}

	testData := api.VolumeNameTemplateData{
		PVCName:     "test-pvc",
		VolumeIndex: 0,
	}

	result, err := r.IsValidTemplate(volumeNameTemplate, testData)
	if err != nil {
		return err
	}

	// Validate that template output is a valid k8s label
	errs := k8svalidation.IsDNS1123Label(result)
	if len(errs) > 0 {
		errMsg := fmt.Sprintf("Template output is not a valid k8s label [%s]", result)
		return liberr.New(errMsg, "template", volumeNameTemplate, "errors", errs)
	}

	return nil
}

func (r *Reconciler) IsValidNetworkNameTemplate(networkNameTemplate string) error {
	if networkNameTemplate == "" {
		return nil
	}

	testData := api.NetworkNameTemplateData{
		NetworkName:      "test-network",
		NetworkNamespace: "test-namespace",
		NetworkType:      "Multus",
		NetworkIndex:     0,
	}

	result, err := r.IsValidTemplate(networkNameTemplate, testData)
	if err != nil {
		return err
	}

	// Validate that template output is a valid k8s label
	errs := k8svalidation.IsDNS1123Label(result)
	if len(errs) > 0 {
		errMsg := fmt.Sprintf("Template output is not a valid k8s label [%s]", result)
		return liberr.New(errMsg, "template", networkNameTemplate, "errors", errs)
	}

	return nil
}

func (r *Reconciler) IsValidTargetName(targetName string) error {
	if targetName == "" {
		return nil
	}

	// Validate that the target name is a valid k8s name ( e.g. label with dots )
	errs := k8svalidation.IsDNS1123Subdomain(targetName)
	if len(errs) > 0 {
		return liberr.New("Target name is not a valid k8s subdomain", "errors", errs)
	}

	return nil
}

func (r *Reconciler) validateConversionTempStorage(plan *api.Plan) error {
	storageClass := plan.Spec.ConversionTempStorageClass
	storageSize := plan.Spec.ConversionTempStorageSize

	// If neither is set, that's fine
	if storageClass == "" && storageSize == "" {
		return nil
	}

	// If only one is set, that's an error
	if storageClass == "" || storageSize == "" {
		conversionTempStorageIncomplete := libcnd.Condition{
			Type:     NotValid,
			Status:   True,
			Category: api.CategoryCritical,
			Message:  "Both ConversionTempStorageClass and ConversionTempStorageSize must be specified together.",
			Items:    []string{},
		}
		plan.Status.SetCondition(conversionTempStorageIncomplete)
		return nil
	}

	// Validate that storageSize is a valid Kubernetes resource quantity
	requestedQty, err := resource.ParseQuantity(storageSize)
	if err != nil {
		conversionTempStorageSizeInvalid := libcnd.Condition{
			Type:     NotValid,
			Status:   True,
			Category: api.CategoryCritical,
			Message:  fmt.Sprintf("ConversionTempStorageSize '%s' is not a valid Kubernetes resource quantity: %v", storageSize, err),
			Items:    []string{},
		}
		plan.Status.SetCondition(conversionTempStorageSizeInvalid)
		r.Log.Info("Conversion temp storage size is invalid", "error", err.Error(), "size", storageSize, "plan", plan.Name, "namespace", plan.Namespace)
		return nil
	}

	// Validate that the StorageClass exists in the cluster (conversion runs on destination/target)
	sc := &storagev1.StorageClass{}
	if err := r.Get(context.Background(), client.ObjectKey{Name: storageClass}, sc); err != nil {
		if k8serr.IsNotFound(err) {
			plan.Status.SetCondition(libcnd.Condition{
				Type:     NotValid,
				Status:   True,
				Category: api.CategoryCritical,
				Message:  fmt.Sprintf("ConversionTempStorageClass %q not found in the cluster. The conversion PVC will remain Pending and the migration will hang.", storageClass),
				Items:    []string{},
			})
			r.Log.Info("Conversion temp storage class not found", "storageClass", storageClass, "plan", plan.Name, "namespace", plan.Namespace)
			return nil
		}
		return liberr.Wrap(err, "failed to get StorageClass", "storageClass", storageClass)
	}

	// Check CSIStorageCapacity when available: block migration if storage class
	// reports insufficient capacity for the requested conversion temp volume size.
	if err := r.validateConversionTempStorageCapacity(plan, storageClass, requestedQty); err != nil {
		return err
	}

	return nil
}

// validateConversionTempStorageCapacity checks CSIStorageCapacity for the given
// storage class. If any entry reports capacity sufficient for the requested size
// (MaximumVolumeSize or Capacity >= requested), the check passes. If entries exist
// but none have sufficient capacity, a blocking condition is set. If no entries
// exist for the storage class, an advisory warning is set.
func (r *Reconciler) validateConversionTempStorageCapacity(plan *api.Plan, storageClassName string, requested resource.Quantity) error {
	ctx := context.Background()
	list := &storagev1.CSIStorageCapacityList{}
	if err := r.List(ctx, list, client.InNamespace(core.NamespaceAll)); err != nil {
		r.Log.Info("Could not list CSIStorageCapacity (capacity check skipped)", "error", err.Error(), "storageClass", storageClassName)
		plan.Status.SetCondition(libcnd.Condition{
			Type:     NotValid,
			Status:   True,
			Category: api.CategoryAdvisory,
			Message:  fmt.Sprintf("Storage capacity for ConversionTempStorageClass %q could not be verified. Ensure sufficient space is available.", storageClassName),
			Items:    []string{},
		})
		return nil
	}

	var matching []storagev1.CSIStorageCapacity
	for i := range list.Items {
		if list.Items[i].StorageClassName == storageClassName {
			matching = append(matching, list.Items[i])
		}
	}

	if len(matching) == 0 {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     NotValid,
			Status:   True,
			Category: api.CategoryAdvisory,
			Message:  fmt.Sprintf("No capacity information found for ConversionTempStorageClass %q. Ensure sufficient space is available.", storageClassName),
			Items:    []string{},
		})
		return nil
	}

	for _, cap := range matching {
		// Prefer MaximumVolumeSize (largest single volume); fall back to Capacity (available space).
		if cap.MaximumVolumeSize != nil && cap.MaximumVolumeSize.Cmp(requested) >= 0 {
			return nil
		}
		if cap.MaximumVolumeSize == nil && cap.Capacity != nil && cap.Capacity.Cmp(requested) >= 0 {
			return nil
		}
	}

	// Have capacity info but no entry can satisfy the requested size
	plan.Status.SetCondition(libcnd.Condition{
		Type:     NotValid,
		Status:   True,
		Category: api.CategoryCritical,
		Message:  fmt.Sprintf("Insufficient space in storage class %q for conversion temp storage (requested %s). Migration may fail.", storageClassName, requested.String()),
		Items:    []string{},
	})
	r.Log.Info("Conversion temp storage capacity insufficient", "storageClass", storageClassName, "requested", requested.String(), "plan", plan.Name, "namespace", plan.Namespace)
	return nil
}

// validatePodSecurity checks if the controller namespace has restrictive pod security policies
// that may cause migration failures. This is a non-blocking warning.
func (r *Reconciler) validatePodSecurity(plan *api.Plan) error {
	// Get controller namespace from environment variable
	// POD_NAMESPACE should be set via fieldRef in the deployment template
	controllerNamespace := os.Getenv("POD_NAMESPACE")
	if controllerNamespace == "" {
		// Fallback to settings if available (loaded from POD_NAMESPACE env var)
		controllerNamespace = settings.Settings.Namespace
	}
	if controllerNamespace == "" {
		// Can't check if we don't know the controller namespace
		// POD_NAMESPACE should be set via fieldRef.fieldPath: metadata.namespace in the deployment
		r.Log.Info("Skipping pod security check: POD_NAMESPACE not set in controller pod",
			"plan", plan.Name,
			"planNamespace", plan.GetNamespace())
		return nil
	}

	// Log which namespace we're checking (for debugging)
	r.Log.Info("Checking pod security policy for controller namespace",
		"controllerNamespace", controllerNamespace,
		"plan", plan.Name,
		"planNamespace", plan.GetNamespace())

	// Read the namespace object
	ns := &core.Namespace{}
	err := r.Get(context.TODO(), client.ObjectKey{Name: controllerNamespace}, ns)
	if err != nil {
		if k8serr.IsNotFound(err) {
			// Namespace not found, skip check
			r.Log.Info("Skipping pod security check: namespace not found",
				"namespace", controllerNamespace)
			return nil
		}
		return liberr.Wrap(err, "failed to get controller namespace", "namespace", controllerNamespace)
	}

	// Check pod-security.kubernetes.io/enforce label
	enforceLabel := ns.Labels["pod-security.kubernetes.io/enforce"]
	isRestricted := false

	r.Log.Info("Checking pod security policy",
		"namespace", controllerNamespace,
		"enforceLabel", enforceLabel,
		"plan", plan.Name)

	if enforceLabel == "restricted" {
		isRestricted = true
		r.Log.Info("Detected restricted pod security policy from namespace label",
			"namespace", controllerNamespace,
			"label", "pod-security.kubernetes.io/enforce",
			"value", enforceLabel,
			"plan", plan.Name)
	}

	// If restricted policies detected, add a warning condition (non-blocking)
	if isRestricted {
		restrictedPodSecurity := libcnd.Condition{
			Type:     RestrictedPodSecurity,
			Status:   True,
			Category: Warn, // Non-blocking warning
			Message:  fmt.Sprintf("Namespace '%s' where MTV is installed may be restricted, causing migration to fail. Disable SCC label synchronization and apply the privileged label.", controllerNamespace),
			Items:    []string{},
		}
		plan.Status.SetCondition(restrictedPodSecurity)
		r.Log.Info("Restricted pod security policy detected - warning condition added",
			"namespace", controllerNamespace,
			"plan", plan.Name)
	} else {
		r.Log.Info("No restricted pod security policy detected",
			"namespace", controllerNamespace,
			"enforceLabel", enforceLabel,
			"plan", plan.Name)
	}

	return nil
}

// vmUsesVddk checks if the VM requires VDDK for migration (i.e., if any disk doesn't use storage offload).
// Xcopy, NFS copy and CSI import are considered valid offload methods.
func (r *Reconciler) vmUsesVddk(storageMap *api.StorageMap, vsphereVM *vsphere.VM, vmName string) (bool, error) {
	for _, disk := range vsphereVM.Disks {
		mapping, found := storageMap.FindStorage(disk.Datastore.ID)
		if !found {
			continue // Another validation will handle this
		}
		if mapping.OffloadPlugin == nil {
			return true, nil
		}
		if mapping.OffloadPlugin.VSphereXcopyPluginConfig != nil {
			continue
		}
		if mapping.OffloadPlugin.VSphereNfsCopyPluginConfig != nil {
			continue
		}
		if mapping.OffloadPlugin.CsiVolumeImport != nil {
			continue
		}
		return true, nil
	}

	return false, nil
}

// checkConversionResumable sets the ConversionResumable condition on plans
// whose migration failed after disk copy completed (DisksCopied=true).
// Works for any provider where copy and conversion are separate phases.
func (r *Reconciler) checkConversionResumable(plan *api.Plan) {
	plan.Status.DeleteCondition(ConversionResumable)

	if !plan.Status.HasCondition(Failed) {
		return
	}

	resumableVMs := []string{}
	for _, vm := range plan.Status.Migration.VMs {
		if !vm.DisksCopied {
			continue
		}
		if !vm.HasCondition(api.ConditionFailed) {
			continue
		}
		resumableVMs = append(resumableVMs, vm.Name)
	}

	if len(resumableVMs) == 0 {
		return
	}

	plan.Status.SetCondition(libcnd.Condition{
		Type:     ConversionResumable,
		Status:   True,
		Durable:  true,
		Category: api.CategoryAdvisory,
		Message: fmt.Sprintf(
			"%d VM(s) have migrated disks available for conversion resume: %s",
			len(resumableVMs),
			strings.Join(resumableVMs, ", ")),
	})
}

// effectiveTargetName returns the destination name for a plan entry: explicit targetName, else the DNS1123-compatible source name, else "" (sanitized at runtime, not checkable).
func effectiveTargetName(sourceName, targetName string) string {
	if targetName != "" {
		return targetName
	}
	if len(k8svalidation.IsDNS1123Subdomain(sourceName)) > 0 {
		return ""
	}
	return sourceName
}
