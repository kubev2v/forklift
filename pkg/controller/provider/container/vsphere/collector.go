package vsphere

import (
	"context"
	"fmt"
	"net/http"
	liburl "net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kubev2v/forklift/pkg/settings"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	model "github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libmodel "github.com/kubev2v/forklift/pkg/lib/inventory/model"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	libvsphere "github.com/kubev2v/forklift/pkg/lib/vsphere"
	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/vapi/rest"
	"github.com/vmware/govmomi/vapi/tags"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/types"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Settings
const (
	// Connect retry delay.
	RetryDelay = time.Second * 5
	// Max object in each update.
	MaxObjectUpdates = 10000
	// Connection timeout for provider operations.
	ConnectionTimeout = 30 * time.Second
)

// Types
const (
	Folder          = "Folder"
	VirtualMachine  = "VirtualMachine"
	Datacenter      = "Datacenter"
	Cluster         = "ClusterComputeResource"
	ComputeResource = "ComputeResource"
	Host            = "HostSystem"
	Network         = "Network"
	OpaqueNetwork   = "OpaqueNetwork"
	DVPortGroup     = "DistributedVirtualPortgroup"
	DVSwitch        = "VmwareDistributedVirtualSwitch"
	Datastore       = "Datastore"
	ResourcePool    = "ResourcePool"
	VirtualApp      = "VirtualApp"
)

// Fields
const (
	// Common
	fName      = "name"
	fParent    = "parent"
	fHost      = "host"
	fNetwork   = "network"
	fDatastore = "datastore"
	// Folders
	fVmFolder    = "vmFolder"
	fHostFolder  = "hostFolder"
	fNetFolder   = "networkFolder"
	fDsFolder    = "datastoreFolder"
	fChildEntity = "childEntity"
	// Cluster
	fDasEnabled    = "configuration.dasConfig.enabled"
	fDasVmCfg      = "configuration.dasVmConfig"
	fDrsEnabled    = "configuration.drsConfig.enabled"
	fDrsVmBehavior = "configuration.drsConfig.defaultVmBehavior"
	fDrsVmCfg      = "configuration.drsVmConfig"
	// Host
	fVm                      = "vm"
	fOverallStatus           = "overallStatus"
	fProductName             = "config.product.name"
	fProductVersion          = "config.product.version"
	fVSwitch                 = "config.network.vswitch"
	fPortGroup               = "config.network.portgroup"
	fPNIC                    = "config.network.pnic"
	fVNIC                    = "config.network.vnic"
	fVirtualNicManagerNet    = "config.virtualNicManagerInfo.netConfig"
	fTimezone                = "config.dateTimeInfo.timeZone.name"
	fInMaintMode             = "summary.runtime.inMaintenanceMode"
	fCpuSockets              = "summary.hardware.numCpuPkgs"
	fCpuCores                = "summary.hardware.numCpuCores"
	fHostCpuModel            = "summary.hardware.cpuModel"
	fHostSystemInfo          = "hardware.systemInfo"
	fHostMemorySize          = "summary.hardware.memorySize"
	fThumbprint              = "summary.config.sslThumbprint"
	fMgtServerIp             = "summary.managementServerIp"
	fScsiLun                 = "config.storageDevice.scsiLun"
	fHostBusAdapter          = "config.storageDevice.hostBusAdapter"
	fScsiTopology            = "config.storageDevice.scsiTopology.adapter"
	fPciDevice               = "hardware.pciDevice"
	fMultipathInfo           = "config.storageDevice.multipathInfo"
	fNvmeTopology            = "config.storageDevice.nvmeTopology.adapter"
	fAdvancedOption          = "configManager.advancedOption"
	fmodel                   = "hardware.systemInfo.model"
	fvendor                  = "hardware.systemInfo.vendor"
	fVMotionSupported        = "capability.vmotionSupported"
	fStorageVMotionSupported = "capability.storageVMotionSupported"
	// Network
	fTag     = "tag"
	fSummary = "summary"
	// PortGroup
	fDVSwitch     = "config.distributedVirtualSwitch"
	fDVSwitchVlan = "config.defaultPortConfig"
	fKey          = "key"
	// DV Switch
	fDVSwitchHost   = "config.host"
	fDVSwitchConfig = "config"
	// ResourcePool
	fResourcePool = "resourcePool"
	// Datastore
	fDsType                           = "summary.type"
	fCapacity                         = "summary.capacity"
	fFreeSpace                        = "summary.freeSpace"
	fAccessible                       = "summary.accessible"
	fDsMaintMode                      = "summary.maintenanceMode"
	fVmfsExtent                       = "info"
	fDsCapabilityStorageIORMSupported = "capability.storageIORMSupported"
	fIormConfiguration                = "iormConfiguration"
	// VM
	fUUID                     = "config.uuid"
	fInstanceUUID             = "config.instanceUuid"
	fFirmware                 = "config.firmware"
	fAnnotation               = "config.annotation"
	fFtInfo                   = "config.ftInfo"
	fBootOptions              = "config.bootOptions"
	fCpuAffinity              = "config.cpuAffinity"
	fCpuHotAddEnabled         = "config.cpuHotAddEnabled"
	fCpuHotRemoveEnabled      = "config.cpuHotRemoveEnabled"
	fMemoryHotAddEnabled      = "config.memoryHotAddEnabled"
	fNumCpu                   = "config.hardware.numCPU"
	fNumCoresPerSocket        = "config.hardware.numCoresPerSocket"
	fMemorySize               = "config.hardware.memoryMB"
	fDevices                  = "config.hardware.device"
	fExtraConfig              = "config.extraConfig"
	fVAppProduct              = "config.vAppConfig.product"
	fNestedHVEnabled          = "config.nestedHVEnabled"
	fChangeTracking           = "config.changeTrackingEnabled"
	fGuestName                = "summary.config.guestFullName"
	fGuestNameFromVmwareTools = "guest.guestFullName"
	fGuestID                  = "summary.guest.guestId"
	fTpmPresent               = "summary.config.tpmPresent"
	fBalloonedMemory          = "summary.quickStats.balloonedMemory"
	fVmIpAddress              = "summary.guest.ipAddress"
	fStorageUsed              = "summary.storage.committed"
	fRuntimeHost              = "runtime.host"
	fPowerState               = "runtime.powerState"
	fConnectionState          = "runtime.connectionState"
	fConsolidationNeeded      = "runtime.consolidationNeeded"
	fSnapshot                 = "snapshot"
	fIsTemplate               = "config.template"
	fGuestNet                 = "guest.net"
	fGuestDisk                = "guest.disk"
	fGuestIpStack             = "guest.ipStack"
	fHostName                 = "guest.hostName"
	// fToolsStatus is deprecated since vSphere API 4.0; use fToolsRunningStatus instead
	fToolsStatus        = "guest.toolsStatus"
	fToolsRunningStatus = "guest.toolsRunningStatus"
	// fToolsVersionStatus is deprecated since vSphere API 5.1; use fToolsVersionStatus2 for more detailed status
	fToolsVersionStatus = "guest.toolsVersionStatus2"
	fAvailableField     = "availableField"
	fCustomValue        = "customValue"
)

// Selections
const (
	TraverseFolders = "traverseFolders"
	TraverseVApps   = "TraverseVApps"
)

// Actions
const (
	Enter  = "enter"
	Leave  = "leave"
	Modify = "modify"
	Assign = "assign"
)

// Datacenter/VM traversal Spec.
var TsDatacenterVM = &types.TraversalSpec{
	Type: Datacenter,
	Path: fVmFolder,
	SelectSet: []types.BaseSelectionSpec{
		&types.SelectionSpec{
			Name: TraverseFolders,
		},
	},
}

// Datacenter/Host traversal Spec.
var TsDatacenterHost = &types.TraversalSpec{
	Type: Datacenter,
	Path: fHostFolder,
	SelectSet: []types.BaseSelectionSpec{
		&types.SelectionSpec{
			Name: TraverseFolders,
		},
	},
}

// ComputeResource/Host traversal Spec.
var TsComputeResourceHost = &types.TraversalSpec{
	Type: ComputeResource,
	Path: fHost,
	SelectSet: []types.BaseSelectionSpec{
		&types.SelectionSpec{
			Name: TraverseFolders,
		},
	},
}

// Datacenter/Host traversal Spec.
var TsDatacenterNet = &types.TraversalSpec{
	Type: Datacenter,
	Path: fNetFolder,
	SelectSet: []types.BaseSelectionSpec{
		&types.SelectionSpec{
			Name: TraverseFolders,
		},
	},
}

// Datacenter/Datastore traversal Spec.
var TsDatacenterDatastore = &types.TraversalSpec{
	Type: Datacenter,
	Path: fDsFolder,
	SelectSet: []types.BaseSelectionSpec{
		&types.SelectionSpec{
			Name: TraverseFolders,
		},
	},
}

// Datacenter/nested VApp traversal Spec.
var TsDatacenterNestedVApp = &types.TraversalSpec{
	SelectionSpec: types.SelectionSpec{
		Name: TraverseVApps, // Unique name for this TraversalSpec
	},
	Type: ResourcePool,  // vApps are ResourcePools in vSphere
	Path: fResourcePool, // Traverse nested resource pools
	SelectSet: []types.BaseSelectionSpec{
		&types.SelectionSpec{
			Name: TraverseVApps, // Recursively traverse nested vApps
		},
		TsDatacenterVApp, // Traverse VMs in the vApp
	},
}

// Datacenter/root VApp traversal Spec.
var TsDatacenterVApp = &types.TraversalSpec{
	Type: ResourcePool,
	Path: fVm,
	SelectSet: []types.BaseSelectionSpec{
		&types.SelectionSpec{
			Name: TraverseFolders,
		},
	},
}

// ComputeResource root resource pool (standalone ESXi / non-cluster).
var TsComputeResourcePool = &types.TraversalSpec{
	Type: ComputeResource,
	Path: fResourcePool,
	SelectSet: []types.BaseSelectionSpec{
		&types.SelectionSpec{
			Name: TraverseVApps,
		},
	},
}

// ClusterComputeResource root resource pool.
var TsClusterResourcePool = &types.TraversalSpec{
	Type: Cluster,
	Path: fResourcePool,
	SelectSet: []types.BaseSelectionSpec{
		&types.SelectionSpec{
			Name: TraverseVApps,
		},
	},
}

// Root Folder traversal Spec
var TsRootFolder = &types.TraversalSpec{
	SelectionSpec: types.SelectionSpec{
		Name: TraverseFolders,
	},
	Type: Folder,
	Path: fChildEntity,
	SelectSet: []types.BaseSelectionSpec{
		&types.SelectionSpec{
			Name: TraverseFolders,
		},
		TsComputeResourceHost,
		TsComputeResourcePool,
		TsClusterResourcePool,
		TsDatacenterVM,
		TsDatacenterHost,
		TsDatacenterNet,
		TsDatacenterDatastore,
		TsDatacenterVApp,
		TsDatacenterNestedVApp,
	},
}

// A VMWare collector.
type Collector struct {
	// The vsphere url.
	url string
	// Provider
	provider *api.Provider
	// Credentials secret: {user:,password}.
	secret *core.Secret
	// DB client.
	db libmodel.DB
	// logger.
	log logging.LevelLogger
	// client.
	client     *govmomi.Client
	restClient *rest.Client
	// cancel function.
	cancel func()
	// has parity. Atomic: written by the update loop goroutine and read by
	// reconcilers through HasParity().
	parity atomic.Bool
	// Cached missing privileges from the last check.
	missingPrivs   *privilegeCheckResult
	missingPrivsMu *sync.RWMutex
	// Committed provider-global custom field definitions (keyed by field key)
	// so repeated per-VM upserts can be skipped via in-memory comparison.
	customFieldDefs   map[int32]model.CustomFieldDef
	customFieldDefsMu *sync.RWMutex
	// The resolved datacenter for scoped collection; nil for unrestricted providers.
	datacenter *object.Datacenter
}

// New collector.
func New(db libmodel.DB, provider *api.Provider, secret *core.Secret) *Collector {
	nlog := logging.WithName("collector|vsphere").WithValues(
		"provider",
		path.Join(
			provider.GetNamespace(),
			provider.GetName()))
	return &Collector{
		url:               provider.Spec.URL,
		provider:          provider,
		secret:            secret,
		db:                db,
		log:               nlog,
		missingPrivsMu:    &sync.RWMutex{},
		customFieldDefs:   map[int32]model.CustomFieldDef{},
		customFieldDefsMu: &sync.RWMutex{},
	}
}

// The name.
func (r *Collector) Name() string {
	url, err := liburl.Parse(r.url)
	if err == nil {
		return url.Host
	}

	return r.url
}

// The owner.
func (r *Collector) Owner() meta.Object {
	return r.provider
}

// Get the DB.
func (r *Collector) DB() libmodel.DB {
	return r.db
}

// Reset.
func (r *Collector) Reset() {
	r.parity.Store(false)
}

// Reset.
func (r *Collector) HasParity() bool {
	return r.parity.Load()
}

// MissingPrivileges returns the cached privilege check results.
// The bool indicates whether the check has completed.
func (r *Collector) MissingPrivileges() ([]MissingPrivileges, bool) {
	r.missingPrivsMu.RLock()
	defer r.missingPrivsMu.RUnlock()
	if r.missingPrivs == nil {
		return nil, false
	}
	return r.missingPrivs.missing, true
}

// Follow
func (r *Collector) Follow(moRef interface{}, p []string, dst interface{}) error {
	ref, ok := moRef.(types.ManagedObjectReference)
	if !ok {
		return fmt.Errorf("reference must be of type ManagedObjectReference")
	}

	ctx := context.Background()
	ctx, cancel := context.WithTimeout(ctx, ConnectionTimeout)
	defer cancel()
	client, err := r.buildClient(ctx)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	return client.RetrieveOne(ctx, ref, p, dst)
}

// Test connect/logout.
func (r *Collector) Test() (status int, err error) {
	ctx := context.Background()
	ctx, cancel := context.WithTimeout(ctx, ConnectionTimeout)
	defer cancel()
	status, err = r.connect(ctx)
	if err == nil {
		r.close()
	}

	return
}

// NO-OP
func (r *Collector) Version() (_, _, _, _ string, err error) {
	return
}

// Start the collector.
func (r *Collector) Start() error {
	ctx := context.Background()
	ctx, r.cancel = context.WithCancel(ctx)
	start := func() {
	try:
		for {
			select {
			case <-ctx.Done():
				break try
			default:
				err := r.getUpdates(ctx)
				if err != nil {
					r.log.Error(
						err,
						"start failed.",
						"retry",
						RetryDelay)
					time.Sleep(RetryDelay)
					continue try
				}
				break try
			}
		}
	}

	go start()

	return nil
}

// Shutdown the collector.
func (r *Collector) Shutdown() {
	r.log.Info("Shutdown.")
	if r.cancel != nil {
		r.cancel()
	}
}

// Get object updates.
//  1. connect.
//  2. apply updates.
//
// Blocks waiting on updates until canceled.
func (r *Collector) getUpdates(ctx context.Context) error {
	_, err := r.connect(ctx)
	if err != nil {
		return err
	}
	defer r.close()
	r.checkAndCachePermissions(ctx)

	permCtx, cancelPerm := context.WithCancel(ctx)
	defer cancelPerm()

	go func() {
		ticker := time.NewTicker(PrivilegeCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-permCtx.Done():
				return
			case <-ticker.C:
				r.checkAndCachePermissions(permCtx)
			}
		}
	}()

	about := r.client.ServiceContent.About
	err = r.db.Insert(
		&model.About{
			APIVersion:   about.ApiVersion,
			Product:      about.LicenseProductName,
			InstanceUuid: about.InstanceUuid,
		})
	if err != nil {
		return err
	}
	pc := property.DefaultCollector(r.client.Client)
	pc, err = pc.Create(ctx)
	if err != nil {
		return liberr.Wrap(err)
	}
	defer func() {
		err := pc.Destroy(context.Background())
		if err != nil {
			r.log.Error(err, "destroy failed.")
		}
	}()

	filter := r.filter(pc)
	_, err = pc.CreateFilter(ctx, filter.CreateFilter)
	if err != nil {
		return liberr.Wrap(err)
	}
	mark := time.Now()
	req := types.WaitForUpdatesEx{
		This:    pc.Reference(),
		Options: filter.Options,
	}
	var tx *libmodel.Tx
	watchList := []*libmodel.Watch{}
	defer func() {
		r.parity.Store(false)
		for _, w := range watchList {
			w.End()
		}
		if tx != nil {
			err := tx.End()
			if err != nil {
				r.log.Error(err, "tx end failed.")
			}
		}
	}()
	for {
		response, err := methods.WaitForUpdatesEx(ctx, r.client, &req)
		if err != nil {
			if ctx.Err() == context.Canceled {
				err = pc.CancelWaitForUpdates(context.Background())
				if err != nil {
					r.log.Error(
						err,
						"cancel wait for updates failed.")
				}

				break
			}
			return liberr.Wrap(err)
		}
		updateSet := response.Returnval
		if updateSet == nil {
			continue
		}
		req.Version = updateSet.Version
		tx, err = r.db.Begin()
		if err != nil {
			return err
		}
		for _, fs := range updateSet.FilterSet {
			err = r.apply(ctx, tx, fs.ObjectSet)
			if err != nil {
				r.log.Error(
					err,
					"apply changes failed.")
				break
			}
		}
		if err == nil {
			err = tx.Commit()
			if err != nil {
				r.log.Error(err, "tx commit failed.")
				r.resetCustomFieldDefs()
			}
		} else {
			if endErr := tx.End(); endErr != nil {
				r.log.Error(endErr, "tx rollback failed.")
			}
			r.resetCustomFieldDefs()
		}
		if err == nil && (updateSet.Truncated == nil || !*updateSet.Truncated) {
			if !r.parity.Swap(true) {
				r.log.Info(
					"Initial parity.",
					"duration",
					time.Since(mark))
				watchList = r.watch()
			}
		}
	}

	return nil
}

