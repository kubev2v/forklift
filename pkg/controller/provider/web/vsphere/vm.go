package vsphere

import (
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	model "github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/provider/web/base"
	libmodel "github.com/kubev2v/forklift/pkg/lib/inventory/model"
)

// Routes.
const (
	VMParam      = "vm"
	VMCollection = "vms"
	VMsRoot      = ProviderRoot + "/" + VMCollection
	VMRoot       = VMsRoot + "/:" + VMParam
)

// IncludeTemplatesParam is the query parameter that opts a VM list request
// into returning vSphere templates (marked with IsTemplate). Templates are
// excluded by default so they cannot be selected for regular plans.
const IncludeTemplatesParam = "includeTemplates"

// Virtual Machine handler.
type VMHandler struct {
	Handler
}

// Add routes to the `gin` router.
func (h *VMHandler) AddRoutes(e *gin.Engine) {
	e.GET(VMsRoot, h.List)
	e.GET(VMsRoot+"/", h.List)
	e.GET(VMRoot, h.Get)
}

// List resources in a REST collection.
// A GET onn the collection that includes the `X-Watch`
// header will negotiate an upgrade of the connection
// to a websocket and push watch events.
func (h VMHandler) List(ctx *gin.Context) {
	status, err := h.Prepare(ctx)
	if status != http.StatusOK {
		ctx.Status(status)
		base.SetForkliftError(ctx, err)
		return
	}
	if h.WatchRequest {
		h.watch(ctx)
		return
	}
	defer func() {
		if err != nil {
			log.Trace(
				err,
				"url",
				ctx.Request.URL)
			ctx.Status(http.StatusInternalServerError)
		}
	}()

	// We need model.MaxDetail for retrieving IsTemplate field from the database
	h.Detail = model.MaxDetail
	includeTemplates := ctx.Request.URL.Query().Get(IncludeTemplatesParam) == "true"
	db := h.Collector.DB()
	list := []model.VM{}
	err = db.List(&list, h.ListOptions(ctx))
	if err != nil {
		return
	}
	content := []interface{}{}
	err = h.filter(ctx, &list)
	if err != nil {
		return
	}
	pb := PathBuilder{DB: db}
	for _, m := range list {
		if m.IsTemplate && !includeTemplates {
			continue
		}
		if m.UUID == "" && m.InstanceUUID == "" && m.Host == "" {
			log.Info("Skipping ghost VM", "vmID", m.ID)
			continue
		}
		r := &VM{}
		r.With(&m)
		r.Link(h.Provider)
		r.Path = pb.Path(&m)
		content = append(content, r.Content(h.Detail))
	}

	ctx.JSON(http.StatusOK, content)
}

// Get a specific REST resource.
func (h VMHandler) Get(ctx *gin.Context) {
	status, err := h.Prepare(ctx)
	if status != http.StatusOK {
		ctx.Status(status)
		base.SetForkliftError(ctx, err)
		return
	}
	m := &model.VM{
		Base: model.Base{
			ID: ctx.Param(VMParam),
		},
	}
	db := h.Collector.DB()
	err = db.Get(m)
	if errors.Is(err, model.NotFound) {
		ctx.Status(http.StatusNotFound)
		return
	}
	if err != nil {
		log.Trace(
			err,
			"url",
			ctx.Request.URL)
		ctx.Status(http.StatusInternalServerError)
		return
	}
	pb := PathBuilder{DB: db}
	r := &VM{}
	r.With(m)
	r.Link(h.Provider)
	r.Path = pb.Path(m)
	content := r.Content(model.MaxDetail)

	ctx.JSON(http.StatusOK, content)
}

// Watch.
func (h *VMHandler) watch(ctx *gin.Context) {
	db := h.Collector.DB()
	err := h.Watch(
		ctx,
		db,
		&model.VM{},
		func(in libmodel.Model) (r interface{}) {
			pb := PathBuilder{DB: db}
			m := in.(*model.VM)
			vm := &VM{}
			vm.With(m)
			vm.Link(h.Provider)
			vm.Path = pb.Path(m)
			r = vm
			return
		})
	if err != nil {
		log.Trace(
			err,
			"url",
			ctx.Request.URL)
		ctx.Status(http.StatusInternalServerError)
	}
}

