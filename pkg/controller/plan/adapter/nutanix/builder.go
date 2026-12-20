package nutanix

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	providerbase "github.com/kubev2v/forklift/pkg/controller/base"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	utils "github.com/kubev2v/forklift/pkg/controller/plan/util"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/nutanix"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libweb "github.com/kubev2v/forklift/pkg/lib/inventory/web"
	libitr "github.com/kubev2v/forklift/pkg/lib/itinerary"
	libutil "github.com/kubev2v/forklift/pkg/lib/util"
	"github.com/kubev2v/forklift/pkg/settings"
	v2vconfig "github.com/kubev2v/forklift/pkg/virt-v2v/config"
	core "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8slabels "k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	cnv "kubevirt.io/api/core/v1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	libvirtxml "libvirt.org/go/libvirtxml"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	populator_machinery "github.com/kubev2v/forklift/pkg/lib-volume-populator/populator-machinery"
)

// Firmware boot types (model.VM.BootType).
const (
	bootTypeLegacy     = "LEGACY"
	bootTypeUEFI       = "UEFI"
	bootTypeSecureBoot = "SECURE_BOOT"
)

// Disk adapter types (model.Disk.AdapterType).
const (
	adapterSCSI = "SCSI"
	adapterSATA = "SATA"
	adapterIDE  = "IDE"
	adapterPCI  = "PCI"
)

// Labels / secret keys for Prism Central download-cookie Secrets.
//
// CDI path (DataVolume SecretExtraHeaders):
//   - AdoptDownloadCookieSecretOwner, from kubevirt.EnsureDataVolumes
//   - RefreshImportCredentials, on importer auth failure
//
// HTTP populator path (EnvFrom secret):
//   - RefreshPopulatorCredentials, on populate-pod auth failure
const (
	labelDownloadCookie      = "forklift.konveyor.io/nutanix-download-cookie"
	labelHTTPPopulatorCookie = "forklift.konveyor.io/nutanix-http-populator"
	cookieHeaderKey          = "cookie"
	populatorServiceAccount  = "populator"
	populatorLeaseRoleName   = "nutanix-http-populator-lease"
	errCatalogImageNotFound  = "catalog image not found"
	errNoStorageMapping      = "no storage mapping for disk storage container"
)

// adapterPriority maps Nutanix adapter types to sort priority (lower = first).
var adapterPriority = map[string]int{
	adapterSCSI: 0,
	adapterSATA: 1,
	adapterIDE:  2,
	adapterPCI:  3,
}

// busTypeMap maps Nutanix adapter types to libvirt bus names.
var busTypeMap = map[string]string{
	adapterSCSI: "scsi",
	adapterSATA: "sata",
	adapterIDE:  "ide",
	adapterPCI:  "virtio",
}

// nicModelMap maps Nutanix NIC model names to libvirt model names.
var nicModelMap = map[string]string{
	"VIRTIO": "virtio",
	"E1000":  "e1000",
}

const diskLetters = "abcdefghijklmnopqrstuvwxyz"

type Builder struct {
	*plancontext.Context
}

// Secret builds the DataVolume credential secret from the provider's
// connection secret. CDI's HTTP importer expects accessKeyId/secretKey
// (Basic Auth username/password), which Nutanix's Image Service also uses.
func (r *Builder) Secret(_ ref.Ref, in, object *core.Secret) error {
	object.StringData = map[string]string{
		"accessKeyId": string(in.Data["user"]),
		"secretKey":   string(in.Data["password"]),
	}
	return nil
}

// ConfigMap carries a CA certificate for CDI's HTTP importer to trust when
// downloading catalog images. In secure mode (no insecureSkipVerify), only
// ca.crt from the provider secret is copied; CDI verifies import TLS against
// that bundle. When insecureSkipVerify is set, DataVolumes() may fetch and
// pin leaf certificates from import endpoints (CDI HTTP import has no
// insecureSkipVerify field).
func (r *Builder) ConfigMap(_ ref.Ref, in *core.Secret, object *core.ConfigMap) error {
	if cacert, found := libutil.GetCACert(in); found && len(cacert) > 0 {
		setCDICACerts(object, cacert)
	}
	return nil
}

// setCDICACerts stores the trusted CA for CDI HTTP imports. CDI's Go
// HTTP client reads any PEM file under /certs/, but CDI passes
// cainfo=/certs/tls.crt when starting nbdkit curl.
func setCDICACerts(object *core.ConfigMap, cacert []byte) {
	if object.BinaryData == nil {
		object.BinaryData = map[string][]byte{}
	}
	object.BinaryData["ca.pem"] = cacert
	object.BinaryData["tls.crt"] = cacert
}

// configMapHasCert reports whether the ConfigMap already carries CA material.
func configMapHasCert(configMap *core.ConfigMap) bool {
	if configMap == nil || len(configMap.BinaryData) == 0 {
		return false
	}
	return len(configMap.BinaryData["ca.pem"]) > 0 || len(configMap.BinaryData["tls.crt"]) > 0
}

// configMapBundleMatches reports whether both CDI cert keys match the bundle.
func configMapBundleMatches(configMap *core.ConfigMap, bundle []byte) bool {
	if configMap == nil || len(bundle) == 0 {
		return false
	}
	return bytes.Equal(configMap.BinaryData["ca.pem"], bundle) &&
		bytes.Equal(configMap.BinaryData["tls.crt"], bundle)
}

// ensureImportCertConfigMap updates the CDI cert ConfigMap for Nutanix HTTP
// imports when insecureSkipVerify is enabled. It merges optional ca.crt with
// leaf certificates fetched from each distinct import TLS endpoint. Secure
// migrations rely on a pre-configured ca.crt bundle only.
func (r *Builder) ensureImportCertConfigMap(
	configMap *core.ConfigMap,
	secret *core.Secret,
	client *Client,
	vmRef ref.Ref,
	vm *model.VM,
) error {
	if !providerbase.GetInsecureSkipVerifyFlag(secret) {
		return nil
	}

	urls, err := r.importCertURLs(client, vmRef, vm)
	if err != nil {
		return err
	}

	bundle, err := r.buildImportCertBundle(secret, urls)
	if err != nil {
		return err
	}
	if len(bundle) == 0 {
		return nil
	}
	if configMapBundleMatches(configMap, bundle) {
		return nil
	}

	setCDICACerts(configMap, bundle)
	if err = r.Destination.Update(context.TODO(), configMap); err != nil {
		return liberr.Wrap(err, "configMap", path.Join(configMap.Namespace, configMap.Name))
	}
	r.Log.V(1).Info("Updated CDI cert ConfigMap for Nutanix HTTP import endpoints.",
		"configMap", path.Join(configMap.Namespace, configMap.Name),
		"urls", urls,
		"vm", vmRef.String())
	return nil
}

// importCertURLs lists HTTPS endpoints whose certificates CDI may need to
// trust. Prism Element uses the provider URL. Prism Central includes the
// provider URL plus each resolved entity_download URL (deduped by host).
func (r *Builder) importCertURLs(client *Client, vmRef ref.Ref, vm *model.VM) ([]string, error) {
	providerURL := strings.TrimRight(r.Source.Provider.Spec.URL, "/")
	element, err := client.isPrismElement()
	if err != nil {
		return nil, err
	}
	if element {
		return []string{providerURL}, nil
	}

	seen := map[string]struct{}{}
	var urls []string
	urls, err = appendUniqueImportCertURL(urls, seen, providerURL)
	if err != nil {
		return nil, err
	}

	for _, disk := range vm.Disks {
		if disk.IsCdrom {
			continue
		}
		name := migrationImageName(string(r.Migration.UID), vmRef, disk.UUID)
		downloadURL, _, err := r.resolveCentralDownload(client, name)
		if err != nil {
			return nil, liberr.Wrap(err, "vm", vmRef.String(), "disk", disk.UUID)
		}
		urls, err = appendUniqueImportCertURL(urls, seen, downloadURL)
		if err != nil {
			return nil, err
		}
	}
	if len(urls) == 0 {
		return nil, liberr.New("no importable disks found for cert resolution", "vm", vmRef.String())
	}
	return urls, nil
}

// appendUniqueImportCertURL appends rawURL when its TLS host has not been seen.
func appendUniqueImportCertURL(urls []string, seen map[string]struct{}, rawURL string) ([]string, error) {
	host, err := importCertTLSHost(rawURL)
	if err != nil {
		return nil, err
	}
	if _, ok := seen[host]; ok {
		return urls, nil
	}
	seen[host] = struct{}{}
	return append(urls, strings.TrimRight(rawURL, "/")), nil
}

// importCertTLSHost returns the host portion of an HTTPS import URL.
func importCertTLSHost(rawURL string) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", liberr.Wrap(err, "failed to parse import URL", "url", rawURL)
	}
	if parsed.Host == "" {
		return "", liberr.New("import URL missing host", "url", rawURL)
	}
	return parsed.Host, nil
}

// buildImportCertBundle merges ca.crt from the provider secret with leaf
// certificates fetched from each import URL when insecureSkipVerify is set.
// Any fetch failure is returned to the caller so the ConfigMap is not updated
// with an incomplete trust bundle.
func (r *Builder) buildImportCertBundle(secret *core.Secret, urls []string) ([]byte, error) {
	var chunks [][]byte
	if cacert, found := libutil.GetCACert(secret); found && len(cacert) > 0 {
		chunks = append(chunks, cacert)
	}
	if !providerbase.GetInsecureSkipVerifyFlag(secret) {
		return mergePEMCertificates(chunks...), nil
	}
	for _, rawURL := range urls {
		cacert, err := r.fetchCertFromURL(rawURL, secret)
		if err != nil {
			return nil, liberr.Wrap(err, "url", rawURL)
		}
		chunks = append(chunks, cacert)
	}
	return mergePEMCertificates(chunks...), nil
}

// mergePEMCertificates concatenates PEM blocks and deduplicates certificates.
func mergePEMCertificates(chunks ...[]byte) []byte {
	seen := map[string]struct{}{}
	var out []byte
	for _, chunk := range chunks {
		rest := chunk
		for {
			var block *pem.Block
			block, rest = pem.Decode(rest)
			if block == nil {
				break
			}
			if block.Type != "CERTIFICATE" {
				continue
			}
			key := string(block.Bytes)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, pem.EncodeToMemory(block)...)
		}
	}
	return out
}

// fetchCertFromURL dials the given HTTPS endpoint and returns its leaf
// certificate PEM-encoded.
func (r *Builder) fetchCertFromURL(rawURL string, secret *core.Secret) ([]byte, error) {
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return nil, liberr.Wrap(err, "failed to parse import URL", "url", rawURL)
	}
	if parsedURL.Scheme == "" {
		parsedURL.Scheme = "https"
	}

	cert, err := libutil.GetTlsCertificate(parsedURL, &core.Secret{
		Data: map[string][]byte{"insecureSkipVerify": []byte("true")},
	})
	if err != nil {
		return nil, liberr.Wrap(err, "failed to fetch certificate from import URL", "url", rawURL)
	}
	if cert == nil {
		return nil, liberr.New("no certificate returned from import URL", "url", rawURL)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), nil
}