// rest.IsStatusError is a bare type assertion, so any wrapping defeats it.
// That's why we added the deliberate string check.
func isRestUnauthorized(err error) bool {
	return rest.IsStatusError(err, http.StatusUnauthorized) ||
		(err != nil && strings.Contains(err.Error(), "401 Unauthorized"))
}

func (r *Collector) withRestRetry(ctx context.Context, restClient *rest.Client, fn func() error) error {
	err := fn()
	if err == nil || !isRestUnauthorized(err) {
		return err
	}
	r.log.Info("CIS REST session unauthorized, re-authenticating")
	restClient.SessionID("")
	if loginErr := restClient.Login(ctx, liburl.UserPassword(r.user(), r.password())); loginErr != nil {
		return liberr.Wrap(loginErr)
	}
	return fn()
}

func (r *Collector) getVMsWithTags(ctx context.Context) (map[string][]model.Tag, error) {
	restClient := r.restClient
	if restClient == nil {
		return make(map[string][]model.Tag), nil
	}
	tagManager := tags.NewManager(restClient)

	// Step 1: List all tag IDs (single API call).
	var tagIDs []string
	err := r.withRestRetry(ctx, restClient, func() error {
		var listErr error
		tagIDs, listErr = tagManager.ListTags(ctx)
		return listErr
	})
	if err != nil {
		r.log.Error(err, "Failed to list tags")
		return nil, err
	}

	if len(tagIDs) == 0 {
		return make(map[string][]model.Tag), nil
	}

	// Step 2: Get attached objects in a single batch API call and filter to
	// only tags that are attached to at least one VirtualMachine.
	var attachedObjectsList []tags.AttachedObjects
	err = r.withRestRetry(ctx, restClient, func() error {
		var listErr error
		attachedObjectsList, listErr = tagManager.ListAttachedObjectsOnTags(ctx, tagIDs)
		return listErr
	})
	if err != nil {
		r.log.Error(err, "Failed to retrieve attached objects for tags", "tagCount", len(tagIDs))
		return nil, err
	}

	type vmAttachment struct {
		tagID string
		vmIDs []string
	}
	var vmAttachments []vmAttachment
	vmRelevantTagIDs := make(map[string]struct{})

	for _, attached := range attachedObjectsList {
		var vmIDs []string
		for _, resource := range attached.ObjectIDs {
			if resource.Reference().Type == VirtualMachine {
				vmIDs = append(vmIDs, resource.Reference().Value)
			}
		}
		if len(vmIDs) > 0 {
			vmAttachments = append(vmAttachments, vmAttachment{tagID: attached.TagID, vmIDs: vmIDs})
			vmRelevantTagIDs[attached.TagID] = struct{}{}
		}
	}

	if len(vmRelevantTagIDs) == 0 {
		return make(map[string][]model.Tag), nil
	}

	// Step 3: Fetch tag details only for VM-relevant tags, concurrently.
	type tagResult struct {
		tag tags.Tag
		err error
	}
	relevantIDs := make([]string, 0, len(vmRelevantTagIDs))
	for id := range vmRelevantTagIDs {
		relevantIDs = append(relevantIDs, id)
	}

	results := make([]tagResult, len(relevantIDs))
	concurrency := settings.Settings.VsphereTagFetchConcurrency
	if concurrency <= 0 {
		concurrency = settings.DefaultVsphereTagFetchConcurrency
	}
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup

	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var firstErr error
	var firstErrOnce sync.Once

	for i, id := range relevantIDs {
		wg.Add(1)
		go func(idx int, tagID string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-fetchCtx.Done():
				return
			}
			defer func() { <-sem }()

			// No re-auth here: concurrent 401s would flood login. Next cycle recovers.
			tag, err := tagManager.GetTag(fetchCtx, tagID)
			if err != nil {
				firstErrOnce.Do(func() {
					firstErr = err
					cancel()
				})
				results[idx] = tagResult{err: err}
				return
			}
			results[idx] = tagResult{tag: *tag}
		}(i, id)
	}
	wg.Wait()

	if firstErr != nil {
		r.log.Error(firstErr, "Failed to retrieve tag details")
		return nil, firstErr
	}

	tagDetailsMap := make(map[string]tags.Tag, len(relevantIDs))
	for _, res := range results {
		if res.tag.ID == "" {
			continue
		}
		tagDetailsMap[res.tag.ID] = res.tag
	}

	// Step 4: Combine tag details + attachments locally.
	vmTagsMap := make(map[string][]model.Tag)
	for _, att := range vmAttachments {
		tag, ok := tagDetailsMap[att.tagID]
		if !ok {
			continue
		}
		tagDetails := model.Tag{
			ID:          tag.ID,
			Description: tag.Description,
			Name:        tag.Name,
			CategoryID:  tag.CategoryID,
			UsedBy:      tag.UsedBy,
		}
		for _, vmID := range att.vmIDs {
			vmTagsMap[vmID] = append(vmTagsMap[vmID], tagDetails)
		}
	}

	return vmTagsMap, nil
}