// Filter result set.
// Filter by path for `name` query.
func (h *VMHandler) filter(ctx *gin.Context, list *[]model.VM) (err error) {
	if len(*list) < 2 {
		return
	}
	q := ctx.Request.URL.Query()
	name := q.Get(NameParam)
	if len(name) == 0 {
		return
	}
	if len(strings.Split(name, "/")) < 2 {
		return
	}
	db := h.Collector.DB()
	pb := PathBuilder{DB: db}
	kept := []model.VM{}
	for _, m := range *list {
		path := pb.Path(&m)
		if h.PathMatch(path, name) {
			kept = append(kept, m)
		}
	}

	*list = kept

	return
}

// VM detail=0
type VM0 = Resource

// VM detail=1
type VM1 struct {
	VM0
	RevisionValidated int64           `json:"revisionValidated"`
	IsTemplate        bool            `json:"isTemplate"`
	PowerState        string          `json:"powerState"`
	Host              string          `json:"host"`
	Networks          []model.Ref     `json:"networks"`
	Disks             []model.Disk    `json:"disks"`
	Concerns          []model.Concern `json:"concerns"`
}

// Build the resource using the model.
func (r *VM1) With(m *model.VM) {
	r.VM0.With(&m.Base)
	r.RevisionValidated = m.RevisionValidated
	r.IsTemplate = m.IsTemplate
	r.PowerState = m.PowerState
	r.Host = m.Host
	r.Networks = m.Networks
	r.Disks = m.Disks
	r.Concerns = m.Concerns
}

// As content.
func (r *VM1) Content(detail int) interface{} {
	if detail < 1 {
		return &r.VM0
	}

	return r
}

func (r *VM1) filterDisksWithBus(disks []model.Disk, bus string) []model.Disk {
	var resp []model.Disk
	for _, disk := range disks {
		if disk.Bus == bus {
			resp = append(resp, disk)
		}
	}
	return resp
}

// The disks are first sorted by the buses going in order SCSI, SATA and IDE and within each bus they are
// sorted by controller (ControllerKey), then unit (UnitNumber), then device key. VMware can assign device keys
// that are not monotonic with (controller, unit), so sorting by Key alone can interleave disks from different
// controllers and misalign with libvirt / virt-v2v ordering.
// https://github.com/libvirt/libvirt/blob/d7b3be8ca35ffcbbece2c65120ab3ac9ec3dff0c/src/vmx/vmx.c#L1730
func (r *VM1) sortedDisksByBusses(disks []model.Disk, buses []string) []model.Disk {
	var resp []model.Disk
	for _, bus := range buses {
		disksWithBus := r.filterDisksWithBus(disks, bus)
		sort.Slice(disksWithBus, func(i, j int) bool {
			a, b := disksWithBus[i], disksWithBus[j]
			if a.ControllerKey != b.ControllerKey {
				return a.ControllerKey < b.ControllerKey
			}
			if a.UnitNumber != b.UnitNumber {
				return a.UnitNumber < b.UnitNumber
			}
			return a.Key < b.Key
		})
		resp = append(resp, disksWithBus...)
	}
	return resp
}
func (r *VM1) SortedDisksAsLibvirt() []model.Disk {
	var buses = []string{model.SCSI, model.SATA, model.IDE, model.NVME}
	return r.sortedDisksByBusses(r.Disks, buses)
}

func (r *VM1) SortedDisksAsVmware() []model.Disk {
	var buses = []string{model.SATA, model.IDE, model.SCSI, model.NVME}
	return r.sortedDisksByBusses(r.Disks, buses)
}

// VMController describes the full collected hardware configuration. Disk keys
// can also reference disks excluded by a response's existing disk filters.
type VMController struct {
	Key        int32   `json:"key"`
	BusNumber  int32   `json:"busNumber"`
	Bus        string  `json:"bus"`
	Type       string  `json:"type,omitempty"`
	BusSharing string  `json:"busSharing,omitempty"`
	DiskKeys   []int32 `json:"diskKeys"`
}