func (r *Builder) VirtualMachine(vmRef ref.Ref, object *cnv.VirtualMachineSpec, persistentVolumeClaims []*core.PersistentVolumeClaim, usesInstanceType bool, sortVolumesByLibvirt bool) error {
	vm := &model.VM{}
	err := r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		return liberr.Wrap(err, "vm", vmRef.String())
	}

	if object.Template == nil {
		object.Template = &cnv.VirtualMachineInstanceTemplateSpec{}
	}
	r.mapDisks(vm, persistentVolumeClaims, object)
	r.mapFirmware(vm, object)
	r.mapInput(object)
	r.mapTpm(object)
	r.mapNetworks(vm, object)
	r.mapCPU(vmRef, vm, object, usesInstanceType)
	r.mapMemory(vm, object, usesInstanceType)

	return nil
}

// mapDisks builds the KubeVirt volumes/disks for the conversion pod's VM spec.
// Disks are walked in dataDisks(vm) order (SCSI→SATA→IDE→PCI, then DeviceIndex)
// so that the resulting volume order matches the order buildDomainXML() uses to
// place PVCs at /mnt/disks/disk{i} -- podVolumeMounts() mounts PVCs at that path
// using this same volume order (see KubeVirt.getVMVolumes/podVolumeMounts).
func (r *Builder) mapDisks(vm *model.VM, pvcs []*core.PersistentVolumeClaim, object *cnv.VirtualMachineSpec) {
	var kVolumes []cnv.Volume
	var kDisks []cnv.Disk

	bootDisk := bootDiskUUID(vm)

	for _, disk := range dataDisks(vm) {
		pvc := findPVC(disk.UUID, pvcs)
		if pvc == nil {
			r.Log.Info("PVC not found for disk, skipping",
				"diskID", disk.UUID,
				"vmName", vm.Name)
			continue
		}
		volumeName := disk.UUID
		kVolumes = append(kVolumes, cnv.Volume{
			Name: volumeName,
			VolumeSource: cnv.VolumeSource{
				PersistentVolumeClaim: &cnv.PersistentVolumeClaimVolumeSource{
					PersistentVolumeClaimVolumeSource: core.PersistentVolumeClaimVolumeSource{
						ClaimName: pvc.Name,
					},
				},
			},
		})
		bus := cnv.DiskBusVirtio
		// Raw-copy (skipGuestConversion) with useCompatibilityMode keeps SATA
		// so guests without VirtIO block drivers can still boot (same as vSphere).
		if r.Context != nil && r.Plan != nil &&
			r.Plan.Spec.SkipGuestConversion && r.Plan.Spec.UseCompatibilityMode {
			bus = cnv.DiskBusSATA
		}
		kDisk := cnv.Disk{
			Name: volumeName,
			DiskDevice: cnv.DiskDevice{
				Disk: &cnv.DiskTarget{
					Bus: bus,
				},
			},
			Serial: disk.UUID,
		}
		if disk.UUID == bootDisk {
			var bootOrder uint = 1
			kDisk.BootOrder = &bootOrder
		}
		kDisks = append(kDisks, kDisk)
	}
	object.Template.Spec.Volumes = kVolumes
	object.Template.Spec.Domain.Devices.Disks = kDisks
}

// bootDiskUUID selects the disk that receives KubeVirt boot order, using
// Nutanix boot_device_order_list from inventory. vm.Disks preserves
// disk_list order, so the first matching block disk wins when multiple
// disks share the same device index on different adapter types.
func bootDiskUUID(vm *model.VM) string {
	for _, bootType := range parseBootDeviceOrder(vm.BootDeviceOrder) {
		if bootType != "DISK" {
			continue
		}
		for _, disk := range vm.Disks {
			if disk.IsCdrom {
				continue
			}
			if disk.DeviceType != "" && disk.DeviceType != "DISK" {
				continue
			}
			return disk.UUID
		}
	}
	for _, disk := range vm.Disks {
		if !disk.IsCdrom {
			return disk.UUID
		}
	}
	return ""
}

func parseBootDeviceOrder(order string) []string {
	if order == "" {
		return []string{"DISK", "CDROM", "NETWORK"}
	}
	parts := strings.Split(order, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			result = append(result, strings.ToUpper(part))
		}
	}
	return result
}

// findPVC returns the PVC annotated as the destination for the given source
// disk ID, or nil if none of the supplied PVCs match.
func findPVC(diskID string, pvcs []*core.PersistentVolumeClaim) *core.PersistentVolumeClaim {
	for _, pvc := range pvcs {
		if pvc.Annotations != nil {
			if pvc.Annotations[planbase.AnnDiskSource] == diskID {
				return pvc
			}
		}
	}
	return nil
}

// mapFirmware maps AHV's BootType (LEGACY, UEFI, SECURE_BOOT) to a KubeVirt
// firmware/bootloader configuration. SECURE_BOOT implies UEFI plus the SMM
// feature required for OVMF secure boot on KubeVirt.
func (r *Builder) mapFirmware(vm *model.VM, object *cnv.VirtualMachineSpec) {
	firmware := &cnv.Firmware{}
	switch vm.BootType {
	case bootTypeUEFI, bootTypeSecureBoot:
		secureBoot := vm.BootType == bootTypeSecureBoot
		firmware.Bootloader = &cnv.Bootloader{
			EFI: &cnv.EFI{
				SecureBoot: &secureBoot,
			},
		}
		if secureBoot {
			object.Template.Spec.Domain.Features = &cnv.Features{
				SMM: &cnv.FeatureState{
					Enabled: &secureBoot,
				},
			}
		}
	case bootTypeLegacy:
		fallthrough
	default:
		// Unrecognized boot types fall back to BIOS/legacy rather than
		// failing the migration outright.
		firmware.Bootloader = &cnv.Bootloader{BIOS: &cnv.BIOS{}}
	}
	object.Template.Spec.Domain.Firmware = firmware
}

// mapTpm explicitly disables the vTPM device. AHV VMs may have a vTPM
// configured, but that isn't modeled in Nutanix inventory yet, so there's
// nothing to map -- explicitly disabling avoids inheriting an unrelated
// default from an instance type or preference.
func (r *Builder) mapTpm(object *cnv.VirtualMachineSpec) {
	object.Template.Spec.Domain.Devices.TPM = &cnv.TPMDevice{Enabled: ptr.To(false)}
}

func (r *Builder) mapInput(object *cnv.VirtualMachineSpec) {
	object.Template.Spec.Domain.Devices.Inputs = []cnv.Input{
		{
			Type: "tablet",
			Name: "tablet",
			Bus:  cnv.InputBusVirtio,
		},
	}
}

func (r *Builder) mapNetworks(vm *model.VM, object *cnv.VirtualMachineSpec) {
	var kNetworks []cnv.Network
	var kInterfaces []cnv.Interface

	numNetworks := 0
	pool := planbase.NewNADPool()

	for _, nic := range vm.NICs {
		nicRef := ref.Ref{ID: nic.SubnetUUID}
		pairs := planbase.FindAllMappingsForNICRef(nicRef, r.Map.Network)
		mapped, allocated := planbase.AllocateNetwork(pool, pairs)

		// Skip if no valid mapping found or the destination type is Ignored.
		if !allocated || mapped.Destination.Type == planbase.Ignored {
			continue
		}

		networkName := fmt.Sprintf("net-%d", numNetworks)
		numNetworks++

		kNetwork := cnv.Network{Name: networkName}
		kInterface := cnv.Interface{
			Name:       networkName,
			MacAddress: nic.MACAddress,
		}

		switch mapped.Destination.Type {
		case planbase.Multus:
			kNetwork.Multus = &cnv.MultusNetwork{
				NetworkName: path.Join(mapped.Destination.Namespace, mapped.Destination.Name),
			}
			kInterface.Bridge = &cnv.InterfaceBridge{}
		case planbase.Pod:
			fallthrough
		default:
			kNetwork.Pod = &cnv.PodNetwork{}
			kInterface.Masquerade = &cnv.InterfaceMasquerade{}
		}

		kNetworks = append(kNetworks, kNetwork)
		kInterfaces = append(kInterfaces, kInterface)
	}

	object.Template.Spec.Networks = kNetworks
	object.Template.Spec.Domain.Devices.Interfaces = kInterfaces
}

func (r *Builder) mapCPU(vmRef ref.Ref, vm *model.VM, object *cnv.VirtualMachineSpec, usesInstanceType bool) {
	if usesInstanceType {
		return
	}
	object.Template.Spec.Domain.CPU = &cnv.CPU{
		Sockets: uint32(vm.NumSockets),
		Cores:   uint32(vm.NumVcpusPerSocket),
		Threads: uint32(vm.NumThreadsPerCore),
	}
	if enableNestedVirt := r.NestedVirtualizationSetting(vmRef, false); enableNestedVirt != nil {
		policy := "optional"
		if !*enableNestedVirt {
			policy = "disable"
		}
		object.Template.Spec.Domain.CPU.Features = append(object.Template.Spec.Domain.CPU.Features,
			cnv.CPUFeature{Name: "vmx", Policy: policy},
			cnv.CPUFeature{Name: "svm", Policy: policy},
		)
	}
}

func (r *Builder) mapMemory(vm *model.VM, object *cnv.VirtualMachineSpec, usesInstanceType bool) {
	if usesInstanceType {
		return
	}
	// Set the guest memory to match the source VM. When the destination VM is
	// built from a KubeVirt common template (vmTemplate), the template carries a
	// default Domain.Memory.Guest that this overrides. KubeVirt derives
	// Resources.Requests.Memory from Guest, so we don't set it explicitly.
	memory := resource.NewQuantity(vm.MemorySizeMiB*1024*1024, resource.BinarySI)
	object.Template.Spec.Domain.Memory = &cnv.Memory{Guest: memory}
}