func (r *Collector) updateVMWithTags(tx *libmodel.Tx, vmID string, vmTagsMap map[string][]model.Tag) error {
	vm := &model.VM{
		Base: model.Base{
			ID: vmID,
		},
	}
	err := tx.Get(vm)
	if err != nil {
		r.log.Error(err, "Failed to retrieve VM from DB", "VMID", vm.ID)
		return err
	}

	if tags, found := vmTagsMap[vm.ID]; found {
		if !tagsEqual(tags, vm.Tags) {
			vm.Tags = make([]model.Tag, len(tags))
			copy(vm.Tags, tags)
			err = tx.Update(vm)
			if err != nil {
				r.log.Error(err, "Failed to update VM with tags", "VMID", vm.ID)
				return err
			}
		}
	} else if len(vm.Tags) > 0 { // VM no longer in vmTagsMap - clear stale tags

		vm.Tags = nil
		err = tx.Update(vm)
		if err != nil {
			r.log.Error(err, "Failed to clear VM tags", "VMID", vm.ID)
			return err
		}
	}

	return nil
}

// Add model watches.
func (r *Collector) watch() (list []*libmodel.Watch) {
	// Cluster
	w, err := r.db.Watch(
		&model.Cluster{},
		&ClusterEventHandler{
			DB:  r.db,
			log: r.log,
		})
	if err != nil {
		r.log.Error(
			err,
			"create (cluster) watch failed.")
	} else {
		list = append(list, w)
	}
	// Host
	w, err = r.db.Watch(
		&model.Host{},
		&HostEventHandler{
			DB:  r.db,
			log: r.log,
		})
	if err != nil {
		r.log.Error(
			err,
			"create (host) watch failed.")
	} else {
		list = append(list, w)
	}
	// VM
	w, err = r.db.Watch(
		&model.VM{},
		&VMEventHandler{
			Provider: r.provider,
			DB:       r.db,
			log:      r.log,
		})
	if err != nil {
		r.log.Error(
			err,
			"create (VM) watch failed.")
	} else {
		list = append(list, w)
	}

	return
}