// VM full detail.
type VM struct {
	Controllers []VMController `json:"controllers,omitempty"`
	VM1
	PolicyVersion            int                    `json:"policyVersion"`
	UUID                     string                 `json:"uuid"`
	HardwareVersion          string                 `json:"hardwareVersion,omitempty"`
	InstanceUUID             string                 `json:"instanceUuid"`
	Firmware                 string                 `json:"firmware"`
	Annotations              string                 `json:"annotations,omitempty"`
	ConnectionState          string                 `json:"connectionState"`
	Snapshot                 model.Ref              `json:"snapshot"`
	ChangeTrackingEnabled    bool                   `json:"changeTrackingEnabled"`
	ConsolidationNeeded      bool                   `json:"consolidationNeeded"`
	CpuAffinity              []int32                `json:"cpuAffinity"`
	CpuHotAddEnabled         bool                   `json:"cpuHotAddEnabled"`
	CpuHotRemoveEnabled      bool                   `json:"cpuHotRemoveEnabled"`
	MemoryHotAddEnabled      bool                   `json:"memoryHotAddEnabled"`
	FaultToleranceEnabled    bool                   `json:"faultToleranceEnabled"`
	CpuCount                 int32                  `json:"cpuCount"`
	CoresPerSocket           int32                  `json:"coresPerSocket"`
	MemoryMB                 int32                  `json:"memoryMB"`
	GuestName                string                 `json:"guestName"`
	GuestNameFromVmwareTools string                 `json:"guestNameFromVmwareTools"`
	HostName                 string                 `json:"hostName"`
	GuestID                  string                 `json:"guestId"`
	BalloonedMemory          int32                  `json:"balloonedMemory"`
	IpAddress                string                 `json:"ipAddress"`
	StorageUsed              int64                  `json:"storageUsed"`
	TpmEnabled               bool                   `json:"tpmEnabled"`
	NumaNodeAffinity         []string               `json:"numaNodeAffinity"`
	Devices                  []model.Device         `json:"devices"`
	NICs                     []model.NIC            `json:"nics"`
	GuestNetworks            []model.GuestNetwork   `json:"guestNetworks"`
	GuestDisks               []model.DiskMountPoint `json:"guestDisks"`
	GuestIpStacks            []model.GuestIpStack   `json:"guestIpStacks"`
	SecureBoot               bool                   `json:"secureBoot"`
	ToolsStatus              string                 `json:"toolsStatus"`
	ToolsRunningStatus       string                 `json:"toolsRunningStatus"`
	// Note: vSphere reports version as "toolsVersionStatus2"; we keep the Go field
	// name ToolsVersionStatus for continuity while serializing as toolsVersionStatus2.
	ToolsVersionStatus string                   `json:"toolsVersionStatus2"`
	DiskEnableUuid     bool                     `json:"diskEnableUuid"`
	NestedHVEnabled    bool                     `json:"nestedHVEnabled"`
	VAppProducts       []model.VAppProduct      `json:"vAppProducts"`
	CustomValues       []model.CustomFieldValue `json:"customValues"`
	Tags               []model.Tag              `json:"tags"`
}

func (r *VM) GetConcerns() []model.Concern {
	return r.Concerns
}

func (r *VM) IsWindows() bool {
	gid := strings.ToLower(r.GuestID)
	gname := strings.ToLower(r.GuestName)
	return strings.Contains(gid, "win") || strings.Contains(gname, "win")
}

