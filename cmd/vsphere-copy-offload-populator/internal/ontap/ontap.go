package ontap

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/fcutil"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/logger"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/populator"
	drivers "github.com/netapp/trident/storage_drivers"
	"github.com/netapp/trident/storage_drivers/ontap/api"
	"k8s.io/klog/v2"
)

const OntapProviderID = "600a0980"

// Ensure NetappClonner implements required interfaces
var _ populator.VMDKCapable = &NetappClonner{}
var _ populator.StorageArrayInfoProvider = &NetappClonner{}

type NetappClonner struct {
	api                  api.OntapAPI
	svm                  string // ONTAP_SVM: effective client scope for LUN lookups
	initiatorHostOrGroup string
	arrayInfo            populator.StorageArrayInfo
	log                  klog.Logger
}

// GetStorageArrayInfo returns metadata about the ONTAP array for metric labels.
func (c *NetappClonner) GetStorageArrayInfo() populator.StorageArrayInfo {
	return c.arrayInfo
}

// Map the targetLUN to the initiator group.
func (c *NetappClonner) Map(initatorGroup string, targetLUN populator.LUN, _ populator.MappingContext) (populator.LUN, error) {
	c.log.Info("mapping volume to group", "volume", targetLUN.Name, "group", initatorGroup)

	_, err := c.api.EnsureLunMapped(context.TODO(), initatorGroup, targetLUN.Name)
	if err != nil {
		return populator.LUN{}, fmt.Errorf("Failed to map lun path %s to group %s: %w ", targetLUN.Name, initatorGroup, err)
	}

	c.log.Info("volume mapped successfully", "volume", targetLUN.Name, "group", initatorGroup)
	return targetLUN, nil
}

func (c *NetappClonner) UnMap(initatorGroup string, targetLUN populator.LUN, _ populator.MappingContext) error {
	c.log.Info("unmapping volume from group", "volume", targetLUN.Name, "group", initatorGroup)

	err := c.api.LunUnmap(context.TODO(), initatorGroup, targetLUN.Name)
	if err != nil {
		return err
	}

	c.log.Info("volume unmapped successfully", "volume", targetLUN.Name, "group", initatorGroup)
	return nil
}

func (c *NetappClonner) MapTarget(targetLUN populator.LUN, context populator.MappingContext) (populator.LUN, error) {
	return c.Map(c.initiatorHostOrGroup, targetLUN, context)
}

func (c *NetappClonner) UnmapTarget(targetLUN populator.LUN, context populator.MappingContext) error {
	return c.UnMap(c.initiatorHostOrGroup, targetLUN, context)
}

func (c *NetappClonner) EnsureClonnerIgroup(initiatorGroup string, adapterIds []string) (populator.MappingContext, error) {
	c.log.Info("ensuring initiator group", "group", initiatorGroup, "adapters", adapterIds)

	// Detect protocol from adapters to avoid mixed protocol groups
	protocol := "mixed"
	for _, id := range adapterIds {
		if strings.HasPrefix(id, "fc.") || strings.HasPrefix(id, "20") {
			protocol = "fcp" // NetApp uses 'fcp' for Fibre Channel protocol
			break
		}
		if strings.HasPrefix(id, "iqn.") || strings.HasPrefix(id, "eui.") || strings.HasPrefix(id, "nqn.") {
			protocol = "iscsi"
			break
		}
	}

	// Append protocol suffix to avoid mixed protocol igroup errors
	c.initiatorHostOrGroup = initiatorGroup + "-" + protocol
	c.log.V(2).Info("detected protocol", "protocol", protocol, "final_group", c.initiatorHostOrGroup)

	// esxs needs "vmware" as the group protocol.
	err := c.api.IgroupCreate(context.Background(), c.initiatorHostOrGroup, protocol, "vmware")
	if err != nil {
		// TODO ignore if exists error? with ontap there is no error
		return nil, fmt.Errorf("failed adding igroup %w", err)
	}

	atLeastOneAdded := false

	for _, adapterId := range adapterIds {
		// Convert FC initiators from ESXi format (fc.WWNN:WWPN) to ONTAP format (colon-separated WWPN)
		ontapInitiator := adapterId
		if strings.HasPrefix(adapterId, "fc.") {
			converted, convErr := fcutil.ExtractAndFormatWWPN(adapterId)
			if convErr != nil {
				c.log.Info("failed to convert FC adapter to ONTAP format", "adapter", adapterId, "err", convErr)
				continue
			}
			c.log.V(2).Info("converted FC adapter to ONTAP format", "adapter", adapterId, "converted", converted)
			ontapInitiator = converted
		}

		err = c.api.EnsureIgroupAdded(context.Background(), c.initiatorHostOrGroup, ontapInitiator)
		if err != nil {
			c.log.Info("failed adding initiator to igroup", "initiator", ontapInitiator, "err", err)
			if strings.Contains(err.Error(), "[409]") {
				// duplicate initiator in a group
				atLeastOneAdded = true
			}
			continue
		}
		atLeastOneAdded = true
	}
	if !atLeastOneAdded {
		return nil, fmt.Errorf("failed adding any host to igroup")
	}

	c.log.Info("initiator group ready", "group", c.initiatorHostOrGroup)
	return nil, nil
}