// Build the client.
func (r *Collector) connect(ctx context.Context) (status int, err error) {
	r.close()
	r.client, err = r.buildClient(ctx)
	if err != nil {
		if strings.Contains(err.Error(), "incorrect") && strings.Contains(err.Error(), "password") {
			return http.StatusUnauthorized, err
		}
		return
	}

	if err = r.validateServerType(); err != nil {
		r.close()
		return
	}

	if err = r.resolveDatacenter(ctx); err != nil {
		r.close()
		return
	}

	if r.client.IsVC() {
		r.restClient = rest.NewClient(r.client.Client)
		userInfo := liburl.UserPassword(r.user(), r.password())
		err = r.restClient.Login(ctx, userInfo)
		if err != nil {
			r.close()
			return 0, liberr.Wrap(err)
		}
	}
	return http.StatusOK, nil
}

func (r *Collector) validateServerType() error {
	sdkEndpoint := r.provider.Spec.Settings[api.SDK]
	isVC := r.client.IsVC()
	if sdkEndpoint == api.VCenter && !isVC {
		return liberr.New("provider sdkEndpoint is set to vCenter but the URL points to an ESXi host")
	}
	if sdkEndpoint == api.ESXI && isVC {
		return liberr.New("provider sdkEndpoint is set to ESXi but the URL points to a vCenter server")
	}
	return nil
}