// DataVolumes builds one CDI HTTP-import DataVolume per non-CDROM disk,
// sourced from the catalog image PreTransferActions created for that
// disk. By the time this runs, the migration controller has already
// confirmed PreTransferActions reported every image ready, so images are
// expected to be present and finished uploading.
//
// Prism Element's images are served directly over Basic Auth (the v3
// Image Service); Prism Central's v4 Image Service instead requires
// resolving a one-time redirect+cookie handshake up front, since a
// generic HTTP client -- like CDI's importer -- can't complete that
// itself (see resolveImageV4DownloadURL). The cookie is stored in a
// SecretExtraHeaders Secret so it can be rotated without recreating the
// DataVolume if the session expires mid-transfer.
func (r *Builder) DataVolumes(vmRef ref.Ref, secret *core.Secret, configMap *core.ConfigMap, dvTemplate *cdi.DataVolume, _ *core.ConfigMap) (dvs []cdi.DataVolume, err error) {
	vm := &model.VM{}
	if err = r.Source.Inventory.Find(vm, vmRef); err != nil {
		return nil, liberr.Wrap(err, "vm", vmRef.String())
	}

	storageMap := map[string]api.DestinationStorage{}
	for _, mapped := range r.Map.Storage.Spec.Map {
		storageMap[mapped.Source.ID] = mapped.Destination
	}

	client := &Client{Context: r.Context}
	if err = client.connect(); err != nil {
		return nil, err
	}
	element, err := client.isPrismElement()
	if err != nil {
		return nil, err
	}
	if err = r.ensureImportCertConfigMap(configMap, r.Source.Secret, client, vmRef, vm); err != nil {
		return nil, err
	}

	baseURL := strings.TrimRight(r.Source.Provider.Spec.URL, "/")

	// Disks are walked in dataDisks(vm) order (SCSI→SATA→IDE→PCI, then
	// DeviceIndex) and diskIndex only advances for disks that actually get a
	// DataVolume, so it matches the volume order mapDisks()/buildDomainXML()
	// produce for the same VM (both skip disks with no storage mapping).
	diskIndex := 0
	for _, disk := range dataDisks(vm) {
		destination, mapped := storageMap[disk.StorageContainerUUID]
		if !mapped {
			return nil, liberr.New(
				errNoStorageMapping,
				"vm", vmRef.String(),
				"disk", disk.UUID,
				"storageContainer", disk.StorageContainerUUID)
		}

		var httpSource *cdi.DataVolumeSourceHTTP
		name := migrationImageName(string(r.Migration.UID), vmRef, disk.UUID)
		if element {
			httpSource, err = r.elementHTTPSource(baseURL, name, secret, configMap, client)
		} else {
			httpSource, err = r.centralHTTPSource(vmRef, disk.UUID, name, configMap, client, dvTemplate.Labels)
		}
		if err != nil {
			return nil, liberr.Wrap(err, "vm", vmRef.String(), "disk", disk.UUID)
		}

		dv := r.mapDataVolume(disk, destination, dvTemplate, httpSource, diskIndex)
		dvs = append(dvs, *dv)
		diskIndex++
	}

	return dvs, nil
}

// elementHTTPSource builds a DataVolumeSourceHTTP pointing at a Prism
// Element catalog image's v3 file download endpoint, authenticated with
// the same Basic Auth credentials as the rest of the provider's API.
func (r *Builder) elementHTTPSource(baseURL, name string, secret *core.Secret, configMap *core.ConfigMap, client *Client) (*cdi.DataVolumeSourceHTTP, error) {
	entity, err := client.findImageByName(name)
	if err != nil {
		return nil, err
	}
	if entity == nil {
		return nil, liberr.New(errCatalogImageNotFound, "image", name)
	}
	return &cdi.DataVolumeSourceHTTP{
		URL:           fmt.Sprintf("%s/api/nutanix/v3/images/%s/file", baseURL, entity.Metadata.UUID),
		SecretRef:     secret.Name,
		CertConfigMap: configMap.Name,
	}, nil
}

// centralHTTPSource builds a DataVolumeSourceHTTP pointing at a Prism
// Central catalog image's already-resolved download location. The session
// cookie from resolveImageV4DownloadURL is stored in a dedicated Secret and
// referenced via SecretExtraHeaders (same pattern as OCP VM export tokens)
// so the token is not left in plaintext on the DataVolume spec. There's no
// Basic Auth SecretRef here: the resolved URL/cookie pair is itself the
// credential.
//
// Prism Central redirects to a CVM address that often isn't covered by the
// Prism Element certificate's SAN (the VIP is). The PE VIP serves the same
// entity_download path with the same cookie, so we rewrite the Location
// host to the cluster's external IP when we can discover one.
func (r *Builder) centralHTTPSource(vmRef ref.Ref, diskUUID, name string, configMap *core.ConfigMap, client *Client, labels map[string]string) (*cdi.DataVolumeSourceHTTP, error) {
	downloadURL, cookie, err := r.resolveCentralDownload(client, name)
	if err != nil {
		return nil, err
	}
	cookieSecret, err := r.ensureDownloadCookieSecret(vmRef, diskUUID, cookie, labels)
	if err != nil {
		return nil, err
	}
	return &cdi.DataVolumeSourceHTTP{
		URL:                downloadURL,
		CertConfigMap:      configMap.Name,
		SecretExtraHeaders: []string{cookieSecret.Name},
	}, nil
}

// resolveCentralDownload looks up the v4 catalog image and performs the
// redirect+cookie handshake, rewriting the Location host to the PE VIP when
// possible.
func (r *Builder) resolveCentralDownload(client *Client, imageName string) (downloadURL, cookie string, err error) {
	entity, _, err := client.findImageV4ByName(imageName)
	if err != nil {
		return "", "", err
	}
	if entity == nil {
		return "", "", liberr.New(errCatalogImageNotFound, "image", imageName)
	}
	downloadURL, cookie, err = client.resolveImageV4DownloadURL(entity.ExtID)
	if err != nil {
		return "", "", err
	}
	return client.preferClusterExternalURL(downloadURL), cookie, nil
}

// ensureDownloadCookieSecret creates or updates the per-disk Secret that
// holds the Prism Central download Cookie header for CDI's importer.
func (r *Builder) ensureDownloadCookieSecret(vmRef ref.Ref, diskUUID, cookie string, labels map[string]string) (*core.Secret, error) {
	secretLabels := map[string]string{
		labelDownloadCookie:    "true",
		planbase.AnnDiskSource: diskUUID,
	}
	for k, v := range labels {
		secretLabels[k] = v
	}

	header := cookieHeaderValue(cookie)
	selector := map[string]string{
		labelDownloadCookie:    "true",
		planbase.AnnDiskSource: diskUUID,
	}
	if migrationID, ok := labels["migration"]; ok && migrationID != "" {
		selector["migration"] = migrationID
	}
	list := &core.SecretList{}
	err := r.Destination.List(
		context.TODO(),
		list,
		&client.ListOptions{
			LabelSelector: k8slabels.SelectorFromSet(selector),
			Namespace:     r.Plan.Spec.TargetNamespace,
		},
	)
	if err != nil {
		return nil, liberr.Wrap(err, "vm", vmRef.String(), "disk", diskUUID)
	}

	if len(list.Items) > 0 {
		secret := &list.Items[0]
		secret.StringData = map[string]string{cookieHeaderKey: header}
		if err = r.Destination.Update(context.TODO(), secret); err != nil {
			return nil, liberr.Wrap(err, "secret", secret.Name, "disk", diskUUID)
		}
		r.Log.V(1).Info("Updated Nutanix download cookie secret.",
			"secret", path.Join(secret.Namespace, secret.Name),
			"vm", vmRef.String(),
			"disk", diskUUID)
		return secret, nil
	}

	secret := &core.Secret{
		ObjectMeta: meta.ObjectMeta{
			Namespace: r.Plan.Spec.TargetNamespace,
			GenerateName: strings.Join(
				[]string{r.Plan.Name, vmRef.ID, "dlcookie"},
				"-") + "-",
			Labels: secretLabels,
			Annotations: map[string]string{
				planbase.AnnDiskSource: diskUUID,
			},
		},
		StringData: map[string]string{cookieHeaderKey: header},
	}
	if err = r.Destination.Create(context.TODO(), secret); err != nil {
		return nil, liberr.Wrap(err, "vm", vmRef.String(), "disk", diskUUID)
	}
	r.Log.V(1).Info("Created Nutanix download cookie secret.",
		"secret", path.Join(secret.Namespace, secret.Name),
		"vm", vmRef.String(),
		"disk", diskUUID)
	return secret, nil
}

// setDownloadCookieSecretOwner marks the DataVolume as owner of its
// download-cookie Secret in memory. The caller must persist the Secret.
func (r *Builder) setDownloadCookieSecretOwner(secret *core.Secret, dv *cdi.DataVolume) error {
	if secret == nil || dv == nil || dv.Name == "" {
		return nil
	}

	owner := &cdi.DataVolume{}
	err := r.Destination.Get(
		context.TODO(),
		types.NamespacedName{Namespace: dv.Namespace, Name: dv.Name},
		owner,
	)
	if err != nil {
		return liberr.Wrap(err, "dv.name", dv.Name, "dv.namespace", dv.Namespace)
	}

	return controllerutil.SetOwnerReference(owner, secret, r.Destination.Scheme())
}

// AdoptDownloadCookieSecretOwner sets the DataVolume as owner of its
// download-cookie Secret so Kubernetes GC removes the Secret when the
// DataVolume is deleted. Called from kubevirt.EnsureDataVolumes once the
// DataVolume exists in the API.
func (r *Builder) AdoptDownloadCookieSecretOwner(dv *cdi.DataVolume) error {
	if dv == nil || dv.Name == "" || dv.Spec.Source == nil || dv.Spec.Source.HTTP == nil {
		return nil
	}
	if len(dv.Spec.Source.HTTP.SecretExtraHeaders) == 0 {
		return nil
	}

	secretName := dv.Spec.Source.HTTP.SecretExtraHeaders[0]
	secret := &core.Secret{}
	err := r.Destination.Get(
		context.TODO(),
		types.NamespacedName{Namespace: dv.Namespace, Name: secretName},
		secret,
	)
	if err != nil {
		return liberr.Wrap(err, "secret", secretName, "dv.name", dv.Name)
	}

	if err = r.setDownloadCookieSecretOwner(secret, dv); err != nil {
		return err
	}
	if err = r.Destination.Update(context.TODO(), secret); err != nil {
		return liberr.Wrap(err, "secret", secret.Name, "dv.name", dv.Name)
	}
	return nil
}

func cookieHeaderValue(cookie string) string {
	return "Cookie: " + cookie
}