// Build the resource using the model.
func (r *VM) With(m *model.VM) {
	r.VM1.With(m)
	r.PolicyVersion = m.PolicyVersion
	r.UUID = m.UUID
	r.HardwareVersion = m.HardwareVersion
	r.InstanceUUID = m.InstanceUUID
	r.Firmware = m.Firmware
	r.Annotations = m.Annotation
	r.ConnectionState = m.ConnectionState
	r.Snapshot = m.Snapshot
	r.ChangeTrackingEnabled = m.ChangeTrackingEnabled
	r.CpuAffinity = m.CpuAffinity
	r.CpuHotAddEnabled = m.CpuHotAddEnabled
	r.CpuHotRemoveEnabled = m.CpuHotRemoveEnabled
	r.MemoryHotAddEnabled = m.MemoryHotAddEnabled
	r.CpuCount = m.CpuCount
	r.CoresPerSocket = m.CoresPerSocket
	r.MemoryMB = m.MemoryMB
	r.GuestName = m.GuestName
	r.GuestNameFromVmwareTools = m.GuestNameFromVmwareTools
	r.HostName = m.HostName
	r.GuestID = m.GuestID
	r.BalloonedMemory = m.BalloonedMemory
	r.IpAddress = m.IpAddress
	r.StorageUsed = m.StorageUsed
	r.TpmEnabled = m.TpmEnabled
	r.FaultToleranceEnabled = m.FaultToleranceEnabled
	r.Devices = m.Devices
	r.NumaNodeAffinity = m.NumaNodeAffinity
	r.NICs = m.NICs
	r.GuestNetworks = m.GuestNetworks
	r.GuestDisks = m.GuestDisks
	r.Controllers = nil
	diskDevices := make(map[int32]bool, len(m.Disks))
	for _, disk := range m.Disks {
		diskDevices[disk.Key] = true
	}
	for _, c := range m.Controllers {
		// Older collectors emitted zero-value records for non-controller devices.
		if c.Bus == "" {
			continue
		}
		diskKeys := append([]int32{}, c.DiskKeys...)
		if c.DiskKeys == nil {
			// Historical Disks contains all attached devices, including CD-ROMs.
			for _, key := range c.Disks {
				if diskDevices[key] {
					diskKeys = append(diskKeys, key)
				}
			}
		}
		r.Controllers = append(r.Controllers, VMController{
			Key: c.Key, BusNumber: c.BusNumber, Bus: c.Bus, Type: c.Type,
			BusSharing: c.BusSharing, DiskKeys: diskKeys,
		})
	}
	r.GuestIpStacks = m.GuestIpStacks
	r.SecureBoot = m.SecureBoot
	r.ToolsStatus = m.ToolsStatus
	r.ToolsRunningStatus = m.ToolsRunningStatus
	r.ToolsVersionStatus = m.ToolsVersionStatus
	r.DiskEnableUuid = m.DiskEnableUuid
	r.NestedHVEnabled = m.NestedHVEnabled
	r.VAppProducts = m.VAppProducts
	r.CustomValues = m.CustomValues
	r.Tags = m.Tags
	r.ConsolidationNeeded = m.ConsolidationNeeded
}

// Build self link (URI).
func (r *VM) Link(p *api.Provider) {
	r.SelfLink = base.Link(
		VMRoot,
		base.Params{
			base.ProviderParam: string(p.UID),
			VMParam:            r.ID,
		})
}

// As content.
func (r *VM) Content(detail int) interface{} {
	if detail < 2 {
		return r.VM1.Content(detail)
	}

	return r
}

func (r *VM) HasDisk(disk model.Disk) bool {
	for _, d := range r.Disks {
		if d.File == disk.File {
			return true
		}
	}
	return false
}

func (r *VM) HasSharedDisk() bool {
	for _, d := range r.Disks {
		if d.Shared {
			return true
		}
	}
	return false
}

func (r *VM) RemoveSharedDisks() {
	var disks []model.Disk
	for _, disk := range r.Disks {
		if !disk.Shared {
			disks = append(disks, disk)
		}
	}
	r.Disks = disks
}

func (r *VM) RemoveExcludedDisks(ids []string) {
	if len(ids) == 0 {
		return
	}
	exclude := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		exclude[id] = struct{}{}
	}
	var disks []model.Disk
	for _, disk := range r.Disks {
		if _, skip := exclude[disk.BusAddress]; !skip {
			disks = append(disks, disk)
		}
	}
	r.Disks = disks
}

func (r *VM) RemoveDisk(removeDisk model.Disk) {
	var disks []model.Disk
	for _, disk := range r.Disks {
		if disk.File != removeDisk.File {
			disks = append(disks, disk)
		}
	}
	r.Disks = disks
}