// resolveDatacenter resolves the configured datacenter and its inventory path.
func (r *Collector) resolveDatacenter(ctx context.Context) (err error) {
	r.datacenter = nil
	name := r.provider.Spec.Settings[api.Datacenter]
	if name == "" {
		return
	}
	dc, err := find.NewFinder(r.client.Client).Datacenter(ctx, name)
	if err != nil {
		return liberr.Wrap(
			err,
			fmt.Sprintf("datacenter '%s' not found in vCenter", name),
			"datacenter",
			name)
	}
	r.datacenter = dc
	return
}

// Build the client.
func (r *Collector) buildClient(ctx context.Context) (*govmomi.Client, error) {
	return libvsphere.ConnectProvider(ctx, r.url, r.user(), r.password(), r.thumbprint(), r.secret)
}

// Close connections.
func (r *Collector) close() {
	if r.restClient != nil {
		_ = r.restClient.Logout(context.TODO())
		r.restClient = nil
	}
	if r.client != nil {
		_ = r.client.Logout(context.TODO())
		r.client.CloseIdleConnections()
		r.client = nil
	}
}

// User.
func (r *Collector) user() string {
	if user, found := r.secret.Data["user"]; found {
		return string(user)
	}

	return ""
}

// Password.
func (r *Collector) password() string {
	if password, found := r.secret.Data["password"]; found {
		return string(password)
	}

	return ""
}

// Thumbprint.
func (r *Collector) thumbprint() string {
	return r.provider.Status.Fingerprint
}

// Build the object Spec filter.
func (r *Collector) filter(pc *property.Collector) *property.WaitFilter {
	return &property.WaitFilter{
		CreateFilter: types.CreateFilter{
			// Adapters replace complete property values, including collections.
			// Keep nested changes as whole-property updates rather than element deltas.
			PartialUpdates: false,
			This:           pc.Reference(),
			Spec: types.PropertyFilterSpec{
				ObjectSet: []types.ObjectSpec{
					r.objectSpec(),
				},
				PropSet: r.propertySpec(),
			},
		},
		WaitOptions: property.WaitOptions{Options: &types.WaitOptions{
			MaxObjectUpdates: MaxObjectUpdates}},
	}
}

// Build the object Spec.
// If a datacenter has not been specified, this traverses
// the entire vCenter/ESXi. Otherwise, it traverses the
// inventory of the specified datacenter.
func (r *Collector) objectSpec() types.ObjectSpec {
	if r.datacenter != nil {
		return types.ObjectSpec{
			Obj: r.datacenter.Reference(),
			SelectSet: []types.BaseSelectionSpec{
				TsDatacenterVM,
				TsDatacenterHost,
				TsDatacenterNet,
				TsDatacenterDatastore,
				TsRootFolder,
			},
		}
	}
	return types.ObjectSpec{
		Obj: r.client.ServiceContent.RootFolder,
		SelectSet: []types.BaseSelectionSpec{
			TsRootFolder,
		},
	}
}