// RefreshImportCredentials re-resolves the Prism Central download URL/cookie
// for a DataVolume whose importer failed with an auth error, updates the
// SecretExtraHeaders Secret (and the DV URL if the Location changed), and
// returns refreshed=true so the caller can restart the importer pod.
//
// Also re-applies the DataVolume owner reference on the cookie Secret in
// the same Update (see AdoptDownloadCookieSecretOwner for the creation path).
func (r *Builder) RefreshImportCredentials(dv *cdi.DataVolume) (bool, error) {
	if dv == nil || dv.Spec.Source == nil || dv.Spec.Source.HTTP == nil {
		return false, nil
	}
	httpSource := dv.Spec.Source.HTTP
	if len(httpSource.SecretExtraHeaders) == 0 {
		return false, nil
	}

	diskUUID := ""
	if dv.Annotations != nil {
		diskUUID = dv.Annotations[planbase.AnnDiskSource]
	}
	if diskUUID == "" {
		return false, nil
	}

	client := &Client{Context: r.Context}
	if err := client.connect(); err != nil {
		return false, err
	}
	element, err := client.isPrismElement()
	if err != nil {
		return false, err
	}
	if element {
		return false, nil
	}

	vmID := ""
	if dv.Labels != nil {
		vmID = dv.Labels["vmID"]
	}
	if vmID == "" {
		return false, liberr.New("missing vmID label on DataVolume", "dv", path.Join(dv.Namespace, dv.Name))
	}

	imageName := migrationImageName(string(r.Migration.UID), ref.Ref{ID: vmID}, diskUUID)
	downloadURL, cookie, err := r.resolveCentralDownload(client, imageName)
	if err != nil {
		return false, liberr.Wrap(err, "dv", path.Join(dv.Namespace, dv.Name), "disk", diskUUID)
	}

	secretName := httpSource.SecretExtraHeaders[0]
	secret := &core.Secret{}
	err = r.Destination.Get(
		context.TODO(),
		types.NamespacedName{Namespace: dv.Namespace, Name: secretName},
		secret,
	)
	if err != nil {
		return false, liberr.Wrap(err, "secret", secretName)
	}
	secret.StringData = map[string]string{cookieHeaderKey: cookieHeaderValue(cookie)}
	if err = r.setDownloadCookieSecretOwner(secret, dv); err != nil {
		return false, liberr.Wrap(err, "secret", secretName, "dv.name", dv.Name)
	}
	if err = r.Destination.Update(context.TODO(), secret); err != nil {
		return false, liberr.Wrap(err, "secret", secretName)
	}

	if httpSource.URL != downloadURL {
		updated := dv.DeepCopy()
		updated.Spec.Source.HTTP.URL = downloadURL
		if err = r.Destination.Update(context.TODO(), updated); err != nil {
			return false, liberr.Wrap(err, "dv", path.Join(dv.Namespace, dv.Name))
		}
		r.Log.Info("Updated Nutanix download URL after cookie refresh.",
			"dv", path.Join(dv.Namespace, dv.Name),
			"disk", diskUUID)
	}

	r.Log.Info("Refreshed Nutanix download cookie secret.",
		"secret", path.Join(secret.Namespace, secret.Name),
		"dv", path.Join(dv.Namespace, dv.Name),
		"disk", diskUUID)
	return true, nil
}

// RefreshPopulatorCredentials re-resolves the Prism Central download URL/cookie
// for an HTTP populator PVC whose populate pod failed with an auth error,
// updates the EnvFrom secret (and the CR URL if the Location changed), and
// returns refreshed=true so the caller can restart the populate pod.
func (r *Builder) RefreshPopulatorCredentials(pvc *core.PersistentVolumeClaim) (bool, error) {
	if pvc == nil || pvc.Spec.DataSourceRef == nil ||
		pvc.Spec.DataSourceRef.Kind != api.NutanixHTTPVolumePopulatorKind {
		return false, nil
	}

	populator := &api.NutanixHTTPVolumePopulator{}
	err := r.Destination.Get(
		context.TODO(),
		client.ObjectKey{Namespace: pvc.Namespace, Name: pvc.Name},
		populator,
	)
	if err != nil {
		return false, liberr.Wrap(err, "pvc", path.Join(pvc.Namespace, pvc.Name))
	}

	secret := &core.Secret{}
	err = r.Destination.Get(
		context.TODO(),
		types.NamespacedName{Namespace: pvc.Namespace, Name: populator.Spec.SecretName},
		secret,
	)
	if err != nil {
		return false, liberr.Wrap(err, "secret", populator.Spec.SecretName)
	}
	// Prism Element uses the provider Basic Auth secret (no Cookie). Only
	// Prism Central cookie secrets need rotation.
	if _, ok := secret.Data["Cookie"]; !ok {
		return false, nil
	}

	diskUUID := ""
	if pvc.Annotations != nil {
		diskUUID = pvc.Annotations[planbase.AnnDiskSource]
	}
	vmID := ""
	if pvc.Labels != nil {
		vmID = pvc.Labels["vmID"]
	}
	if diskUUID == "" || vmID == "" {
		return false, liberr.New(
			"missing disk/vm identity on populator PVC",
			"pvc", path.Join(pvc.Namespace, pvc.Name))
	}

	ntnx := &Client{Context: r.Context}
	if err = ntnx.connect(); err != nil {
		return false, err
	}
	element, err := ntnx.isPrismElement()
	if err != nil {
		return false, err
	}
	if element {
		return false, nil
	}

	imageName := migrationImageName(string(r.Migration.UID), ref.Ref{ID: vmID}, diskUUID)
	downloadURL, cookie, err := r.resolveCentralDownload(ntnx, imageName)
	if err != nil {
		return false, liberr.Wrap(err, "pvc", path.Join(pvc.Namespace, pvc.Name), "disk", diskUUID)
	}

	secret.Data = httpPopulatorCookieData(r.Source.Secret, cookie)
	secret.StringData = nil
	if err = r.Destination.Update(context.TODO(), secret); err != nil {
		return false, liberr.Wrap(err, "secret", secret.Name)
	}

	if populator.Spec.URL != downloadURL {
		populator.Spec.URL = downloadURL
		if err = r.Destination.Update(context.TODO(), populator); err != nil {
			return false, liberr.Wrap(err, "populator", path.Join(populator.Namespace, populator.Name))
		}
		r.Log.Info("Updated Nutanix HTTP populator URL after cookie refresh.",
			"populator", path.Join(populator.Namespace, populator.Name),
			"disk", diskUUID)
	}

	r.Log.Info("Refreshed Nutanix HTTP populator cookie secret.",
		"secret", path.Join(secret.Namespace, secret.Name),
		"pvc", path.Join(pvc.Namespace, pvc.Name),
		"disk", diskUUID)
	return true, nil
}

func (r *Builder) mapDataVolume(
	disk model.Disk,
	destination api.DestinationStorage,
	dvTemplate *cdi.DataVolume,
	httpSource *cdi.DataVolumeSourceHTTP,
	diskIndex int,
) (dv *cdi.DataVolume) {
	storageClass := destination.StorageClass
	dvSpec := cdi.DataVolumeSpec{
		Source: &cdi.DataVolumeSource{HTTP: httpSource},
		Storage: &cdi.StorageSpec{
			Resources: core.VolumeResourceRequirements{
				Requests: core.ResourceList{
					core.ResourceStorage: *resource.NewQuantity(disk.DiskSizeBytes, resource.BinarySI),
				},
			},
			StorageClassName: &storageClass,
		},
	}
	if destination.AccessMode != "" {
		dvSpec.Storage.AccessModes = []core.PersistentVolumeAccessMode{destination.AccessMode}
	}
	if destination.VolumeMode != "" {
		dvSpec.Storage.VolumeMode = &destination.VolumeMode
	}

	dv = dvTemplate.DeepCopy()
	dv.Spec = dvSpec
	if dv.Annotations == nil {
		dv.Annotations = make(map[string]string)
	}
	dv.Annotations[planbase.AnnDiskSource] = disk.UUID
	dv.Annotations[planbase.AnnDiskIndex] = fmt.Sprintf("%d", diskIndex)
	return dv
}

func (r *Builder) Tasks(vmRef ref.Ref) (tasks []*plan.Task, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}

	for _, disk := range vm.Disks {
		if disk.IsCdrom {
			continue
		}
		mB := disk.DiskSizeBytes / 0x100000
		tasks = append(tasks, &plan.Task{
			Name: disk.UUID,
			Progress: libitr.Progress{
				Total: mB,
			},
			Annotations: map[string]string{
				"unit": "MB",
			},
		})
	}
	return
}

func (r *Builder) TemplateLabels(_ ref.Ref) (map[string]string, error) {
	return make(map[string]string), nil
}

func (r *Builder) ResolveDataVolumeIdentifier(dv *cdi.DataVolume) string {
	if dv.Annotations != nil {
		if id, ok := dv.Annotations[planbase.AnnDiskSource]; ok {
			return id
		}
	}
	return dv.Name
}

func (r *Builder) ResolvePersistentVolumeClaimIdentifier(pvc *core.PersistentVolumeClaim) string {
	if pvc.Annotations != nil {
		if id, ok := pvc.Annotations[planbase.AnnDiskSource]; ok {
			return id
		}
	}
	return pvc.Name
}

// PodEnvironment sets the VM name env var for the virt-v2v pod.
// The domain XML is passed to the pod via a ConfigMap mounted at /tmp/input.xml
// (see ensureNutanixDomainXMLConfigMap in kubevirt.go), so we don't need to
// encode any hardware metadata here.
func (r *Builder) PodEnvironment(vmRef ref.Ref, _ *core.Secret) (env []core.EnvVar, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}
	env = append(env,
		core.EnvVar{Name: "V2V_vmName", Value: vm.Name},
		core.EnvVar{Name: v2vconfig.EnvNutanixDriverRemovalName, Value: "true"},
	)

	staticIPs, staticErr := r.mapMacStaticIps(vm)
	if staticErr != nil {
		err = staticErr
		return
	}
	if staticIPs != "" {
		env = append(env, core.EnvVar{Name: "V2V_staticIPs", Value: staticIPs})
	}
	if linuxMacToIP := mapLinuxMacToIP(vm, r.Context); linuxMacToIP != "" {
		env = append(env, core.EnvVar{Name: v2vconfig.EnvLinuxMacToIPName, Value: linuxMacToIP})
	}

	return
}

// nicIPModes returns the effective IP mode of each NIC, keyed by MAC address.
// Destinations are allocated in NIC order as in mapNetworks, so NICs on the
// same subnet that map to different destinations each get the mode of their
// own destination. A destination's networkIPMode overrides the plan-level
// preserveStaticIPs flag. NICs without a destination have no entry.
func nicIPModes(vm *model.VM, ctx *plancontext.Context) map[string]api.NetworkIPMode {
	nics := make([]planbase.NICRef, 0, len(vm.NICs))
	var pairsBySource map[string][]api.NetworkPair
	if ctx.Map.Network != nil {
		pairsBySource = map[string][]api.NetworkPair{}
	}
	for _, nic := range vm.NICs {
		nics = append(nics, planbase.NICRef{MAC: nic.MACAddress, NetworkID: nic.SubnetUUID})
		if pairsBySource != nil {
			pairsBySource[nic.SubnetUUID] = planbase.FindAllMappingsForNICRef(ref.Ref{ID: nic.SubnetUUID}, ctx.Map.Network)
		}
	}
	modes := map[string]api.NetworkIPMode{}
	for mac, mode := range planbase.ResolveNICModes(nics, pairsBySource, ctx.Plan.Spec.PreserveStaticIPs) {
		modes[mac] = api.NetworkIPMode(mode)
	}
	return modes
}