func NewNetappClonner(hostname, username, password string) (NetappClonner, error) {
	log := logger.New("ontap")

	// additional ontap values should be passed as env variables using prefix ONTAP_
	svm := os.Getenv("ONTAP_SVM")
	config := drivers.OntapStorageDriverConfig{
		CommonStorageDriverConfig: &drivers.CommonStorageDriverConfig{},
		ManagementLIF:             hostname,
		Username:                  username,
		Password:                  password,
		LimitAggregateUsage:       "",
		SVM:                       svm,
	}

	client, err := api.NewRestClientFromOntapConfig(context.TODO(), &config)
	if err != nil {
		log.V(2).Info("ONTAP client initialization error details", "err", err)
		return NetappClonner{}, fmt.Errorf("failed to initialize ONTAP client (common causes: incorrect password, invalid SVM name, network connectivity): %w", err)
	}

	nc := NetappClonner{
		api: client,
		svm: config.SVM, // env or single-SVM derive from NewRestClientFromOntapConfig
		arrayInfo: populator.StorageArrayInfo{
			Vendor:  "NetApp",
			Product: "ONTAP",
		},
		log: log,
	}

	// Fetch ONTAP API version
	ontapVersion, err := client.APIVersion(context.TODO())
	if err != nil {
		log.Info("failed to get ONTAP version for metrics", "err", err)
	} else {
		nc.arrayInfo.Version = ontapVersion
		log.V(2).Info("ONTAP array info", "vendor", nc.arrayInfo.Vendor, "product", nc.arrayInfo.Product, "version", nc.arrayInfo.Version)
	}

	return nc, nil
}

// parseInternalID converts Trident internalID to the PV's SVM and the LUN
// path used for LunGetByName.
// AFF    /svm/{svm}/flexvol/{flexvol}/lun/{lun} -> svm, /vol/{flexvol}/{lun}
// ASA r2 /svm/{svm}/lun/{lun}                   -> svm, {lun}
func parseInternalID(internalID string) (svm string, lunPath string, err error) {
	rest, ok := strings.CutPrefix(internalID, "/svm/")
	if !ok {
		return "", "", fmt.Errorf("invalid internalID format: missing /svm/ in %s", internalID)
	}
	svm, rest, ok = strings.Cut(rest, "/")
	if !ok || svm == "" {
		return "", "", fmt.Errorf("invalid internalID format: missing SVM name in %s", internalID)
	}

	if after, ok := strings.CutPrefix(rest, "flexvol/"); ok {
		flexVol, lunName, cutOK := strings.Cut(after, "/lun/")
		if !cutOK || flexVol == "" || lunName == "" {
			return "", "", fmt.Errorf("invalid internalID format: missing /lun/ in %s", internalID)
		}
		return svm, fmt.Sprintf("/vol/%s/%s", flexVol, lunName), nil
	}

	lunName, ok := strings.CutPrefix(rest, "lun/")
	if !ok || lunName == "" {
		return "", "", fmt.Errorf("invalid internalID format: missing /flexvol/ or /lun/ in %s", internalID)
	}
	// ASA r2 has no FlexVol layer, so the LUN is addressed by name alone.
	return svm, lunName, nil
}