// Build the property Spec.
func (r *Collector) propertySpec() []types.PropertySpec {
	specs := []types.PropertySpec{
		{ // Folder
			Type: Folder,
			PathSet: []string{
				fName,
				fParent,
				fChildEntity,
			},
		},
		{ // Datacenter
			Type: Datacenter,
			PathSet: []string{
				fName,
				fParent,
				fVmFolder,
				fHostFolder,
				fNetFolder,
				fDsFolder,
			},
		},
		{ // ComputeResource
			Type: ComputeResource,
			PathSet: []string{
				fName,
				fParent,
				fHost,
			},
		},
		{ // Cluster
			Type: Cluster,
			PathSet: []string{
				fName,
				fParent,
				fDasEnabled,
				fDasVmCfg,
				fDrsEnabled,
				fDrsVmBehavior,
				fDrsVmCfg,
				fHost,
				fNetwork,
				fDatastore,
			},
		},
		{ // Host
			Type: Host,
			PathSet: []string{
				fName,
				fParent,
				fOverallStatus,
				fProductName,
				fProductVersion,
				fThumbprint,
				fTimezone,
				fMgtServerIp,
				fInMaintMode,
				fCpuSockets,
				fCpuCores,
				fHostCpuModel,
				fHostSystemInfo,
				fHostMemorySize,
				fDatastore,
				fNetwork,
				fVSwitch,
				fPortGroup,
				fPNIC,
				fVNIC,
				fVirtualNicManagerNet,
				fScsiLun,
				fAdvancedOption,
				fHostBusAdapter,
				fScsiTopology,
				fPciDevice,
				fMultipathInfo,
				fmodel,
				fvendor,
				fVMotionSupported,
				fStorageVMotionSupported,
			},
		},
		{ // Network
			Type: Network,
			PathSet: []string{
				fName,
				fParent,
				fTag,
			},
		},
		{
			Type: OpaqueNetwork,
			PathSet: []string{
				fName,
				fParent,
				fTag,
				fSummary,
			},
		},
		{
			Type: DVPortGroup,
			PathSet: []string{
				fName,
				fDVSwitch,
				fDVSwitchVlan,
				fTag,
				fKey,
			},
		},
		{
			Type: DVSwitch,
			PathSet: []string{
				fName,
				fParent,
				fDVSwitchHost,
				fDVSwitchConfig,
			},
		},
		{ // Datastore
			Type: Datastore,
			PathSet: []string{
				fName,
				fParent,
				fDsType,
				fCapacity,
				fFreeSpace,
				fAccessible,
				fDsMaintMode,
				fVmfsExtent,
				fHost,
				fDsCapabilityStorageIORMSupported,
				fIormConfiguration,
			},
		},
		{ // ResourcePool
			Type: ResourcePool,
			PathSet: []string{
				fName,
				fParent,
			},
		},
		{ // VirtualApp (ResourcePool subtype)
			Type: VirtualApp,
			PathSet: []string{
				fName,
				fParent,
			},
		},
		{ // VM
			Type:    VirtualMachine,
			PathSet: r.vmPathSet(),
		},
	}
	// HostStorageDeviceInfo.nvmeTopology was introduced in vSphere API 7.0.
	major, _, _ := strings.Cut(r.client.ServiceContent.About.ApiVersion, ".")
	if version, err := strconv.Atoi(major); err == nil && version >= 7 {
		for i := range specs {
			if specs[i].Type == Host {
				specs[i].PathSet = append(specs[i].PathSet, fNvmeTopology)
			}
		}
	}
	return specs
}

// vmPropertyDenylist lists properties that can never be excluded from
// the VM PathSet because they are required for migration to succeed.
var vmPropertyDenylist = map[string]bool{
	fName:            true,
	fParent:          true,
	fUUID:            true,
	fDevices:         true,
	fGuestNet:        true,
	fGuestIpStack:    true,
	fDatastore:       true,
	fNetwork:         true,
	fPowerState:      true,
	fConnectionState: true,
}

func (r *Collector) vmPathSet() []string {
	pathSet := []string{
		fName,
		fParent,
		fUUID,
		fInstanceUUID,
		fFirmware,
		fAnnotation,
		fFtInfo,
		fCpuAffinity,
		fBootOptions,
		fCpuHotAddEnabled,
		fCpuHotRemoveEnabled,
		fMemoryHotAddEnabled,
		fNumCpu,
		fNumCoresPerSocket,
		fMemorySize,
		fDevices,
		fGuestNet,
		fGuestDisk,
		fExtraConfig,
		fVAppProduct,
		fNestedHVEnabled,
		fGuestName,
		fGuestNameFromVmwareTools,
		fGuestID,
		fBalloonedMemory,
		fVmIpAddress,
		fStorageUsed,
		fDatastore,
		fNetwork,
		fRuntimeHost,
		fPowerState,
		fConnectionState,
		fConsolidationNeeded,
		fIsTemplate,
		fAnnotation,
		fSnapshot,
		fChangeTracking,
		fGuestIpStack,
		fHostName,
		fToolsStatus,
		fToolsRunningStatus,
		fToolsVersionStatus,
		fAvailableField,
		fCustomValue,
	}

	apiVer := strings.Split(r.client.ServiceContent.About.ApiVersion, ".")
	majorVal, _ := strconv.Atoi(apiVer[0])
	minorVal, _ := strconv.Atoi(apiVer[1])
	if majorVal > 6 || majorVal == 6 && minorVal >= 7 {
		pathSet = append(pathSet, fTpmPresent)
	}

	return r.filterVmPathSet(pathSet)
}