// mapLinuxMacToIP builds the V2V_linuxMacToIP value: a <MAC>:ip:<IP> entry,
// joined with "_", for each IPv4 address Nutanix reports on a NIC in preserve
// or dhcp mode that has no V2V_staticIPs entry. On Linux guests these entries
// let the network scripts match the NIC to its DHCP lease or its static
// configuration in the guest and keep its interface name. This doesn't need
// Nutanix Guest Tools, unlike V2V_staticIPs.
//
// Addresses that Nutanix reports on more than one NIC of the VM are left out.
// The guest scripts look up DHCP leases by IP alone, so such an address could
// give two NICs the same interface name.
func mapLinuxMacToIP(vm *model.VM, ctx *plancontext.Context) string {
	modes := nicIPModes(vm, ctx)
	shared := sharedIPv4s(vm)
	var entries []string
	seen := map[string]bool{}
	for _, nic := range vm.NICs {
		switch modes[nic.MACAddress] {
		case api.NetworkIPModePreserve:
			if len(nic.StaticIPConfigs) > 0 {
				continue
			}
		case api.NetworkIPModeDHCP:
		default:
			continue
		}
		for _, address := range nic.IPAddresses {
			ip := net.ParseIP(address)
			if ip == nil || ip.To4() == nil || ip.IsLinkLocalUnicast() {
				continue
			}
			if shared[ip.To4().String()] {
				continue
			}
			entry := fmt.Sprintf("%s:ip:%s", nic.MACAddress, ip.To4())
			if seen[entry] {
				continue
			}
			seen[entry] = true
			entries = append(entries, entry)
		}
	}
	return strings.Join(entries, "_")
}

// sharedIPv4s returns the IPv4 addresses that Nutanix reports on more than
// one NIC of the VM. All NICs are counted, including those not selected for
// V2V_linuxMacToIP, because the guest can still have a lease for the address
// on any of them.
func sharedIPv4s(vm *model.VM) map[string]bool {
	owners := map[string]string{}
	shared := map[string]bool{}
	for _, nic := range vm.NICs {
		mac := strings.ToLower(nic.MACAddress)
		addresses := slices.Clone(nic.IPAddresses)
		for _, cfg := range nic.StaticIPConfigs {
			addresses = append(addresses, cfg.IP)
		}
		for _, address := range addresses {
			ip := net.ParseIP(address).To4()
			if ip == nil {
				continue
			}
			key := ip.String()
			if owner, found := owners[key]; found && owner != mac {
				shared[key] = true
			} else {
				owners[key] = mac
			}
		}
	}
	return shared
}

// mapMacStaticIps builds the V2V_staticIPs value for virt-v2v's --mac flag.
// For each NIC that has IP addresses, it looks up the subnet to obtain the
// default gateway, prefix length, and DNS servers, then formats each IP as:
//
//	<MAC>:ip:<IP>,<Gateway>,<PrefixLength>,<DNS1>,<DNS2>,...
//
// Multiple entries are joined with "_". Returns an error if a NIC's subnet
// cannot be found in inventory.
func (r *Builder) mapMacStaticIps(vm *model.VM) (string, error) {
	modes := nicIPModes(vm, r.Context)
	var entries []string
	for _, nic := range vm.NICs {
		if len(nic.StaticIPConfigs) == 0 {
			continue
		}
		if modes[nic.MACAddress] != api.NetworkIPModePreserve {
			continue
		}

		// DNS servers come from the subnet (subnet-wide, not per-IP).
		dnsString := ""
		if nic.SubnetUUID != "" {
			network := &model.Network{}
			if err := r.Source.Inventory.Find(network, ref.Ref{ID: nic.SubnetUUID}); err != nil {
				return "", liberr.Wrap(err, "nic", nic.MACAddress, "subnet", nic.SubnetUUID)
			}
			dnsString = strings.Join(network.DNSServers, ",")
		}

		for _, cfg := range nic.StaticIPConfigs {
			entry := fmt.Sprintf("%s:ip:%s,%s,%d,%s",
				nic.MACAddress, cfg.IP, cfg.Gateway, cfg.Prefix, dnsString)
			entries = append(entries, strings.TrimSuffix(entry, ","))
		}
	}
	return strings.Join(entries, "_"), nil
}

// DomainXML generates a libvirt domain XML document from the Nutanix VM
// inventory data and the volume modes of the supplied PVCs.
func (r *Builder) DomainXML(vmRef ref.Ref, pvcs []*core.PersistentVolumeClaim) (string, error) {
	vm := &model.VM{}
	if err := r.Source.Inventory.Find(vm, vmRef); err != nil {
		return "", liberr.Wrap(err, "vm", vmRef.String())
	}
	return buildDomainXML(vm, pvcs)
}

// buildDomainXML constructs the libvirt domain XML from a Nutanix VM model and
// optional PVCs. Exported for testing; callers that don't have PVCs (e.g. tests
// querying inventory directly) may pass nil, in which case every non-CDROM
// disk is included using placeholder file-backed paths.
//
// Disks are walked in dataDisks(vm) order (SCSI→SATA→IDE→PCI, then
// DeviceIndex) and matched to a PVC by disk UUID (via AnnDiskSource), exactly
// as Builder.mapDisks() does when building the conversion pod's VM spec. A
// disk with no matching PVC (e.g. unmapped storage) is omitted entirely,
// rather than merely defaulting its volume mode, so the resulting disk index
// i stays aligned with the pod mount order that podVolumeMounts() derives
// from that same VM spec (see KubeVirt.getVMVolumes/podVolumeMounts).
func buildDomainXML(vm *model.VM, pvcs []*core.PersistentVolumeClaim) (string, error) {
	disks := dataDisks(vm)
	bootUUID := bootDiskUUID(vm)

	libvirtDisks := make([]libvirtxml.DomainDisk, 0, len(disks))
	i := 0
	for _, disk := range disks {
		var pvc *core.PersistentVolumeClaim
		if pvcs != nil {
			pvc = findPVC(disk.UUID, pvcs)
			if pvc == nil {
				continue
			}
		}

		bus, ok := busTypeMap[disk.AdapterType]
		if !ok {
			bus = "scsi"
		}

		var source libvirtxml.DomainDiskSource
		if pvc != nil && pvc.Spec.VolumeMode != nil && *pvc.Spec.VolumeMode == core.PersistentVolumeBlock {
			source = libvirtxml.DomainDiskSource{
				Block: &libvirtxml.DomainDiskSourceBlock{Dev: fmt.Sprintf("/dev/block%d", i)},
			}
		} else {
			source = libvirtxml.DomainDiskSource{
				File: &libvirtxml.DomainDiskSourceFile{File: fmt.Sprintf("/mnt/disks/disk%d/disk.img", i)},
			}
		}

		devPrefix := "sd"
		if bus == "virtio" {
			devPrefix = "vd"
		}
		devName := devPrefix + diskIndexLetter(i)

		d := libvirtxml.DomainDisk{
			Device: "disk",
			Driver: &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "raw"},
			Source: &source,
			Target: &libvirtxml.DomainDiskTarget{Dev: devName, Bus: bus},
		}
		if disk.UUID == bootUUID {
			d.Boot = &libvirtxml.DomainDeviceBoot{Order: 1}
		}
		libvirtDisks = append(libvirtDisks, d)
		i++
	}

	// NICs — DIRECT_NIC (SR-IOV/passthrough) is omitted because we lack the
	// PCI device data needed to represent it in libvirt XML. Migration concerns
	// for DIRECT_NIC VMs are the responsibility of the validator/concern system.
	var interfaces []libvirtxml.DomainInterface
	for _, nic := range vm.NICs {
		if nic.NicType == "DIRECT_NIC" {
			continue
		}
		nicModel, ok := nicModelMap[nic.Model]
		if !ok {
			nicModel = "virtio"
		}
		interfaces = append(interfaces, libvirtxml.DomainInterface{
			Source: &libvirtxml.DomainInterfaceSource{
				Ethernet: &libvirtxml.DomainInterfaceSourceEthernet{},
			},
			Model: &libvirtxml.DomainInterfaceModel{Type: nicModel},
			MAC:   &libvirtxml.DomainInterfaceMAC{Address: nic.MACAddress},
		})
	}

	// Serial ports
	var serials []libvirtxml.DomainSerial
	var consoles []libvirtxml.DomainConsole
	for _, sp := range vm.SerialPorts {
		serials = append(serials, libvirtxml.DomainSerial{
			Target: &libvirtxml.DomainSerialTarget{
				Port: ptr.To(uint(sp.Index)),
			},
		})
		consoles = append(consoles, libvirtxml.DomainConsole{
			Target: &libvirtxml.DomainConsoleTarget{
				Port: ptr.To(uint(sp.Index)),
			},
		})
	}

	machineType := strings.ToLower(vm.MachineType)
	if machineType == "" {
		machineType = "pc"
	}
	osElem := &libvirtxml.DomainOS{
		Type: &libvirtxml.DomainOSType{
			Arch:    "x86_64",
			Machine: machineType,
			Type:    "hvm",
		},
	}
	if vm.BootType == "UEFI" || vm.BootType == "SECURE_BOOT" {
		osElem.Firmware = "efi"
	}

	// Clock: use timezone offset if HardwareClockTZ is set, otherwise UTC.
	var clockElem *libvirtxml.DomainClock
	if vm.HardwareClockTZ != "" && strings.ToUpper(vm.HardwareClockTZ) != "UTC" {
		clockElem = &libvirtxml.DomainClock{
			Offset:   "timezone",
			TimeZone: vm.HardwareClockTZ,
		}
	} else {
		clockElem = &libvirtxml.DomainClock{Offset: "utc"}
	}

	// SCSI controller: add one virtio-scsi controller when the VM has SCSI disks.
	var controllers []libvirtxml.DomainController
	for _, d := range vm.Disks {
		if d.AdapterType == adapterSCSI {
			controllers = append(controllers, libvirtxml.DomainController{
				Type:  "scsi",
				Index: ptr.To(uint(0)),
				Model: "virtio-scsi",
			})
			break
		}
	}

	// Video: present when VGA console is enabled.
	var videos []libvirtxml.DomainVideo
	if vm.VGAConsoleEnabled {
		videos = append(videos, libvirtxml.DomainVideo{
			Model: libvirtxml.DomainVideoModel{Type: "vga"},
		})
	}

	domain := &libvirtxml.Domain{
		Type: "kvm",
		Name: vm.Name,
		Memory: &libvirtxml.DomainMemory{
			Unit:  "MiB",
			Value: uint(vm.MemorySizeMiB),
		},
		CPU: &libvirtxml.DomainCPU{
			Topology: &libvirtxml.DomainCPUTopology{
				Sockets: vm.NumSockets,
				Cores:   vm.NumVcpusPerSocket,
				Threads: vm.NumThreadsPerCore,
			},
		},
		Clock: clockElem,
		OS:    osElem,
		Devices: &libvirtxml.DomainDeviceList{
			Disks:       libvirtDisks,
			Controllers: controllers,
			Interfaces:  interfaces,
			Serials:     serials,
			Consoles:    consoles,
			Videos:      videos,
		},
	}

	out, err := domain.Marshal()
	if err != nil {
		return "", err
	}
	return out, nil
}

func (r *Builder) LunPersistentVolumes(_ ref.Ref) ([]core.PersistentVolume, error) {
	return nil, nil
}

func (r *Builder) LunPersistentVolumeClaims(_ ref.Ref) ([]core.PersistentVolumeClaim, error) {
	return nil, nil
}