// ensureSVMScope rejects a resolve when the PV's SVM is not the SVM the
// ONTAP client is configured to use. LunGetByName is scoped by ONTAP_SVM:
// accepting a name/path from another SVM would map a same-named LUN in the
// configured SVM and offload onto the wrong disk.
func (c *NetappClonner) ensureSVMScope(pvSVM string) error {
	if pvSVM == "" {
		return fmt.Errorf("internalID has an empty SVM")
	}
	if c.svm == "" {
		return fmt.Errorf("ONTAP_SVM is not set; required to authorize LUN resolve against PV SVM %q", pvSVM)
	}
	if c.svm != pvSVM {
		return fmt.Errorf("PV SVM %q does not match configured ONTAP_SVM %q", pvSVM, c.svm)
	}
	return nil
}

func (c *NetappClonner) ResolvePVToLUN(pv populator.PersistentVolume) (populator.LUN, error) {
	c.log.Info("resolving PV to LUN", "pv", pv.Name, "volume_handle", pv.VolumeHandle)

	var lunPath string

	// Check for ontap-san-economy / ASA r2 (has internalID with SVM + LUN path)
	if internalID, ok := pv.VolumeAttributes["internalID"]; ok {
		c.log.V(2).Info("using internalID path resolution", "pv", pv.Name, "internal_id", internalID)
		pvSVM, parsedPath, err := parseInternalID(internalID)
		if err != nil {
			return populator.LUN{}, fmt.Errorf("failed to parse internalID for PV %s: %w", pv.Name, err)
		}
		if err := c.ensureSVMScope(pvSVM); err != nil {
			return populator.LUN{}, fmt.Errorf("refusing LUN resolve for PV %s: %w", pv.Name, err)
		}
		lunPath = parsedPath
		c.log.V(2).Info("parsed LUN path from internalID", "svm", pvSVM, "lun_path", lunPath)
	} else {
		// Standard ontap-san storage class - uses dedicated FlexVol with lun0
		internalName, ok := pv.VolumeAttributes["internalName"]
		if !ok {
			return populator.LUN{}, fmt.Errorf("neither internalID nor internalName attribute found on PersistentVolume %s", pv.Name)
		}
		lunPath = fmt.Sprintf("/vol/%s/lun0", internalName)
		c.log.V(2).Info("using standard storage class LUN path", "lun_path", lunPath)
	}

	l, err := c.api.LunGetByName(context.Background(), lunPath)
	if err != nil {
		return populator.LUN{}, fmt.Errorf("failed to get LUN at path %s: %w", lunPath, err)
	}

	// in RHEL lsblk needs that swap. In fedora it doesn't
	//serialNumber :=  strings.ReplaceAll(l.SerialNumber, "?", "\\\\x3f")
	naa := fmt.Sprintf("naa.%s%x", OntapProviderID, l.SerialNumber)
	lun := populator.LUN{Name: l.Name, VolumeHandle: pv.VolumeHandle, SerialNumber: l.SerialNumber, NAA: naa}

	c.log.Info("LUN resolved", "lun", lun.Name, "naa", lun.NAA, "serial", lun.SerialNumber)
	return lun, nil
}

func (c *NetappClonner) Get(lun populator.LUN, _ populator.MappingContext) (string, error) {
	// this code is from netapp/trident/storage_drivers/ontap/ontap_common.go
	// FIXME - this ips list needs to be intersected with the list of reporting
	// nodes for the LUN? see c.api.LunMapGetReportingNodes
	ips, err := c.api.NetInterfaceGetDataLIFs(context.Background(), "iscsi")
	if err != nil || len(ips) < 1 {
		return "", err
	}
	return ips[0], nil
}

func (c *NetappClonner) CurrentMappedGroups(targetLUN populator.LUN, _ populator.MappingContext) ([]string, error) {
	c.log.V(2).Info("querying current mapped groups", "lun", targetLUN.Name)

	lunMappedIgroups, err := c.api.LunListIgroupsMapped(context.Background(), targetLUN.Name)
	if err != nil {
		return nil, fmt.Errorf("Failed to get mapped luns by path %s: %w ", targetLUN.Name, err)
	}

	c.log.V(2).Info("found mapped groups", "lun", targetLUN.Name, "groups", lunMappedIgroups)
	return lunMappedIgroups, nil
}