// filterVmPathSet removes excluded properties from the PathSet. Properties
// in the denylist are always preserved; a warning is logged if an operator
// attempts to exclude one.
func (r *Collector) filterVmPathSet(pathSet []string) []string {
	excluded := settings.Settings.VsphereExcludedVMProperties
	if len(excluded) == 0 {
		return pathSet
	}
	exclusionSet := make(map[string]bool, len(excluded))
	for _, p := range excluded {
		exclusionSet[strings.TrimSpace(p)] = true
	}
	filtered := make([]string, 0, len(pathSet))
	for _, p := range pathSet {
		if !exclusionSet[p] {
			filtered = append(filtered, p)
			continue
		}
		if vmPropertyDenylist[p] {
			if r.log != nil {
				r.log.Info("ignoring exclusion of denylisted VM property", "property", p)
			}
			filtered = append(filtered, p)
			continue
		}
	}
	return filtered
}

// Apply updates.
func (r *Collector) apply(ctx context.Context, tx *libmodel.Tx, updates []types.ObjectUpdate) (err error) {

	var vmTagsMap map[string][]model.Tag
	var vmTagsErr error
	var vmTagsFetched bool

	for _, u := range updates {
		switch string(u.Kind) {
		case Enter:
			err = r.applyEnter(tx, u)
		case Modify:
			err = r.applyModify(tx, u)
		case Leave:
			err = r.applyLeave(tx, u)
		}
		if err != nil {
			err = liberr.Wrap(err)
			break
		}

		if u.Obj.Type == VirtualMachine && string(u.Kind) != Leave {
			if !vmTagsFetched {
				vmTagsMap, vmTagsErr = r.getVMsWithTags(ctx)
				if vmTagsErr != nil {
					r.log.Error(vmTagsErr, "Failed to retrieve VMs with tags")
				}
				vmTagsFetched = true
			}

			if vmTagsErr == nil {
				err = r.updateVMWithTags(tx, u.Obj.Value, vmTagsMap)
				if err != nil {
					r.log.Error(err, "Failed to update VM tags")
					err = liberr.Wrap(err)
					break
				}
			}
		}
	}

	return
}

// Select the appropriate adapter.
func (r *Collector) selectAdapter(u types.ObjectUpdate) (Adapter, bool) {
	var adapter Adapter
	switch u.Obj.Type {
	case Folder:
		adapter = &FolderAdapter{
			model: model.Folder{
				Base: model.Base{
					ID: u.Obj.Value,
				},
			},
		}
	case Datacenter:
		dc := &DatacenterAdapter{
			model: model.Datacenter{
				Base: model.Base{
					ID: u.Obj.Value,
				},
			},
		}
		if r.datacenter != nil && u.Obj == r.datacenter.Reference() {
			dc.model.ScopeParentPath = dc.Decoded(path.Dir(r.datacenter.InventoryPath))
		}
		adapter = dc
	case ComputeResource:
		adapter = &ClusterAdapter{
			model: model.Cluster{
				Base: model.Base{
					Variant: model.ComputeResource,
					ID:      u.Obj.Value,
				},
			},
		}
	case Cluster:
		adapter = &ClusterAdapter{
			model: model.Cluster{
				Base: model.Base{
					ID: u.Obj.Value,
				},
			},
		}
	case Host:
		adapter = &HostAdapter{
			model: model.Host{
				Base: model.Base{
					ID: u.Obj.Value,
				},
			},
		}
	case Network:
		adapter = &NetworkAdapter{
			model: model.Network{
				Base: model.Base{
					Variant: model.NetStandard,
					ID:      u.Obj.Value,
				},
			},
		}
	case OpaqueNetwork:
		adapter = &NetworkAdapter{
			model: model.Network{
				Base: model.Base{
					Variant: model.OpaqueNetwork,
					ID:      u.Obj.Value,
				},
			},
		}
	case DVPortGroup:
		adapter = &NetworkAdapter{
			model: model.Network{
				Base: model.Base{
					Variant: model.NetDvPortGroup,
					ID:      u.Obj.Value,
				},
			},
		}
	case DVSwitch:
		adapter = &DVSwitchAdapter{
			model: model.Network{
				Base: model.Base{
					Variant: model.NetDvSwitch,
					ID:      u.Obj.Value,
				},
			},
		}
	case Datastore:
		// when we get datastores from the ESXi SDK, their identifier may be in the
		// form of '10.11.12.13:/vol/virtv2v/function' which leads to invalid
		// endpoints in the inventory so we sanitize such identifiers
		datastoreId, changed := sanitize(u.Obj.Value)
		if changed {
			r.log.Info("sanitized datastore ID", "reported", u.Obj.Value, "sanitized", datastoreId)
		}
		adapter = &DatastoreAdapter{
			model: model.Datastore{
				Base: model.Base{
					ID: datastoreId,
				},
				// Assume accessible until summary.accessible says otherwise so a
				// partial update never leaves every datastore looking dead.
				Accessible: true,
			},
		}
	case ResourcePool:
		adapter = &ResourcePoolAdapter{
			model: model.ResourcePool{
				Base: model.Base{
					ID: u.Obj.Value,
				},
			},
		}
	case VirtualApp:
		adapter = &ResourcePoolAdapter{
			model: model.ResourcePool{
				Base: model.Base{
					Variant: model.VirtualApp,
					ID:      u.Obj.Value,
				},
			},
		}
	case VirtualMachine:
		adapter = &VmAdapter{
			model: model.VM{
				Base: model.Base{
					ID: u.Obj.Value,
				},
			},
		}
	default:
		r.log.Info("Unknown", "kind", u.Obj.Type)
		return nil, false
	}

	return adapter, true
}

// Object created.
func (r *Collector) applyEnter(tx *libmodel.Tx, u types.ObjectUpdate) error {
	adapter, selected := r.selectAdapter(u)
	if !selected {
		return nil
	}
	adapter.Apply(u)
	m := adapter.Model()
	err := tx.Insert(m)
	if err != nil {
		return liberr.Wrap(err)
	}
	err = r.upsertCustomFieldDefs(tx, u)
	if err != nil {
		return liberr.Wrap(err)
	}

	return nil
}