// SupportsVolumePopulators reports whether this cold migration should use a
// volume populator: NFS when diskTransferMethod=nfs, otherwise the HTTP
// populator on the MTV host cluster (remote destinations keep CDI import).
func (r *Builder) SupportsVolumePopulators() bool {
	if r.Plan.IsWarm() {
		return false
	}
	if r.Source.Provider.Setting(api.NutanixDiskTransferMethod) == string(api.DiskTransferNFS) {
		return true
	}
	return r.Plan.Provider.Destination.IsHost()
}

// PopulatorVolumes builds populator-backed PVCs for each non-CDROM disk,
// using NFS or HTTP according to the provider diskTransferMethod setting.
func (r *Builder) PopulatorVolumes(vmRef ref.Ref, annotations map[string]string, secretName string) (pvcs []*core.PersistentVolumeClaim, err error) {
	if r.Source.Provider.Setting(api.NutanixDiskTransferMethod) == string(api.DiskTransferNFS) {
		return r.nfsPopulatorVolumes(vmRef, annotations, secretName)
	}
	return r.httpPopulatorVolumes(vmRef, annotations, secretName)
}

// nfsPopulatorVolumes builds one target PVC per non-CDROM disk, each backed by a
// NutanixNfsVolumePopulator CR that a populator pod fulfils by streaming the
// vmdisk over NFS.
func (r *Builder) nfsPopulatorVolumes(vmRef ref.Ref, annotations map[string]string, secretName string) (pvcs []*core.PersistentVolumeClaim, err error) {
	vm := &model.VM{}
	if err = r.Source.Inventory.Find(vm, vmRef); err != nil {
		return nil, liberr.Wrap(err, "vm", vmRef.String())
	}

	storageMap := map[string]api.DestinationStorage{}
	for _, mapped := range r.Map.Storage.Spec.Map {
		storageMap[mapped.Source.ID] = mapped.Destination
	}

	// NFS is served by the VM's owning Prism Element cluster, not Prism
	// Central. Cluster.ExternalIP is that cluster's VIP.
	cluster := &model.Cluster{}
	if err = r.Source.Inventory.Find(cluster, ref.Ref{ID: vm.Cluster}); err != nil {
		return nil, liberr.Wrap(err, "cluster", vm.Cluster)
	}
	if cluster.ExternalIP == "" {
		return nil, liberr.New("cluster has no external IP for NFS transfer", "cluster", vm.Cluster)
	}

	// The catalog image lookup goes through Prism Central's proxy when the
	// provider is Prism Central, so it needs to know which endpoint type the
	// provider points at.
	client := &Client{Context: r.Context}
	if err = client.connect(); err != nil {
		return nil, err
	}
	element, err := client.isPrismElement()
	if err != nil {
		return nil, err
	}
	imageListURL := catalogImageListURL(r.Source.Provider.Spec.URL, cluster, element)

	namespace := r.Plan.Spec.TargetNamespace
	diskIndex := 0
	for _, disk := range dataDisks(vm) {
		destination, mapped := storageMap[disk.StorageContainerUUID]
		if !mapped {
			return nil, liberr.New(
				errNoStorageMapping,
				"vm", vmRef.String(),
				"disk", disk.UUID,
				"storageContainer", disk.StorageContainerUUID)
		}
		if disk.StorageContainerName == "" {
			return nil, liberr.New(
				"storage container has no name for NFS export",
				"vm", vmRef.String(),
				"disk", disk.UUID,
				"storageContainer", disk.StorageContainerUUID)
		}

		pvcAnnotations := map[string]string{}
		for k, v := range annotations {
			pvcAnnotations[k] = v
		}
		// Tasks are keyed by disk.UUID (see Tasks()); AnnDiskSource is what
		// GetPopulatorTaskName / ResolvePersistentVolumeClaimIdentifier read.
		pvcAnnotations[planbase.AnnDiskSource] = disk.UUID

		storageClass := destination.StorageClass
		accessModes, volumeMode, err := r.resolvePopulatorPVCModes(destination)
		if err != nil {
			return nil, liberr.Wrap(err, "storageClass", storageClass)
		}

		capacity := disk.DiskSizeBytes
		if volumeMode != nil && *volumeMode == core.PersistentVolumeFilesystem {
			capacity, err = utils.CalculateSpaceWithCDIOverhead(
				r.Destination.Client, storageClass, disk.DiskSizeBytes)
			if err != nil {
				return nil, liberr.Wrap(err, "storageClass", storageClass)
			}
		}

		// Include the migration UID so a retried migration gets fresh CRs/PVCs
		// instead of colliding (AlreadyExists) with a stale one from a prior
		// attempt that points at an image a previous Finalize already deleted.
		// Hashed to stay within the 63-char name limit; stable within a
		// migration so re-reconciles are idempotent.
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s-%s-%s", r.Migration.UID, vmRef.ID, disk.UUID)))
		name := fmt.Sprintf("nnvp-%x", sum[:12])
		labels := map[string]string{
			"migration": string(r.Migration.UID),
			"plan":      string(r.Plan.GetUID()),
			"vmID":      vmRef.ID,
			// Keys populator-machinery MAX_POPULATOR_INFLIGHT per PE so
			// NFS does not start every disk's populate pod at once.
			api.LabelSourceHost: cluster.ID,
		}

		pvc := &core.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{
				Namespace:   namespace,
				Name:        name,
				Labels:      labels,
				Annotations: pvcAnnotations,
			},
			Spec: core.PersistentVolumeClaimSpec{
				AccessModes:      accessModes,
				StorageClassName: &storageClass,
				VolumeMode:       volumeMode,
				Resources: core.VolumeResourceRequirements{
					Requests: core.ResourceList{
						core.ResourceStorage: *resource.NewQuantity(capacity, resource.BinarySI),
					},
				},
				DataSourceRef: &core.TypedObjectReference{
					APIGroup: &api.SchemeGroupVersion.Group,
					Kind:     api.NutanixNfsVolumePopulatorKind,
					Name:     name,
				},
			},
		}

		// Read the immutable catalog-image clone PreTransferActions created,
		// not the live source vmdisk -- so a concurrent power-on of the source
		// VM can't tear the copy. The clone's backing vmdisk UUID and container
		// come from the PE v2 image API (v3/v4 don't expose them).
		imageName := migrationImageName(string(r.Migration.UID), vmRef, disk.UUID)
		vmDiskID, imgContainerUUID, rerr := r.resolveCatalogImage(client, imageListURL, imageName)
		if rerr != nil {
			return nil, rerr
		}
		export := disk.StorageContainerName
		if imgContainerUUID != "" && imgContainerUUID != disk.StorageContainerUUID {
			sc := &model.StorageContainer{}
			if ferr := r.Source.Inventory.Find(sc, ref.Ref{ID: imgContainerUUID}); ferr == nil && sc.Name != "" {
				export = sc.Name
			} else {
				return nil, liberr.New(
					"catalog image landed on an unknown container",
					"image", imageName, "container", imgContainerUUID)
			}
		}

		populator := &api.NutanixNfsVolumePopulator{
			ObjectMeta: meta.ObjectMeta{
				Namespace: namespace,
				Name:      name,
				Labels:    labels,
			},
			Spec: api.NutanixNfsVolumePopulatorSpec{
				ServerIP:      cluster.ExternalIP,
				Export:        export,
				SourcePath:    path.Join(".acropolis", "vmdisk", vmDiskID),
				DiskSizeBytes: disk.DiskSizeBytes,
				// The populator machinery wires this secret into the copy pod
				// (EnvFrom + cacert); kubevirt.PopulatorVolumes created it. The
				// copy binary itself doesn't need credentials (NFS is
				// unauthenticated), but the machinery requires a valid name.
				SecretName: secretName,
			},
		}

		if err = r.ensurePopulatorPVCAndCR(pvc, populator); err != nil {
			return nil, err
		}
		pvcs = append(pvcs, pvc)
		diskIndex++
	}

	return pvcs, nil
}

// v2Image is the subset of the Prism Element v2 image API response we need to
// locate a catalog image's immutable backing vmdisk clone.
type v2Image struct {
	Name                 string `json:"name"`
	UUID                 string `json:"uuid"`
	VmDiskID             string `json:"vm_disk_id"`
	StorageContainerUUID string `json:"storage_container_uuid"`
}

// catalogImageListURL returns the Prism Element v2 image list endpoint used
// by resolveCatalogImage.
//
// Prism Element providers query the provider URL directly; the provider
// credentials are Prism Element credentials.
//
// Prism Central providers must not send their (Prism Central) credentials to
// the Prism Element VIP: PC and PE commonly have different accounts, and the
// PE certificate is usually not signed by the CA in the provider secret.
// Instead the request goes to Prism Central with proxyClusterUuid set, and PC
// forwards it to the owning Prism Element using its own trust relationship.
// proxyClusterUuid is not part of Nutanix's documented API (the Prism UI
// relies on it); revisit if Nutanix exposes the image's backing vmdisk
// through a documented PC API.
func catalogImageListURL(providerURL string, cluster *model.Cluster, element bool) string {
	const imagesPath = "/PrismGateway/services/rest/v2.0/images/"
	if element {
		return fmt.Sprintf("%s%s?count=4096", strings.TrimRight(providerURL, "/"), imagesPath)
	}
	query := url.Values{}
	query.Set("count", "4096")
	query.Set("proxyClusterUuid", cluster.ID)
	return fmt.Sprintf("%s%s?%s", strings.TrimRight(providerURL, "/"), imagesPath, query.Encode())
}

// v2ImageListMaxPages bounds resolveCatalogImage's pagination against a
// server that keeps returning pages without reaching total_entities.
const v2ImageListMaxPages = 1000

// httpPopulatorVolumes builds one target PVC per non-CDROM disk, each backed by a
// NutanixHTTPVolumePopulator CR that downloads the catalog image PreTransferActions
// created for that disk.
func (r *Builder) httpPopulatorVolumes(vmRef ref.Ref, annotations map[string]string, secretName string) (pvcs []*core.PersistentVolumeClaim, err error) {
	vm := &model.VM{}
	if err = r.Source.Inventory.Find(vm, vmRef); err != nil {
		return nil, liberr.Wrap(err, "vm", vmRef.String())
	}

	storageMap := map[string]api.DestinationStorage{}
	for _, mapped := range r.Map.Storage.Spec.Map {
		storageMap[mapped.Source.ID] = mapped.Destination
	}

	client := &Client{Context: r.Context}
	if err = client.connect(); err != nil {
		return nil, err
	}
	element, err := client.isPrismElement()
	if err != nil {
		return nil, err
	}
	leaseKey, err := client.prismClusterUUIDForLease(element)
	if err != nil {
		return nil, err
	}

	baseURL := strings.TrimRight(r.Source.Provider.Spec.URL, "/")
	namespace := r.Plan.Spec.TargetNamespace
	saName := annotations[populator_machinery.AnnPopulatorServiceAccount]
	if saName == "" {
		saName = populatorServiceAccount
	}
	if err = r.ensureHTTPPopulatorLeaseRBAC(namespace, saName); err != nil {
		return nil, err
	}
	diskIndex := 0
	endpoint := api.NutanixEndpointCentral
	if element {
		endpoint = api.NutanixEndpointElement
	}
	labels := map[string]string{
		"migration":              string(r.Migration.UID),
		"plan":                   string(r.Plan.GetUID()),
		"vmID":                   vmRef.ID,
		api.LabelSourceHost:      leaseKey,
		api.LabelNutanixEndpoint: endpoint,
	}
	for _, disk := range dataDisks(vm) {
		destination, mapped := storageMap[disk.StorageContainerUUID]
		if !mapped {
			return nil, liberr.New(
				errNoStorageMapping,
				"vm", vmRef.String(),
				"disk", disk.UUID,
				"storageContainer", disk.StorageContainerUUID)
		}

		imageName := migrationImageName(string(r.Migration.UID), vmRef, disk.UUID)
		downloadURL, transferSecret, perr := r.resolveHTTPPopulatorSource(
			element, baseURL, imageName, vmRef, disk.UUID, secretName, client)
		if perr != nil {
			return nil, liberr.Wrap(perr, "vm", vmRef.String(), "disk", disk.UUID)
		}

		pvcAnnotations := map[string]string{}
		for k, v := range annotations {
			pvcAnnotations[k] = v
		}
		pvcAnnotations[planbase.AnnDiskSource] = disk.UUID
		pvcAnnotations[planbase.AnnDiskIndex] = fmt.Sprintf("%d", diskIndex)
		if pvcAnnotations[populator_machinery.AnnPopulatorServiceAccount] == "" {
			pvcAnnotations[populator_machinery.AnnPopulatorServiceAccount] = saName
		}

		sum := sha256.Sum256([]byte(fmt.Sprintf("%s-%s-%s", r.Migration.UID, vmRef.ID, disk.UUID)))
		name := fmt.Sprintf("nhvp-%x", sum[:12])

		storageClass := destination.StorageClass
		accessModes, volumeMode, err := r.resolvePopulatorPVCModes(destination)
		if err != nil {
			return nil, liberr.Wrap(err, "storageClass", storageClass)
		}

		capacity := disk.DiskSizeBytes
		if volumeMode != nil && *volumeMode == core.PersistentVolumeFilesystem {
			capacity, err = utils.CalculateSpaceWithCDIOverhead(
				r.Destination.Client, storageClass, disk.DiskSizeBytes)
			if err != nil {
				return nil, liberr.Wrap(err, "storageClass", storageClass)
			}
		}

		pvc := &core.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{
				Namespace:   namespace,
				Name:        name,
				Labels:      labels,
				Annotations: pvcAnnotations,
			},
			Spec: core.PersistentVolumeClaimSpec{
				AccessModes:      accessModes,
				StorageClassName: &storageClass,
				VolumeMode:       volumeMode,
				Resources: core.VolumeResourceRequirements{
					Requests: core.ResourceList{
						core.ResourceStorage: *resource.NewQuantity(capacity, resource.BinarySI),
					},
				},
				DataSourceRef: &core.TypedObjectReference{
					APIGroup: &api.SchemeGroupVersion.Group,
					Kind:     api.NutanixHTTPVolumePopulatorKind,
					Name:     name,
				},
			},
		}

		populator := &api.NutanixHTTPVolumePopulator{
			ObjectMeta: meta.ObjectMeta{
				Namespace: namespace,
				Name:      name,
				Labels:    labels,
			},
			Spec: api.NutanixHTTPVolumePopulatorSpec{
				URL:           downloadURL,
				SecretName:    transferSecret,
				DiskSizeBytes: disk.DiskSizeBytes,
			},
		}

		if err = r.ensurePopulatorPVCAndCR(pvc, populator); err != nil {
			return nil, err
		}
		pvcs = append(pvcs, pvc)
		diskIndex++
	}
	return pvcs, nil
}

// resolveHTTPPopulatorSource returns the download URL and the secret the
// populator pod should EnvFrom. Prism Element uses Basic Auth from the
// provider secret copy; Prism Central uses a Cookie secret that also carries
// TLS material (ca.crt / insecureSkipVerify).
func (r *Builder) resolveHTTPPopulatorSource(
	element bool,
	baseURL, imageName string,
	vmRef ref.Ref,
	diskUUID, providerSecretName string,
	client *Client,
) (downloadURL, secretName string, err error) {
	if element {
		entity, ferr := client.findImageByName(imageName)
		if ferr != nil {
			return "", "", ferr
		}
		if entity == nil {
			return "", "", liberr.New(errCatalogImageNotFound, "image", imageName)
		}
		return fmt.Sprintf("%s/api/nutanix/v3/images/%s/file", baseURL, entity.Metadata.UUID),
			providerSecretName, nil
	}

	downloadURL, cookie, err := r.resolveCentralDownload(client, imageName)
	if err != nil {
		return "", "", err
	}
	secret, err := r.ensureHTTPPopulatorCookieSecret(vmRef, diskUUID, cookie, map[string]string{
		"migration":      string(r.Migration.UID),
		"plan":           string(r.Plan.GetUID()),
		"plan-name":      r.Plan.Name,
		"plan-namespace": r.Plan.Namespace,
		"vm":             vmRef.ID,
		"vmID":           vmRef.ID,
		"resource":       "vm-config",
	})
	if err != nil {
		return "", "", err
	}
	return downloadURL, secret.Name, nil
}

// httpPopulatorCookieData builds EnvFrom data for the HTTP populator: Cookie
// plus TLS material from the provider secret. Prism Central credentials are
// intentionally omitted — entity_download may fall back to v3 /file on the
// PE VIP with the same Cookie, never with PC Basic Auth.
func httpPopulatorCookieData(provider *core.Secret, cookie string) map[string][]byte {
	data := map[string][]byte{"Cookie": []byte(cookie)}
	if ca, ok := libutil.GetCACert(provider); ok {
		data["ca.crt"] = ca
	}
	if insecure, ok := provider.Data["insecureSkipVerify"]; ok {
		data["insecureSkipVerify"] = insecure
	}
	return data
}

// ensureHTTPPopulatorCookieSecret creates/updates the per-disk Secret the
// populator EnvFroms for Prism Central downloads: Cookie plus ca.crt /
// insecureSkipVerify for the TLS client.
func (r *Builder) ensureHTTPPopulatorCookieSecret(
	vmRef ref.Ref,
	diskUUID, cookie string,
	labels map[string]string,
) (*core.Secret, error) {
	secretLabels := map[string]string{
		labelHTTPPopulatorCookie: "true",
		planbase.AnnDiskSource:   diskUUID,
	}
	for k, v := range labels {
		secretLabels[k] = v
	}
	data := httpPopulatorCookieData(r.Source.Secret, cookie)

	selector := map[string]string{
		labelHTTPPopulatorCookie: "true",
		planbase.AnnDiskSource:   diskUUID,
	}
	if migrationID, ok := labels["migration"]; ok && migrationID != "" {
		selector["migration"] = migrationID
	}
	list := &core.SecretList{}
	err := r.Destination.List(
		context.TODO(),
		list,
		&client.ListOptions{
			LabelSelector: k8slabels.SelectorFromSet(selector),
			Namespace:     r.Plan.Spec.TargetNamespace,
		},
	)
	if err != nil {
		return nil, liberr.Wrap(err, "vm", vmRef.String(), "disk", diskUUID)
	}

	if len(list.Items) > 0 {
		secret := &list.Items[0]
		secret.Data = data
		secret.StringData = nil
		if secret.Labels == nil {
			secret.Labels = map[string]string{}
		}
		for k, v := range secretLabels {
			secret.Labels[k] = v
		}
		if err = r.Destination.Update(context.TODO(), secret); err != nil {
			return nil, liberr.Wrap(err, "secret", secret.Name, "disk", diskUUID)
		}
		return secret, nil
	}

	secret := &core.Secret{
		ObjectMeta: meta.ObjectMeta{
			Namespace: r.Plan.Spec.TargetNamespace,
			GenerateName: strings.Join(
				[]string{r.Plan.Name, vmRef.ID, "httppop"},
				"-") + "-",
			Labels: secretLabels,
			Annotations: map[string]string{
				planbase.AnnDiskSource: diskUUID,
			},
		},
		Data: data,
	}
	if err = r.Destination.Create(context.TODO(), secret); err != nil {
		return nil, liberr.Wrap(err, "vm", vmRef.String(), "disk", diskUUID)
	}
	return secret, nil
}

func populatorLeaseRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{{
		APIGroups: []string{"coordination.k8s.io"},
		Resources: []string{"leases"},
		Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
	}}
}

func ensureRoleBindingSubject(binding *rbacv1.RoleBinding, subject rbacv1.Subject) {
	for _, s := range binding.Subjects {
		if s.Kind == subject.Kind && s.Name == subject.Name && s.Namespace == subject.Namespace {
			return
		}
	}
	binding.Subjects = append(binding.Subjects, subject)
}

// resolvePopulatorPVCModes keeps explicit storage-map AccessMode/VolumeMode
// and fills any unspecified mode from the StorageProfile. When the map
// supplies both modes, the profile is not required.
func (r *Builder) resolvePopulatorPVCModes(
	destination api.DestinationStorage,
) ([]core.PersistentVolumeAccessMode, *core.PersistentVolumeMode, error) {
	if destination.AccessMode != "" && destination.VolumeMode != "" {
		volumeMode := destination.VolumeMode
		return []core.PersistentVolumeAccessMode{destination.AccessMode}, &volumeMode, nil
	}
	// Access mode from the map is enough; volume mode may come from a
	// StorageProfile that has no access modes (GetVolumeAndAccessMode errors
	// in that case).
	if destination.AccessMode != "" {
		volumeMode, err := r.volumeModeFromStorageProfile(destination.StorageClass)
		if err != nil {
			return nil, nil, err
		}
		return []core.PersistentVolumeAccessMode{destination.AccessMode}, volumeMode, nil
	}
	accessModes, volumeMode, err := utils.GetVolumeAndAccessMode(
		r.Destination.Client, destination.StorageClass)
	if err != nil {
		return nil, nil, err
	}
	if destination.VolumeMode != "" {
		vm := destination.VolumeMode
		volumeMode = &vm
	}
	return accessModes, volumeMode, nil
}

func (r *Builder) volumeModeFromStorageProfile(storageClass string) (*core.PersistentVolumeMode, error) {
	filesystemMode := core.PersistentVolumeFilesystem
	storageProfile := &cdi.StorageProfile{}
	err := r.Destination.Get(context.TODO(), client.ObjectKey{Name: storageClass}, storageProfile)
	if err != nil {
		return nil, err
	}
	if len(storageProfile.Status.ClaimPropertySets) > 0 &&
		storageProfile.Status.ClaimPropertySets[0].VolumeMode != nil {
		return storageProfile.Status.ClaimPropertySets[0].VolumeMode, nil
	}
	return &filesystemMode, nil
}