// Object modified.
func (r *Collector) applyModify(tx *libmodel.Tx, u types.ObjectUpdate) error {
	adapter, selected := r.selectAdapter(u)
	if !selected {
		return nil
	}
	m := adapter.Model()
	err := tx.Get(m)
	if err != nil {
		return liberr.Wrap(err)
	}
	adapter.Apply(u)
	err = tx.Update(m)
	if err != nil {
		return liberr.Wrap(err)
	}
	err = r.upsertCustomFieldDefs(tx, u)
	if err != nil {
		return liberr.Wrap(err)
	}

	return nil
}

// Upsert the custom field definitions reported on a VirtualMachine update
// into the provider-global CustomFieldDef table. The same global definition
// set is reported per-VM, so inserting by key naturally de-duplicates it.
//
// The set of definitions is provider-global and identical for every VM, so it
// is cached in memory. When the reported set matches the cache, the DB
// upserts are skipped entirely, avoiding repeated inserts on every VM update.
func (r *Collector) upsertCustomFieldDefs(tx *libmodel.Tx, u types.ObjectUpdate) (err error) {
	if u.Obj.Type != VirtualMachine {
		return nil
	}
	var reported []types.CustomFieldDef
	for _, p := range u.ChangeSet {
		if p.Name != fAvailableField {
			continue
		}
		customFields, ok := p.Val.(types.ArrayOfCustomFieldDef)
		if !ok {
			return nil
		}
		reported = customFields.CustomFieldDef
	}
	if len(reported) == 0 {
		return nil
	}

	incoming := make(map[int32]model.CustomFieldDef, len(reported))
	for _, f := range reported {
		incoming[f.Key] = model.CustomFieldDef{
			Name:              f.Name,
			Key:               f.Key,
			ManagedObjectType: f.ManagedObjectType,
		}
	}

	r.customFieldDefsMu.RLock()
	equal := equalCustomFieldDefs(r.customFieldDefs, incoming)
	r.customFieldDefsMu.RUnlock()
	if equal {
		return nil
	}

	for _, f := range reported {
		def := &model.CustomFieldDef{
			Name:              f.Name,
			Key:               f.Key,
			ManagedObjectType: f.ManagedObjectType,
		}
		if err = tx.Insert(def); err != nil {
			return liberr.Wrap(err)
		}
	}

	// The cache is updated in place. If the surrounding transaction is rolled
	// back, resetCustomFieldDefs drops it so a later retry reinserts the defs
	// rather than skipping them on a stale cache.
	r.customFieldDefsMu.Lock()
	r.customFieldDefs = incoming
	r.customFieldDefsMu.Unlock()

	return nil
}

// resetCustomFieldDefs drops the cached custom field definitions. It is called
// when the transaction that updated them is rolled back, so that the cache
// never reflects definitions that were not committed to the DB.
func (r *Collector) resetCustomFieldDefs() {
	r.customFieldDefsMu.Lock()
	r.customFieldDefs = map[int32]model.CustomFieldDef{}
	r.customFieldDefsMu.Unlock()
}

// equalCustomFieldDefs reports whether the two provider-global custom field
// definition sets are identical.
func equalCustomFieldDefs(a, b map[int32]model.CustomFieldDef) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok || av != bv {
			return false
		}
	}
	return true
}

// Object deleted.
func (r *Collector) applyLeave(tx *libmodel.Tx, u types.ObjectUpdate) error {
	var deleted model.Model
	switch u.Obj.Type {
	case Folder:
		deleted = &model.Folder{
			Base: model.Base{
				ID: u.Obj.Value,
			},
		}
	case Datacenter:
		deleted = &model.Datacenter{
			Base: model.Base{
				ID: u.Obj.Value,
			},
		}
	case Cluster:
		deleted = &model.Cluster{
			Base: model.Base{
				ID: u.Obj.Value,
			},
		}
	case Host:
		deleted = &model.Host{
			Base: model.Base{
				ID: u.Obj.Value,
			},
		}
	case Network, OpaqueNetwork, DVPortGroup, DVSwitch:
		deleted = &model.Network{
			Base: model.Base{
				ID: u.Obj.Value,
			},
		}
	case Datastore:
		datastoreId, _ := sanitize(u.Obj.Value)
		deleted = &model.Datastore{
			Base: model.Base{
				ID: datastoreId,
			},
		}
	case VirtualMachine:
		deleted = &model.VM{
			Base: model.Base{
				ID: u.Obj.Value,
			},
		}
	default:
		r.log.Info("Unknown", "kind", u.Obj.Type)
		return nil
	}
	err := tx.Delete(deleted)
	if err != nil {
		return liberr.Wrap(err)
	}

	return nil
}

func tagsEqual(a, b []model.Tag) bool {
	if len(a) != len(b) {
		return false
	}

	tagMap := make(map[string]model.Tag)
	for _, tag := range a {
		tagMap[tag.ID] = tag
	}

	for _, tag := range b {
		if existingTag, found := tagMap[tag.ID]; !found {
			return false
		} else if !tagsAreSame(existingTag, tag) {
			return false
		}
	}

	return true
}

func tagsAreSame(t1, t2 model.Tag) bool {
	if t1.Name != t2.Name || t1.Description != t2.Description ||
		t1.CategoryID != t2.CategoryID {
		return false
	}
	if len(t1.UsedBy) != len(t2.UsedBy) {
		return false
	}
	usedBySet := make(map[string]struct{}, len(t1.UsedBy))
	for _, u := range t1.UsedBy {
		usedBySet[u] = struct{}{}
	}
	for _, u := range t2.UsedBy {
		if _, exists := usedBySet[u]; !exists {
			return false
		}
	}

	return true
}