// ensureHTTPPopulatorLeaseRBAC creates the populator ServiceAccount and lease
// Role/RoleBinding used by nutanix-http-populator pods (same pattern as xcopy).
func (r *Builder) ensureHTTPPopulatorLeaseRBAC(namespace, saName string) error {
	if saName == "" {
		saName = populatorServiceAccount
	}
	sa := &core.ServiceAccount{
		ObjectMeta: meta.ObjectMeta{Name: saName, Namespace: namespace},
	}
	if err := r.Destination.Create(context.TODO(), sa, &client.CreateOptions{}); err != nil && !k8serr.IsAlreadyExists(err) {
		return liberr.Wrap(err, "serviceAccount", saName)
	}

	leaseNS := settings.Settings.HostLeaseNamespace
	if leaseNS == "" {
		leaseNS = "openshift-mtv"
	}
	rules := populatorLeaseRules()
	role := &rbacv1.Role{
		ObjectMeta: meta.ObjectMeta{Name: populatorLeaseRoleName, Namespace: leaseNS},
		Rules:      rules,
	}
	if _, err := controllerutil.CreateOrPatch(context.TODO(), r.Destination.Client, role, func() error {
		role.Rules = rules
		return nil
	}); err != nil {
		return liberr.Wrap(err, "role", populatorLeaseRoleName)
	}

	binding := &rbacv1.RoleBinding{
		ObjectMeta: meta.ObjectMeta{Name: populatorLeaseRoleName + "-binding", Namespace: leaseNS},
	}
	subject := rbacv1.Subject{
		Kind:      "ServiceAccount",
		Name:      saName,
		Namespace: namespace,
	}
	if _, err := controllerutil.CreateOrPatch(context.TODO(), r.Destination.Client, binding, func() error {
		binding.RoleRef = rbacv1.RoleRef{
			Kind:     "Role",
			Name:     populatorLeaseRoleName,
			APIGroup: "rbac.authorization.k8s.io",
		}
		ensureRoleBindingSubject(binding, subject)
		return nil
	}); err != nil {
		return liberr.Wrap(err, "roleBinding", populatorLeaseRoleName+"-binding")
	}
	return nil
}

// ensurePopulatorPVCAndCR creates the target PVC and its populator CR
// idempotently, wiring an OwnerReference from the CR back to the created PVC.
func (r *Builder) ensurePopulatorPVCAndCR(pvc *core.PersistentVolumeClaim, populator client.Object) error {
	err := r.Destination.Create(context.TODO(), pvc, &client.CreateOptions{})
	if err != nil && !k8serr.IsAlreadyExists(err) {
		return liberr.Wrap(err)
	}
	created := &core.PersistentVolumeClaim{}
	if err = r.Destination.Get(context.TODO(), client.ObjectKey{Namespace: pvc.Namespace, Name: pvc.Name}, created); err != nil {
		return liberr.Wrap(err)
	}
	pvc.ObjectMeta = created.ObjectMeta

	populator.SetOwnerReferences([]meta.OwnerReference{{
		APIVersion: "v1",
		Kind:       "PersistentVolumeClaim",
		Name:       created.Name,
		UID:        created.UID,
	}})
	err = r.Destination.Create(context.TODO(), populator, &client.CreateOptions{})
	if err != nil && !k8serr.IsAlreadyExists(err) {
		return liberr.Wrap(err)
	}
	return nil
}

// resolveCatalogImage finds the catalog image (created by PreTransferActions)
// by name via the Prism Element v2 image API (see catalogImageListURL) and
// returns its backing vmdisk UUID and container UUID. The v3/v4 image APIs
// don't expose the backing vmdisk, and v4-created images still appear in v2
// on the PE, so v2 is the reliable lookup regardless of how the image was
// created.
//
// The v2 list returns at most `count` entities per request (v2 pages are
// 1-based), so the lookup pages through the list, following
// metadata.total_entities, until the image is found or every entity has been
// searched.
//
// PreTransferActions creates the image asynchronously and the migration loop
// calls PopulatorVolumes before the image is guaranteed ready, so a
// not-yet-visible (or not-yet-backed) image is reported as
// ProviderNotReadyError to requeue rather than fail the migration.
//
// The request goes through the shared, already-connected Nutanix client so
// it uses the same TLS trust (ca.crt or the legacy cacert key,
// insecureSkipVerify), authentication, 429/503 retry handling and request
// metrics as every other Prism call the adapter makes.
func (r *Builder) resolveCatalogImage(client *Client, endpoint, imageName string) (vmDiskID, containerUUID string, err error) {
	notReady := web.ProviderNotReadyError{Provider: r.Source.Provider}
	searched := 0
	for page := 1; ; page++ {
		if page > v2ImageListMaxPages {
			return "", "", liberr.New(
				"v2 image list pagination limit exceeded",
				"endpoint", endpoint,
				"pages", v2ImageListMaxPages)
		}
		var out struct {
			Entities []v2Image `json:"entities"`
			Metadata struct {
				TotalEntities int `json:"total_entities"`
			} `json:"metadata"`
		}
		// The first page is the default (no page param); only advancing
		// to the next page adds one.
		var params []libweb.Param
		if page > 1 {
			params = append(params, libweb.Param{Key: "page", Value: strconv.Itoa(page)})
		}
		status, err := client.Get(endpoint, &out, params...)
		if err != nil {
			return "", "", liberr.Wrap(err, "endpoint", endpoint)
		}
		if status != http.StatusOK {
			return "", "", liberr.New("v2 image list failed", "endpoint", endpoint, "status", status)
		}
		for _, img := range out.Entities {
			if img.Name != imageName {
				continue
			}
			if img.VmDiskID == "" {
				// Image exists but its backing clone isn't populated yet.
				return "", "", notReady
			}
			return img.VmDiskID, img.StorageContainerUUID, nil
		}
		searched += len(out.Entities)
		// Stop once every entity the server reported has been searched,
		// or when a page past the end of the collection comes back empty.
		if len(out.Entities) == 0 || searched >= out.Metadata.TotalEntities {
			break
		}
	}
	// Image not created/visible yet; PreTransferActions is still working.
	return "", "", notReady
}

// PopulatorTransferredBytes derives transferred bytes from the percentage the
// populator-machinery writes to the CR's status.progress (0-100), scaled by the
// disk's provisioned size. The migration controller reconverts this to a
// percentage against the task total (in MiB).
func (r *Builder) PopulatorTransferredBytes(pvc *core.PersistentVolumeClaim) (int64, error) {
	ref := pvc.Spec.DataSourceRef
	if ref == nil {
		return 0, nil
	}
	switch ref.Kind {
	case api.NutanixHTTPVolumePopulatorKind:
		httpPop := &api.NutanixHTTPVolumePopulator{}
		err := r.Destination.Get(context.TODO(), client.ObjectKey{Namespace: pvc.Namespace, Name: pvc.Name}, httpPop)
		if err != nil {
			if k8serr.IsNotFound(err) {
				return 0, nil
			}
			return 0, liberr.Wrap(err)
		}
		return transferredBytesFromProgress(httpPop.Status.Progress, httpPop.Spec.DiskSizeBytes), nil
	case api.NutanixNfsVolumePopulatorKind:
		nfsPop := &api.NutanixNfsVolumePopulator{}
		err := r.Destination.Get(context.TODO(), client.ObjectKey{Namespace: pvc.Namespace, Name: pvc.Name}, nfsPop)
		if err != nil {
			if k8serr.IsNotFound(err) {
				return 0, nil
			}
			return 0, liberr.Wrap(err)
		}
		return transferredBytesFromProgress(nfsPop.Status.Progress, nfsPop.Spec.DiskSizeBytes), nil
	default:
		return 0, nil
	}
}

func transferredBytesFromProgress(progress string, diskSizeBytes int64) int64 {
	pct := 0.0
	if progress != "" {
		if parsed, err := strconv.ParseFloat(progress, 64); err == nil {
			pct = parsed
		}
	}
	return int64(pct / 100.0 * float64(diskSizeBytes))
}

func (r *Builder) PopulatorOffloadInfo(_ *core.PersistentVolumeClaim) (map[string]string, error) {
	return map[string]string{}, nil
}

func (r *Builder) PopulatorXcopyUsed(_ *core.PersistentVolumeClaim) (string, bool, error) {
	return "", false, nil
}

func (r *Builder) SetPopulatorDataSourceLabels(_ ref.Ref, _ []*core.PersistentVolumeClaim) error {
	return nil
}

// GetPopulatorTaskName returns the disk identifier the pipeline task is keyed
// on (disk.UUID; see Tasks()).
func (r *Builder) GetPopulatorTaskName(pvc *core.PersistentVolumeClaim) (string, error) {
	return pvc.Annotations[planbase.AnnDiskSource], nil
}

func (r *Builder) PreferenceName(_ ref.Ref, _ *core.ConfigMap) (string, error) {
	return "", nil
}

func (r *Builder) ConfigMaps(_ ref.Ref) ([]core.ConfigMap, error) {
	return nil, nil
}

func (r *Builder) Secrets(_ ref.Ref) ([]core.Secret, error) {
	return nil, nil
}

func (r *Builder) ConversionPodConfig(_ ref.Ref) (*planbase.ConversionPodConfigResult, error) {
	return &planbase.ConversionPodConfigResult{}, nil
}

func (r *Builder) NetAppShiftPVCs(_ ref.Ref, _ map[string]string) ([]core.PersistentVolumeClaim, error) {
	return nil, nil
}

func (r *Builder) CsiImportPVCs(_ ref.Ref, _ map[string]string) ([]core.PersistentVolumeClaim, error) {
	return nil, nil
}

func (r *Builder) SourceVMLabelsAndAnnotations(_ ref.Ref, _ *api.TagMapping) (labels map[string]string, annotations map[string]string, sanitizationReport map[string]string, err error) {
	// TODO: map Nutanix categories to destination labels/annotations
	return
}

// dataDisks returns non-CDROM disks sorted SCSI→SATA→IDE→PCI then by
// DeviceIndex. This order determines the disk mount index in the conversion pod.
func dataDisks(vm *model.VM) []model.Disk {
	var disks []model.Disk
	for _, d := range vm.Disks {
		if !d.IsCdrom && d.DeviceType != "CDROM" {
			disks = append(disks, d)
		}
	}
	sort.Slice(disks, func(i, j int) bool {
		pi := adapterPriority[disks[i].AdapterType]
		pj := adapterPriority[disks[j].AdapterType]
		if pi != pj {
			return pi < pj
		}
		return disks[i].DeviceIndex < disks[j].DeviceIndex
	})
	return disks
}

func diskIndexLetter(i int) string {
	if i < len(diskLetters) {
		return string(diskLetters[i])
	}
	adjusted := i - len(diskLetters)
	return diskIndexLetter(adjusted/len(diskLetters)) + string(diskLetters[adjusted%len(diskLetters)])
}
