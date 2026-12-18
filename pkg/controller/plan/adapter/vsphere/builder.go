package vsphere

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"net"
	liburl "net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"k8s.io/klog/v2"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	basecontroller "github.com/kubev2v/forklift/pkg/controller/base"
	appliancectrl "github.com/kubev2v/forklift/pkg/controller/copyappliance"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	utils "github.com/kubev2v/forklift/pkg/controller/plan/util"
	"github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libitr "github.com/kubev2v/forklift/pkg/lib/itinerary"
	libref "github.com/kubev2v/forklift/pkg/lib/ref"
	"github.com/kubev2v/forklift/pkg/lib/util"
	"github.com/kubev2v/forklift/pkg/nbd/announce"
	"github.com/kubev2v/forklift/pkg/settings"
	"github.com/kubev2v/forklift/pkg/storage/resolver"
	"github.com/kubev2v/forklift/pkg/templateutil"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/types"
	core "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/utils/ptr"
	cnv "kubevirt.io/api/core/v1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// BIOS types
const (
	Efi  = "efi"
	BIOS = "bios"
)

// Bus types
const (
	Virtio = "virtio"
	E1000e = "e1000e"
)

// Input types
const (
	Tablet = "tablet"
)

// Network types
const (
	Pod     = "pod"
	Multus  = "multus"
	Ignored = "ignored"
)

// Template labels
const (
	TemplateOSLabel       = "os.template.kubevirt.io/%s"
	TemplateWorkloadLabel = "workload.template.kubevirt.io/server"
	TemplateFlavorLabel   = "flavor.template.kubevirt.io/medium"
	TemplateNAALabel      = "volume.csi.k8s.io/affinity-source-naa"
)

// Operating Systems
const (
	DefaultWindows = "win10"
	DefaultLinux   = "rhel8.1"
	Unknown        = "unknown"
	WindowsPrefix  = "win"
)

// Generic cluster preferences shipped with common-instancetypes. They are used
// when no specific preference can be resolved for the guest (MTV-8046).
const (
	WindowsPreference = "windows"
	LinuxPreference   = "linux"
)

const (
	Shareable = "shareable"
)

// Map of vmware guest ids to osinfo ids.
var osMap = map[string]string{
	"centos64Guest":              "centos5.11",
	"centos6_64Guest":            "centos6.10",
	"centos6Guest":               "centos6.10",
	"centos7_64Guest":            "centos7.0",
	"centos7Guest":               "centos7.0",
	"centos8_64Guest":            "centos8",
	"centos8Guest":               "centos8",
	"debian4_64Guest":            "debian4",
	"debian4Guest":               "debian4",
	"debian5_64Guest":            "debian5",
	"debian5Guest":               "debian5",
	"debian6_64Guest":            "debian6",
	"debian6Guest":               "debian6",
	"debian7_64Guest":            "debian7",
	"debian7Guest":               "debian7",
	"debian8_64Guest":            "debian8",
	"debian8Guest":               "debian8",
	"debian9_64Guest":            "debian9",
	"debian9Guest":               "debian9",
	"debian10_64Guest":           "debian10",
	"debian10Guest":              "debian10",
	"fedora64Guest":              "fedora31",
	"fedoraGuest":                "fedora31",
	"genericLinuxGuest":          "linux",
	"rhel6_64Guest":              "rhel6.10",
	"rhel6Guest":                 "rhel6.10",
	"rhel7_64Guest":              "rhel7.7",
	"rhel7Guest":                 "rhel7.7",
	"rhel8_64Guest":              "rhel8.1",
	"rhel9_64Guest":              "rhel9.4",
	"ubuntu64Guest":              "ubuntu18.04",
	"ubuntuGuest":                "ubuntu18.04",
	"win2000AdvServGuest":        "win2k",
	"win2000ProGuest":            "win2k",
	"win2000ServGuest":           "win2k",
	"windows7Guest":              "win7",
	"windows7_64Guest":           "win7",
	"windows7Server64Guest":      "win2k8r2",
	"windows8_64Guest":           "win8",
	"windows8Guest":              "win8",
	"windows8Server64Guest":      "win2k12r2",
	"windows9_64Guest":           "win10",
	"windows9Guest":              "win10",
	"windows9Server64Guest":      "win2k19",
	"windows2019srv_64Guest":     "win2k19",
	"windows2019srvNext_64Guest": "win2k22",
	"windows2022srvNext_64Guest": "win2k25",
}

// Global list of legacy guest OS identifiers and names (OSes without native SHA-2 support)
var legacyIdentifiers = []string{
	"windows xp",
	"winXPProGuest",
	"server 2003",
	"winNetEnterpriseGuest",
	"winNetStandardGuest",
	"winNetEnterprise64Guest",
	"vista",
	"windowsVistaGuest",
	"server 2008",
	"longhornGuest",
	"windows 7",
	"windows7Guest",
	"server 2008 r2",
	"windows7Server64Guest",
}

// Regex which matches the snapshot identifier suffix of a
// vSphere disk backing file.
var backingFilePattern = regexp.MustCompile(`-\d\d\d\d\d\d.vmdk`)

var sanitizeNameRx = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

// vSphere builder.
type Builder struct {
	*plancontext.Context
	// Host CRs.
	hosts map[string]*api.Host
}

// Create DataVolume certificate configmap.
// No-op for vSphere.
func (r *Builder) ConfigMap(_ ref.Ref, _ *core.Secret, _ *core.ConfigMap) (err error) {
	return
}

func IsLegacyWindows(vm *model.VM) bool {
	guestID := strings.ToLower(vm.GuestID)
	guestName := strings.ToLower(vm.GuestName)

	for _, id := range legacyIdentifiers {
		if strings.Contains(guestID, id) || strings.Contains(guestName, id) {
			return true
		}
	}
	return false
}

func (r *Builder) PodEnvironment(vmRef ref.Ref, sourceSecret *core.Secret) (env []core.EnvVar, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}
	if !r.shouldMigrateSharedDisks(vm) {
		vm.RemoveSharedDisks()
	}
	r.removeExcludedDisks(vm)
	nicKeys, pairsBySource, err := r.buildNICResolver(vm.NICs)
	if err != nil {
		return
	}
	macs := make([]string, len(vm.NICs))
	for i, nic := range vm.NICs {
		macs[i] = nic.MAC
	}
	macsToIps := ""
	nicRefs, err := planbase.NICRefsFromKeys(macs, nicKeys)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	modeByMAC := planbase.ResolveNICModes(nicRefs, pairsBySource, r.Plan.Spec.PreserveStaticIPs)
	// Honor resolved preserve modes. Fall back to the plan-level flag only when
	// matching produced no modes (empty map), so a dhcp/none override still wins.
	// DHCP is also mapped on Linux so virt-v2v can write udev naming rules.
	shouldPreserve := planbase.HasPreserveMode(modeByMAC) ||
		(r.Plan.Spec.PreserveStaticIPs && len(modeByMAC) == 0)
	if shouldPreserve || planbase.HasDHCPMode(modeByMAC) {
		macsToIps, err = r.mapMacStaticIps(vm, modeByMAC)
		if err != nil {
			return
		}
	}

	useLegacyDrivers := false
	if r.Plan.Spec.InstallLegacyDrivers == nil {
		useLegacyDrivers = IsLegacyWindows(vm)
	} else {
		useLegacyDrivers = *r.Plan.Spec.InstallLegacyDrivers
	}

	if useLegacyDrivers {
		env = append(env, core.EnvVar{
			Name:  "VIRTIO_WIN",
			Value: "/usr/local/virtio-win-legacy.iso",
		})
	} else if isWindows(vm) {
		var manualMACs []string
		for _, gn := range vm.GuestNetworks {
			if mode, ok := modeByMAC[gn.MAC]; ok && mode != string(api.NetworkIPModePreserve) {
				continue
			}
			if gn.Origin == string(types.NetIpConfigInfoIpAddressOriginManual) {
				manualMACs = append(manualMACs, gn.MAC)
			}
		}
		if planbase.HasMultipleIPsPerMAC(manualMACs) {
			env = append(env, core.EnvVar{
				Name:  "V2V_multipleIPsPerNic",
				Value: "true",
			})
		}
	}

	if vm.HostName != "" {
		env = append(env, core.EnvVar{
			Name:  "V2V_HOSTNAME",
			Value: vm.HostName,
		})
	}
	planVM := r.getPlanVM(vm)
	if planVM != nil && planVM.NbdeClevis {
		env = append(env, core.EnvVar{
			Name:  "V2V_NBDE_CLEVIS",
			Value: "true",
		})
	}
	if planVM != nil && len(planVM.ExcludeDisks) > 0 {
		env = append(env, core.EnvVar{
			Name:  "V2V_excludeDiskBusAddresses",
			Value: strings.Join(planVM.ExcludeDisks, ","),
		})
	}

	libvirtURL, fingerprint, err := r.getSourceDetails(vm, sourceSecret)
	if err != nil {
		return
	}

	env = append(
		env,
		core.EnvVar{
			Name:  "V2V_vmName",
			Value: vm.Name,
		},
		core.EnvVar{
			Name:  "V2V_libvirtURL",
			Value: libvirtURL.String(),
		},
		core.EnvVar{
			Name:  "V2V_source",
			Value: "vSphere",
		},
		// The fingerpint/thumbprint is not confidential since one can retrieve
		// it from the server as we do, so we don't have to place it in a secret
		core.EnvVar{
			Name:  "V2V_fingerprint",
			Value: fingerprint,
		},
		core.EnvVar{
			Name:  "V2V_extra_args",
			Value: settings.Settings.VirtV2vExtraArgs,
		},
		core.EnvVar{
			Name:  "V2V_inspector_extra_args",
			Value: settings.Settings.VirtV2vInspectorExtraArgs,
		},
	)
	if macsToIps != "" {
		if shouldPreserve {
			env = append(env, core.EnvVar{Name: "V2V_preserveStaticIPs", Value: "true"})
		}
		env = append(env, core.EnvVar{Name: "V2V_staticIPs", Value: macsToIps})
	}

	// Only collect Pod-network MACs for masquerade interfaces on IPv6-enabled
	// clusters. UDN namespaces use l2bridge (not masquerade) and IPv4-only
	// clusters need no special Pod network config.
	hasUDN := r.Plan.DestinationHasUdnNetwork(r.Destination)
	if !hasUDN {
		hasIPv6, detectErr := planbase.PodNetworkHasIPv6(context.TODO(), r.Destination.Client)
		if detectErr != nil {
			err = liberr.Wrap(detectErr, "podNetworkHasIPv6")
			return
		}
		if hasIPv6 {
			if nicKeys, pairsBySource, resolverErr := r.buildNICResolver(vm.NICs); resolverErr == nil {
				podMacs := planbase.CollectPodNetworkMACs(nicKeys, pairsBySource, vm.NICs, func(nic vsphere.NIC) string {
					return nic.MAC
				})
				if len(podMacs) > 0 {
					env = append(env, core.EnvVar{
						Name:  "V2V_podNetworkIPv6MACs",
						Value: strings.Join(podMacs, ","),
					})
				}
			}
		}
	}

	nbdURIs, nbdErr := r.nbdDiskURIsForVM(vmRef, vm)
	if nbdErr != nil {
		err = nbdErr
		return
	}
	if len(nbdURIs) > 0 {
		env = append(env, core.EnvVar{
			Name:  "V2V_nbdDisks",
			Value: strings.Join(nbdURIs, ","),
		})
	}
	return
}

// nbdDiskURIsForVM returns ordered nbd:// URIs for virt-v2v when a copy appliance
// is exporting the VM's disks. Empty when CDI already transferred (!useV2vForTransfer),
// when the plan uses VDDK instead of a copy appliance, or when there is no appliance —
// conversion must not require NBD after release.
func (r *Builder) nbdDiskURIsForVM(vmRef ref.Ref, vm *model.VM) ([]string, error) {
	if r.Migration == nil || r.Migration.UID == "" {
		return nil, nil
	}
	if !settings.Settings.EnabledForPlan(r.Plan) {
		return nil, nil
	}
	useV2vForTransfer, err := r.Plan.ShouldUseV2vForTransfer(vmRef)
	if err != nil {
		return nil, err
	}
	if !useV2vForTransfer {
		return nil, nil
	}
	connections, err := r.nbdConnectionsForVM(vmRef)
	if err != nil {
		notFound := k8serr.IsNotFound(err) || k8serr.IsNotFound(liberr.Unwrap(err))
		if notFound {
			return nil, nil
		}
		return nil, err
	}
	// Shared disks are already dropped by RemoveSharedDisks when they should
	// not be migrated; do not skip Shared here or migrateSharedDisks plans
	// produce empty NBD input.
	var uris []string
	for _, disk := range vm.SortedDisksAsVmware() {
		if disk.RDM || disk.File == "" {
			continue
		}
		uri, ok := connections[disk.File]
		if !ok {
			uri, ok = connections[baseVolume(disk.File, r.Plan.IsWarm())]
		}
		if !ok {
			return nil, liberr.New("no NBD export for disk", "backing", disk.File)
		}
		uris = append(uris, uri)
	}
	if len(uris) == 0 {
		return nil, liberr.New(
			"copy appliance has exports but no migratable disks mapped for NBD input",
			"vm", vmRef.String())
	}
	return uris, nil
}

// isNonGlobalIPv6 returns true for link-local (fe80::/10) and ULA (fc00::/7) IPv6 addresses.
func isNonGlobalIPv6(ipStr string) bool {
	ip := net.ParseIP(ipStr)
	if ip == nil || ip.To4() != nil {
		return false
	}
	if ip.IsLinkLocalUnicast() {
		return true
	}
	if ipv6 := ip.To16(); ipv6 != nil && ipv6[0]&0xfe == 0xfc {
		return true
	}
	return false
}

func isDefaultRoute(network string) bool {
	return network == "0.0.0.0" || network == "0.0.0.0/0" || network == "::" || network == "::/0"
}

// findMatchingStacks returns IP stacks for the given device that have a valid
// default-route gateway matching the requested IP family.
func findMatchingStacks(allStacks []vsphere.GuestIpStack, device string, isIPv4 bool) []vsphere.GuestIpStack {
	var matched []vsphere.GuestIpStack
	for _, stack := range allStacks {
		if stack.Device != device {
			continue
		}
		gatewayIP := net.ParseIP(stack.Gateway)
		if gatewayIP == nil {
			continue
		}
		if isIPv4 != (gatewayIP.To4() != nil) {
			continue
		}
		if !isDefaultRoute(stack.Network) {
			continue
		}
		matched = append(matched, stack)
	}
	return matched
}

// selectIPv6Gateway prefers a global gateway; falls back to link-local for SLAAC scenarios.
func selectIPv6Gateway(stacks []vsphere.GuestIpStack, isGlobalIPv6 bool) string {
	var fallbackGW string
	for _, stack := range stacks {
		gatewayIP := net.ParseIP(stack.Gateway)
		if gatewayIP.IsLinkLocalUnicast() {
			if fallbackGW == "" {
				fallbackGW = stack.Gateway
			}
			continue
		}
		return stack.Gateway
	}
	if isGlobalIPv6 {
		return fallbackGW
	}
	return ""
}

// selectGateway picks the default-route gateway for an IP on the given device.
// Linux: skips non-global IPv6 (link-local/ULA). Windows: considers all addresses.
// IPv6 prefers global gateways, falling back to link-local (SLAAC).
func selectGateway(ip string, device string, stacks []vsphere.GuestIpStack, isWindows bool) string {
	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return ""
	}

	isIPv4 := parsedIP.To4() != nil
	isGlobalIPv6 := !isIPv4 && !isNonGlobalIPv6(ip)

	if !isWindows && !isIPv4 && !isGlobalIPv6 {
		return ""
	}

	matchedStacks := findMatchingStacks(stacks, device, isIPv4)

	if isIPv4 {
		if len(matchedStacks) > 0 {
			return matchedStacks[0].Gateway
		}
		return ""
	}

	return selectIPv6Gateway(matchedStacks, isGlobalIPv6)
}

// shouldIncludeNetwork filters link-local addresses for all OSes.
// Linux: all origins included. Windows: only manual origins are preserved.
func shouldIncludeNetwork(network vsphere.GuestNetwork, isWindows bool) bool {
	if ip := net.ParseIP(network.IP); ip != nil && ip.IsLinkLocalUnicast() {
		return false
	}
	if !isWindows {
		return true
	}
	return network.Origin == string(types.NetIpConfigInfoIpAddressOriginManual)
}

func formatNetworkConfig(network vsphere.GuestNetwork, gateway string) string {
	dnsString := strings.Join(network.DNS, ",")
	config := fmt.Sprintf("%s:ip:%s,%s,%d,%s",
		network.MAC, network.IP, gateway, network.PrefixLength, dnsString)
	return strings.TrimSuffix(config, ",")
}

func (r *Builder) mapMacStaticIps(vm *model.VM, modeByMAC map[string]string) (ipMap string, err error) {
	isWin := isWindows(vm)
	sortedNetworks := planbase.SortedIPv4First(vm.GuestNetworks, func(gn vsphere.GuestNetwork) string { return gn.IP })

	var configurations []string
	for _, guestNetwork := range sortedNetworks {
		if mode, ok := modeByMAC[guestNetwork.MAC]; ok {
			// For Windows: skip DHCP (works natively)
			// For Linux: include DHCP (needed for udev rules)
			if mode != string(api.NetworkIPModePreserve) && (mode != string(api.NetworkIPModeDHCP) || isWin) {
				continue
			}
		}

		if !shouldIncludeNetwork(guestNetwork, isWin) {
			continue
		}
		gateway := selectGateway(guestNetwork.IP, guestNetwork.Device, vm.GuestIpStacks, isWin)
		configurations = append(configurations, formatNetworkConfig(guestNetwork, gateway))
	}
	return strings.Join(configurations, "_"), nil
}

func isWindows(vm *model.VM) bool {
	return strings.Contains(vm.GuestID, WindowsPrefix) || strings.Contains(vm.GuestName, WindowsPrefix)
}

// formatHostAddress wraps IPv6 addresses in brackets for URL compatibility.
func formatHostAddress(address string) string {
	ip := net.ParseIP(address)
	if ip != nil && ip.To4() == nil {
		// IPv6 address - wrap in brackets
		return "[" + address + "]"
	}
	// IPv4 address or hostname - return as-is
	return address
}

func (r *Builder) getSourceDetails(vm *model.VM, sourceSecret *core.Secret) (libvirtURL liburl.URL, fingerprint string, err error) {
	host, err := r.host(vm.Host)
	if err != nil {
		return
	}

	var sslVerify string
	if basecontroller.GetInsecureSkipVerifyFlag(sourceSecret) {
		sslVerify = "no_verify=1"
	} else {
		// This path is created by linkCertificates in the v2v container containes either the provider cert or pod certs.
		sslVerify = "cacert=/opt/ca-bundle.crt"
	}

	if hostDef, found := r.hosts[host.ID]; found {
		// Connect through ESXi
		var hostSecret *core.Secret
		if hostSecret, err = r.hostSecret(hostDef); err != nil {
			return
		}
		libvirtURL = liburl.URL{
			Scheme:   "esx",
			Host:     formatHostAddress(hostDef.Spec.IpAddress),
			User:     liburl.User(string(hostSecret.Data["user"])),
			Path:     "",
			RawQuery: sslVerify,
		}
		if r.Source.Provider.Spec.Settings[api.SDK] == api.ESXI {
			// the SDK of ESXi doesn't return a fingerprint/thumbprint for the host
			// so we take it from the provider instead
			fingerprint = r.Source.Provider.Status.Fingerprint
		} else {
			fingerprint = host.Thumbprint
		}
	} else if r.Source.Provider.Spec.Settings[api.SDK] == api.ESXI {
		// For ESXi SDK endpoint, use the provider URL directly instead of
		// extracting management IP from inventory
		var url *liburl.URL
		if url, err = liburl.Parse(r.Source.Provider.Spec.URL); err != nil {
			err = liberr.Wrap(err)
			return
		}
		libvirtURL = liburl.URL{
			Scheme:   "esx",
			Host:     formatHostAddress(url.Hostname()),
			User:     liburl.User(string(sourceSecret.Data["user"])),
			Path:     "",
			RawQuery: sslVerify,
		}
		fingerprint = r.Source.Provider.Status.Fingerprint
	} else {
		// Connect through VCenter
		path := host.Path
		// Check parent resource
		if host.Parent.Kind == "Cluster" {
			parent := &model.Cluster{}
			if err = r.Source.Inventory.Get(parent, host.Parent.ID); err != nil {
				err = liberr.Wrap(err, "cluster", host.Parent.ID)
				return
			}
			if parent.Variant == "ComputeResource" {
				// This is a stand-alone host without a cluster. We
				// need to use path to the parent resource instead.
				path = parent.Path
			}
		}
		if path == "" {
			err = fmt.Errorf("empty vCenter inventory path for host %q (parent %q)", vm.Host, host.Parent.ID)
			return
		}
		var url *liburl.URL
		if url, err = liburl.Parse(r.Source.Provider.Spec.URL); err != nil {
			err = liberr.Wrap(err)
			return
		}
		libvirtURL = liburl.URL{
			Scheme:   "vpx",
			Host:     url.Host,
			User:     liburl.User(string(sourceSecret.Data["user"])),
			Path:     path, // E.g.: /Datacenter/Cluster/host.example.com
			RawQuery: sslVerify,
		}
		fingerprint = r.Source.Provider.Status.Fingerprint
	}

	return
}

// Build the DataVolume credential secret.
func (r *Builder) Secret(vmRef ref.Ref, in, object *core.Secret) (err error) {
	hostID, err := r.hostID(vmRef)
	if err != nil {
		return
	}
	if hostDef, found := r.hosts[hostID]; found {
		if in, err := r.hostSecret(hostDef); err == nil {
			object.Data = map[string][]byte{
				"accessKeyId": in.Data["user"],
				"secretKey":   in.Data["password"],
			}
		} else {
			return err
		}
	} else {
		object.Data = map[string][]byte{
			"accessKeyId": in.Data["user"],
			"secretKey":   in.Data["password"],
		}
	}
	if cacert, ok := util.GetCACert(in); ok {
		object.Data["cacert"] = cacert
	}
	if r.Source.Provider.CopyApplianceNbdSsl() && settings.Settings.EnabledForPlan(r.Plan) {
		return r.addNbdTLSCerts(object)
	}
	return
}

// addNbdTLSCerts copies the copy appliance's NBD TLS client certs into the
// DataVolume credential secret.
func (r *Builder) addNbdTLSCerts(object *core.Secret) error {
	name := r.Source.Provider.Status.CopyApplianceSSHPrivateSecret
	if name == "" {
		return fmt.Errorf("provider has no copyApplianceTemplate SSH private secret for NBD TLS")
	}
	copyApplianceTemplateSecret := &core.Secret{}
	if err := r.Get(context.Background(), client.ObjectKey{
		Name: name, Namespace: r.Source.Provider.Namespace,
	}, copyApplianceTemplateSecret); err != nil {
		return fmt.Errorf("failed to get copyApplianceTemplate secret %s for NBD TLS: %w", name, err)
	}
	for _, key := range []string{announce.CACert, announce.ClientCert, announce.ClientKey} {
		data, found := copyApplianceTemplateSecret.Data[key]
		if !found || len(data) == 0 {
			return fmt.Errorf("copyApplianceTemplate secret %s missing %s for NBD TLS", name, key)
		}
		object.Data[key] = data
	}
	return nil
}

// buildDatastoreMap builds a map of storage mappings keyed by source datastore ID
func (r *Builder) buildDatastoreMap() (map[string]*api.StoragePair, error) {
	dsMap := make(map[string]*api.StoragePair)
	dsMapIn := r.Map.Storage.Spec.Map

	for i := range dsMapIn {
		mapped := &dsMapIn[i]
		ref := mapped.Source
		ds := &model.Datastore{}
		err := r.Source.Inventory.Find(ds, ref)
		if err != nil {
			return nil, liberr.Wrap(err)
		}
		dsMap[ds.ID] = mapped
	}

	return dsMap, nil
}

// Check destination CDI version to see if we can use instance UUIDs instead of
// BIOS UUIDs, which can be duplicated.
func (r *Builder) canUseInstanceUUID() bool {
	cdiList := &cdi.CDIList{}
	err := r.Destination.List(context.TODO(), cdiList)
	if err != nil {
		r.Log.Error(err, "Failed to get destination CDI version, assuming use of BIOS UUIDs")
		return false
	}
	if len(cdiList.Items) < 1 {
		r.Log.Info("No CDI installations found on destination")
		return false
	}

	cdiCDI := cdiList.Items[0]
	cdiVersion, err := version.ParseSemantic(cdiCDI.Status.ObservedVersion)
	if err != nil {
		r.Log.Error(err, "Failed to parse destination CDI version, assuming use of BIOS UUIDs")
		return false
	}

	// Minimum CNV versions supporting instance UUIDs: 4.22.1, 4.21.9, 4.20.16
	// This can be removed when these versions fall off the support list.
	if cdiVersion.AtLeast(version.MustParse("v4.22.0")) &&
		cdiVersion.LessThan(version.MustParse("v4.22.1")) {
		return false
	} else if cdiVersion.AtLeast(version.MustParse("v4.21.0")) &&
		cdiVersion.LessThan(version.MustParse("v4.21.9")) {
		return false
	} else if cdiVersion.AtLeast(version.MustParse("v4.0.0")) &&
		cdiVersion.LessThan(version.MustParse("v4.20.16")) {
		return false // Cover all real OpenShift versions below 4.20.16, but try not to touch upstream CDI versions (1.65 etc.)
	}

	return true
}

// Create DataVolume specs for the VM.
func (r *Builder) DataVolumes(vmRef ref.Ref, secret *core.Secret, _ *core.ConfigMap, dvTemplate *cdi.DataVolume, vddkConfigMap *core.ConfigMap) (dvs []cdi.DataVolume, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}
	if !r.shouldMigrateSharedDisks(vm) {
		vm.RemoveSharedDisks()
	}
	r.removeExcludedDisks(vm)

	url := r.Source.Provider.Spec.URL
	thumbprint := r.Source.Provider.Status.Fingerprint
	url, thumbprint, err = r.applyHostsConfig(vmRef, url, thumbprint)
	if err != nil {
		return
	}

	canUseInstanceUUID := r.canUseInstanceUUID()

	// Build datastore map for more efficient lookups
	dsMap, err := r.buildDatastoreMap()
	if err != nil {
		return
	}
	// For storage offload warm migrations, match this DataVolume to the
	// existing PVC via the backing file name.
	var pvcMap map[string]core.PersistentVolumeClaim
	if r.Plan.IsWarm() && r.SupportsVolumePopulators() {
		pvcs := &core.PersistentVolumeClaimList{}
		err = r.Destination.List(
			context.TODO(),
			pvcs,
			&client.ListOptions{
				Namespace: r.Plan.Spec.TargetNamespace,
				LabelSelector: labels.SelectorFromSet(map[string]string{
					"vmID":      vmRef.ID,
					"migration": string(r.Migration.UID),
				}),
			},
		)
		if err != nil {
			err = liberr.Wrap(err)
			return
		}

		pvcMap = make(map[string]core.PersistentVolumeClaim)
		for _, pvc := range pvcs.Items {
			if copyOffload, present := pvc.Annotations["copy-offload"]; present && copyOffload != "" {
				pvcMap[baseVolume(copyOffload, r.Plan.IsWarm())] = pvc
			}
		}
	}

	// Sort disks by bus, so we can match the disk index to the boot order.
	// Important: need to match order in mapDisks method
	disks := vm.SortedDisksAsVmware()

	var nbdConnections map[string]string
	if settings.Settings.EnabledForPlan(r.Plan) {
		// Copy-appliance itineraries create the appliance before DataVolumes so
		// NBD URIs are present at DV creation (no direct-VDDK interim window).
		nbdConnections, err = r.nbdConnectionsForVM(vmRef)
		if err != nil {
			return
		}
	}

	for diskIndex, disk := range disks {
		mapped, found := dsMap[disk.Datastore.ID]
		if !found {
			continue
		}

		// Shift disks are handled by NetAppShiftPVCs (PVCs, not DVs).
		if isShift, sErr := mapped.Destination.IsNetAppShiftStorageClass(r.Destination.Client); sErr != nil {
			err = sErr
			return
		} else if isShift {
			continue
		}

		storageClass := mapped.Destination.StorageClass
		var dvSource cdi.DataVolumeSource
		useV2vForTransfer, vErr := r.Plan.ShouldUseV2vForTransfer(vmRef)
		if vErr != nil {
			err = vErr
			return
		}
		if useV2vForTransfer {
			// Let virt-v2v do the copying
			dvSource = cdi.DataVolumeSource{
				Blank: &cdi.DataVolumeBlankImage{},
			}
		} else {
			vddkImage := settings.GetStreamingImage(r.Source.Provider.Spec.Settings, r.Plan)
			uuid := vm.UUID
			if canUseInstanceUUID && vm.InstanceUUID != "" {
				uuid = vm.InstanceUUID
			}

			// Let CDI do the copying
			dvSource = cdi.DataVolumeSource{
				VDDK: &cdi.DataVolumeSourceVDDK{
					BackingFile:  baseVolume(disk.File, r.Plan.IsWarm()),
					UUID:         uuid,
					URL:          url,
					SecretRef:    secret.Name,
					Thumbprint:   thumbprint,
					InitImageURL: vddkImage,
				},
			}
		}
		alignedCapacity := utils.RoundUp(disk.Capacity, utils.DefaultAlignBlockSize)
		dvSpec := cdi.DataVolumeSpec{
			Source: &dvSource,
			Storage: &cdi.StorageSpec{
				Resources: core.VolumeResourceRequirements{
					Requests: core.ResourceList{
						core.ResourceStorage: *resource.NewQuantity(alignedCapacity, resource.BinarySI),
					},
				},
				StorageClassName: &storageClass,
			},
		}
		// set the access mode and volume mode if they were specified in the storage map.
		// otherwise, let the storage profile decide the default values.
		if mapped.Destination.AccessMode != "" {
			dvSpec.Storage.AccessModes = []core.PersistentVolumeAccessMode{mapped.Destination.AccessMode}
		}
		if mapped.Destination.VolumeMode != "" {
			dvSpec.Storage.VolumeMode = &mapped.Destination.VolumeMode
		}

		dv := dvTemplate.DeepCopy()
		dv.Spec = dvSpec
		if dv.Annotations == nil {
			dv.Annotations = make(map[string]string)
		}
		dv.Annotations[planbase.AnnDiskSource] = baseVolume(disk.File, r.Plan.IsWarm())
		if disk.Shared {
			dv.Labels[Shareable] = "true"
		}

		// Preserve the disk index as an annotation on the created DataVolume.
		// Note: this annotation will be used to match the PVC to the VM disks by
		//       matching the disk and PVC index.
		dv.Annotations[planbase.AnnDiskIndex] = fmt.Sprintf("%d", diskIndex)

		if pvcMap != nil && dvSource.VDDK != nil {
			// In a warm migration with storage offload, the PVC has already been created with
			// the name template. Copy the result to the DataVolume so it can adopt the PVC.
			if pvc, present := pvcMap[dvSource.VDDK.BackingFile]; present {
				dv.Name = pvc.Name
			}
		} else {
			if err = r.setPVCNameFromTemplate(&dv.ObjectMeta, vm, diskIndex, disk); err != nil {
				return
			}
		}

		if !useV2vForTransfer && vddkConfigMap != nil {
			dv.Annotations[planbase.AnnVddkExtraArgs] = vddkConfigMap.Name
		}
		if nbdConnections != nil && !useV2vForTransfer {
			backing := baseVolume(disk.File, r.Plan.IsWarm())
			uri, present := nbdConnections[backing]
			if !present {
				err = liberr.New("no NBD export for disk", "backing", backing)
				return
			}
			dv.Annotations[planbase.AnnVddkNbdConnection] = uri
			if r.Source.Provider.CopyApplianceNbdSsl() && secret != nil {
				dv.Annotations[planbase.AnnVddkNbdTlsSecret] = secret.Name
			}
		}
		dvs = append(dvs, *dv)
	}

	return
}

func (r *Builder) nbdConnectionsForVM(vmRef ref.Ref) (map[string]string, error) {
	provider := r.Source.Provider
	ensure := appliancectrl.Ensurer{Client: r.Client, Log: r.Log}
	appliance, err := ensure.Find(context.TODO(),
		provider.Namespace,
		ensure.Labeler.ApplianceLabels(provider, r.Migration.UID, vmRef.ID),
		true)
	if err != nil {
		return nil, err
	}
	if appliance == nil {
		return nil, liberr.New("copy appliance is gone", "vm", vmRef.ID)
	}
	return appliancectrl.ExportNbdConnections(appliance, provider.CopyApplianceNbdSsl())
}

func (r *Builder) applyHostsConfig(vmRef ref.Ref, url, thumbprint string) (string, string, error) {
	hostID, err := r.hostID(vmRef)
	if err != nil {
		return "", "", liberr.Wrap(err)
	}
	if hostDef, found := r.hosts[hostID]; found {
		hostURL := liburl.URL{
			Scheme: "https",
			Host:   formatHostAddress(hostDef.Spec.IpAddress),
			Path:   vim25.Path,
		}
		url = hostURL.String()
		h, nErr := r.host(hostID)
		if nErr != nil {
			err = nErr
			return "", "", liberr.Wrap(err)
		}
		thumbprint = h.Thumbprint
	}

	return url, thumbprint, nil
}

// Create the destination Kubevirt VM.
func (r *Builder) VirtualMachine(vmRef ref.Ref, object *cnv.VirtualMachineSpec, persistentVolumeClaims []*core.PersistentVolumeClaim, usesInstanceType bool, sortVolumesByLibvirt bool) (err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}

	if vm.IsTemplate {
		err = liberr.New(
			fmt.Sprintf(
				"VM %s is a template",
				vmRef.String()))
		return
	}
	if types.VirtualMachineConnectionState(vm.ConnectionState) != types.VirtualMachineConnectionStateConnected {
		err = liberr.New(
			fmt.Sprintf(
				"VM %s is not connected",
				vmRef.String()))
		return
	}
	if r.Plan.IsWarm() && !vm.ChangeTrackingEnabled {
		err = liberr.New(
			fmt.Sprintf(
				"Changed Block Tracking (CBT) is disabled for VM %s",
				vmRef.String()))
		return
	}
	r.removeExcludedDisks(vm)
	if !r.shouldMigrateSharedDisks(vm) {
		sharedPVCs, missingDiskPVCs, err := findSharedPVCs(r.Destination.Client, vm, r.Plan.Spec.TargetNamespace, string(r.Plan.UID))
		if err != nil {
			return liberr.Wrap(err)
		}
		for _, disk := range missingDiskPVCs {
			// This is one of the last steps of migration we should not fail as users can migrate the disk later and reattach it manually.
			r.Log.Error(err, "Failed to find shared PVCs", "vm", vmRef.String(), "disk", disk.File)
			vm.RemoveDisk(disk)
		}
		if sharedPVCs != nil {
			persistentVolumeClaims = append(persistentVolumeClaims, sharedPVCs...)
		}
	}

	host, err := r.host(vm.Host)
	if err != nil {
		return
	}
	if object.Template == nil {
		object.Template = &cnv.VirtualMachineInstanceTemplateSpec{}
	}
	err = r.mapDisks(vm, vmRef, persistentVolumeClaims, object, sortVolumesByLibvirt)
	if err != nil {
		return
	}
	r.mapFirmware(vm, object)
	if !usesInstanceType {
		r.mapCPU(vmRef, vm, object)
		r.mapMemory(vm, object)
	}
	r.mapClock(host, object)
	r.mapInput(object)
	r.mapTpm(vm, object)
	err = r.mapNetworks(vm, object)
	if err != nil {
		return
	}

	return
}

func isIPv4(address string) bool {
	ip := net.ParseIP(address)
	return ip != nil && ip.To4() != nil
}

func (r *Builder) findInterfaceIps(vm *model.VM, nic vsphere.NIC) []string {
	var interfaceIps []string
	for _, net := range vm.GuestNetworks {
		if net.DeviceConfigId == nic.DeviceKey {
			if isIPv4(net.IP) {
				interfaceIps = append(interfaceIps, net.IP)
			}
		}
	}
	return interfaceIps
}

func (r *Builder) mapNetworks(vm *model.VM, object *cnv.VirtualMachineSpec) (err error) {
	var kNetworks []cnv.Network
	var kInterfaces []cnv.Interface
	staticIpInterfaces := make(map[string][]string)

	numNetworks := 0
	hasUDN := r.Plan.DestinationHasUdnNetwork(r.Destination)
	pool := planbase.NewNADPool()
	nicKeys, pairsBySource, err := r.buildNICResolver(vm.NICs)
	if err != nil {
		return
	}

	for i, nic := range vm.NICs {
		pair, allocated := planbase.AllocateNetwork(pool, pairsBySource[nicKeys[i]])
		var mapped *api.NetworkPair
		if allocated {
			mapped = &pair
		}

		// Skip if no valid mapping found or the destination type is Ignored
		if mapped == nil || mapped.Destination.Type == Ignored {
			continue
		}

		networkName := fmt.Sprintf("net-%v", numNetworks)

		// Generate network name using template if configured
		if templatedName, templateErr := r.setNetworkNameFromTemplate(vm, mapped, numNetworks); templateErr != nil {
			r.Log.Info("Failed to generate network name using template, using default", "error", templateErr)
		} else if templatedName != "" {
			networkName = templatedName
		}
		numNetworks++
		kNetwork := cnv.Network{Name: networkName}
		interfaceModel := Virtio
		if useCompatibilityModeBus(r.Plan) {
			interfaceModel = E1000e
		}
		kInterface := cnv.Interface{
			Name:  networkName,
			Model: interfaceModel,
		}

		if !r.Plan.Spec.SkipNicMacAddress && (!hasUDN || settings.Settings.UdnSupportsMac) {
			kInterface.MacAddress = nic.MAC
		}

		if nic.PciAddress != "" && !r.Plan.Spec.SkipNicPciAddress {
			kInterface.PciAddress = nic.PciAddress
		}

		if !nic.StartConnected {
			kInterface.State = cnv.InterfaceStateLinkDown
		}

		switch mapped.Destination.Type {
		case Pod:
			kNetwork.Pod = &cnv.PodNetwork{}
			if hasUDN {
				kInterface.Binding = &cnv.PluginBinding{
					Name: planbase.UdnL2bridge,
				}
				if r.Plan.Spec.PreserveStaticIPs {
					ips := r.findInterfaceIps(vm, nic)
					if len(ips) > 0 {
						staticIpInterfaces[networkName] = ips
					}
				}
			} else {
				kInterface.Masquerade = &cnv.InterfaceMasquerade{}
			}
		case Multus:
			networkName := planbase.QualifiedMultusNetworkName(mapped.Destination.Namespace, mapped.Destination.Name, r.Plan.Spec.TargetNamespace)
			kNetwork.Multus = &cnv.MultusNetwork{
				NetworkName: networkName,
			}
			kInterface.Bridge = &cnv.InterfaceBridge{}
		}

		kNetworks = append(kNetworks, kNetwork)
		kInterfaces = append(kInterfaces, kInterface)
	}

	object.Template.Spec.Networks = kNetworks
	object.Template.Spec.Domain.Devices.Interfaces = kInterfaces

	if settings.Settings.StaticUdnIpAddresses && hasUDN && r.Plan.Spec.PreserveStaticIPs && len(staticIpInterfaces) > 0 {
		var staticIpInterfacesAnnotation []byte
		staticIpInterfacesAnnotation, err = json.Marshal(staticIpInterfaces)
		if err != nil {
			return err
		}
		if object.Template.ObjectMeta.Annotations == nil {
			object.Template.ObjectMeta.Annotations = make(map[string]string)
		}
		object.Template.ObjectMeta.Annotations[planbase.AnnStaticUdnIp] = string(staticIpInterfacesAnnotation)
	}
	return
}

func (r *Builder) buildNICResolver(nics []vsphere.NIC) ([]string, map[string][]api.NetworkPair, error) {
	pairsBySource := map[string][]api.NetworkPair{}
	if r.Map.Network != nil {
		for _, pair := range r.Map.Network.Spec.Map {
			network := &model.Network{}
			if err := r.Source.Inventory.Find(network, pair.Source.Ref); err != nil {
				return nil, nil, liberr.Wrap(err, "buildNICResolver, source", pair.Source.String())
			}
			if network.Variant == vsphere.NetDvPortGroup || network.Variant == vsphere.OpaqueNetwork {
				pairsBySource[network.Key] = append(pairsBySource[network.Key], pair)
			}
			pairsBySource[network.ID] = append(pairsBySource[network.ID], pair)
		}
	}
	nicKeys := make([]string, len(nics))
	for i, nic := range nics {
		nicKeys[i] = nic.Network.ID
	}
	return nicKeys, pairsBySource, nil
}

func (r *Builder) mapInput(object *cnv.VirtualMachineSpec) {
	bus := cnv.InputBusVirtio
	if useCompatibilityModeBus(r.Plan) {
		bus = cnv.InputBusUSB
	}
	tablet := cnv.Input{
		Type: Tablet,
		Name: Tablet,
		Bus:  bus,
	}
	object.Template.Spec.Domain.Devices.Inputs = []cnv.Input{tablet}
}

func (r *Builder) mapClock(host *model.Host, object *cnv.VirtualMachineSpec) {
	if host.Timezone != "" {
		if object.Template.Spec.Domain.Clock == nil {
			object.Template.Spec.Domain.Clock = &cnv.Clock{}
		}
		tz := cnv.ClockOffsetTimezone(host.Timezone)
		object.Template.Spec.Domain.Clock.Timezone = &tz
	}
}

func (r *Builder) mapMemory(vm *model.VM, object *cnv.VirtualMachineSpec) {
	memoryBytes := int64(vm.MemoryMB) * 1024 * 1024
	reservation := resource.NewQuantity(memoryBytes, resource.BinarySI)
	object.Template.Spec.Domain.Memory = &cnv.Memory{Guest: reservation}
}

func (r *Builder) mapCPU(vmRef ref.Ref, vm *model.VM, object *cnv.VirtualMachineSpec) {
	object.Template.Spec.Domain.CPU = &cnv.CPU{
		Sockets: uint32(vm.CpuCount / vm.CoresPerSocket),
		Cores:   uint32(vm.CoresPerSocket),
	}
	if enableNestedVirt := r.NestedVirtualizationSetting(vmRef, vm.NestedHVEnabled); enableNestedVirt != nil {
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

func (r *Builder) getSystemSerial(vm *model.VM) string {
	// On deployments where VMware serial number formtting is enabled,
	if settings.Settings.VmwareSystemSerialNumber {
		// we use the UUID to generate a VMware serial number.
		return UUIDToVMwareSerial(vm.UUID)
	}

	// Default to using .config.uuid as the system serial number
	return vm.UUID
}

func (r *Builder) mapFirmware(vm *model.VM, object *cnv.VirtualMachineSpec) {
	firmware := &cnv.Firmware{
		Serial: r.getSystemSerial(vm),
	}
	switch vm.Firmware {
	case Efi:
		firmware.Bootloader = &cnv.Bootloader{
			EFI: &cnv.EFI{
				SecureBoot: &vm.SecureBoot,
			},
		}
		if vm.SecureBoot {
			object.Template.Spec.Domain.Features = &cnv.Features{
				SMM: &cnv.FeatureState{
					Enabled: &vm.SecureBoot,
				},
			}
		}
	default:
		firmware.Bootloader = &cnv.Bootloader{BIOS: &cnv.BIOS{}}
	}
	object.Template.Spec.Domain.Firmware = firmware
}

func (r *Builder) mapDisks(vm *model.VM, vmRef ref.Ref, persistentVolumeClaims []*core.PersistentVolumeClaim, object *cnv.VirtualMachineSpec, sortByLibvirt bool) error {
	var kVolumes []cnv.Volume
	var kDisks []cnv.Disk
	var disks []vsphere.Disk

	if sortByLibvirt {
		disks = vm.SortedDisksAsLibvirt()
	} else {
		disks = vm.SortedDisksAsVmware()
	}
	pvcMap := make(map[string]*core.PersistentVolumeClaim)
	for i := range persistentVolumeClaims {
		pvc := persistentVolumeClaims[i]
		// the PVC BackingFile value has already been trimmed.
		if source, ok := pvc.Annotations[planbase.AnnDiskSource]; ok {
			pvcMap[trimBackingFileName(source)] = pvc
		} else {
			pvcMap[trimBackingFileName(pvc.Annotations[planbase.AnnImportBackingFile])] = pvc
		}
	}

	var bootDisk int
	for _, vmConf := range r.Plan.Spec.VMs {
		if vmConf.ID == vmRef.ID {
			if vmConf.RootDisk != "" {
				bootDisk = utils.GetBootDiskNumber(vmConf.RootDisk)
			} else if vmStatus := r.getPlanVMStatus(vm); vmStatus != nil &&
				vmStatus.DetectedBootDisk != nil && *vmStatus.DetectedBootDisk >= 0 {
				bootDisk = *vmStatus.DetectedBootDisk
			}
			break
		}
	}

	for i, disk := range disks {
		// If the user creates in middle of migration snapshot the disk file name gets the snapshot suffix.
		// This is updated in the inventory as it's the current disk state, but all PVCs and DVs were created with
		// the original name. The trim will remove the suffix from the disk name showing the original name.
		pvc := pvcMap[trimBackingFileName(disk.File)]
		if pvc == nil {
			r.Log.Info("No matching PVC found for disk", "diskFile", disk.File, "trimmedFile", trimBackingFileName(disk.File))
			return fmt.Errorf("failed to find persistent volume for disk %s", disk.File)
		}
		volumeName := fmt.Sprintf("vol-%v", i)

		// Generate volume name using template if configured
		if templatedName, templateErr := r.setVolumeNameFromTemplate(vm, pvc.Name, i); templateErr != nil {
			// Failed to generate volume name using template
			r.Log.Info("Failed to generate volume name using template, using default name", "error", templateErr)
		} else if templatedName != "" {
			volumeName = templatedName
		}

		// Check if the generated name is longer than 63 characters
		if len(volumeName) > 63 {
			// If the generated name is longer than 63 characters, trancate it
			newVolumeName := volumeName[:63]
			r.Log.Info("Generated volume name is longer than 63 characters, truncating", "volumeName", volumeName, "newVolumeName", newVolumeName)

			volumeName = newVolumeName
		}

		volume := cnv.Volume{
			Name: volumeName,
			VolumeSource: cnv.VolumeSource{
				PersistentVolumeClaim: &cnv.PersistentVolumeClaimVolumeSource{
					PersistentVolumeClaimVolumeSource: core.PersistentVolumeClaimVolumeSource{
						ClaimName: pvc.Name,
					},
				},
			},
		}
		bus := cnv.DiskBusVirtio
		if useCompatibilityModeBus(r.Plan) {
			bus = cnv.DiskBusSATA
		}
		diskDevice := cnv.DiskDevice{
			Disk: &cnv.DiskTarget{Bus: bus},
		}
		if disk.RDM && r.shouldRDMAsLun(vm) {
			lun := &cnv.LunTarget{
				Bus: cnv.DiskBusSCSI,
			}
			if disk.Shared && r.shouldSCSIReservation(vm) {
				lun.Reservation = true
			}
			diskDevice = cnv.DiskDevice{LUN: lun}
		}
		kubevirtDisk := cnv.Disk{
			Name:       volumeName,
			DiskDevice: diskDevice,
		}
		if disk.Shared {
			kubevirtDisk.Shareable = ptr.To(true)
			kubevirtDisk.Cache = cnv.CacheNone
			if disk.RDM && r.shouldRDMAsLun(vm) {
				kubevirtDisk.ErrorPolicy = ptr.To(cnv.DiskErrorPolicyReport)
			}
		}
		kubevirtDisk.Serial = planbase.DiskSerial(disk.Serial, vm.ID, int(disk.Key))
		kVolumes = append(kVolumes, volume)
		kDisks = append(kDisks, kubevirtDisk)
	}
	if len(kDisks) == 0 {
		r.Log.Info("No disks were successfully mapped", "vm", vm.Name, "vmID", vmRef.ID)
		for _, d := range disks {
			r.Log.Info("Unmapped disk", "diskFile", d.File)
		}
		for key, pvc := range pvcMap {
			r.Log.Info("Available PVC mapping", "diskKey", key, "pvcName", pvc.Name)
		}
		return fmt.Errorf("no disks were successfully mapped for VM %s", vm.Name)
	} else if bootDisk < len(kDisks) {
		// For multiboot VMs, if the selected boot device is the current disk,
		// set it as the first in the boot order.
		kDisks[bootDisk].BootOrder = ptr.To(uint(1))
	} else {
		r.Log.Info("Boot disk index out of range", "bootDisk", bootDisk, "diskCount", len(kDisks), "vm", vm.Name)
	}

	object.Template.Spec.Volumes = kVolumes
	object.Template.Spec.Domain.Devices.Disks = kDisks
	return nil
}

func (r *Builder) mapTpm(vm *model.VM, object *cnv.VirtualMachineSpec) {
	if vm.TpmEnabled {
		// If the VM has vTPM enabled, we need to set Persistent in the VM spec.
		object.Template.Spec.Domain.Devices.TPM = &cnv.TPMDevice{Persistent: ptr.To(true)}
	} else {
		// Force disable the vTPM
		// MTV-2014 - win 2022 fails to boot with vTPM enabled
		object.Template.Spec.Domain.Devices.TPM = &cnv.TPMDevice{Enabled: ptr.To(false)}
	}
}

// Build tasks.
func (r *Builder) Tasks(vmRef ref.Ref) (list []*plan.Task, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}
	if !r.shouldMigrateSharedDisks(vm) {
		vm.RemoveSharedDisks()
	}
	r.removeExcludedDisks(vm)
	for _, disk := range vm.Disks {
		mB := utils.RoundUp(disk.Capacity, 0x100000) / 0x100000
		list = append(
			list,
			&plan.Task{
				Name: baseVolume(disk.File, r.Plan.IsWarm()),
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

func (r *Builder) ConfigMaps(vmRef ref.Ref) (list []core.ConfigMap, err error) {
	return nil, nil
}

func (r *Builder) Secrets(vmRef ref.Ref) (list []core.Secret, err error) {
	return nil, nil
}

// PreferenceName returns the preference mapped to the guest OS detected by
// the virt-v2v inspection. When the conversion did not run (skipGuestConversion)
// or the inspection produced no OS, the inventory guest ID is used instead:
// both are vSphere guest IDs and share the OS map ConfigMap key space, so the
// VM still gets a preference (MTV-8046).
func (r *Builder) PreferenceName(vmRef ref.Ref, configMap *core.ConfigMap) (name string, err error) {
	os := r.detectedOperatingSystem(vmRef)
	if os == "" {
		// The conversion did not run (skipGuestConversion); the inventory guest
		// ID shares the OS map ConfigMap key space.
		var vm *model.VM
		if vm, err = r.sourceVM(vmRef); err != nil {
			return
		}
		if vm != nil {
			os = vm.GuestID
		}
	}
	if os != "" {
		name = configMap.Data[os]
	}
	return
}

// detectedOperatingSystem returns the guest OS ID detected by the virt-v2v
// inspection of the converted disk, or an empty string when it is not known.
func (r *Builder) detectedOperatingSystem(vmRef ref.Ref) string {
	if r.Migration == nil {
		return ""
	}
	for _, vmConf := range r.Migration.Status.VMs {
		if vmConf != nil && vmConf.ID == vmRef.ID {
			return vmConf.OperatingSystem
		}
	}
	return ""
}

// sourceVM returns the VM from the source inventory.
func (r *Builder) sourceVM(vmRef ref.Ref) (*model.VM, error) {
	if r.Source.Inventory == nil {
		return nil, nil //nolint:nilnil // nil VM means the inventory is not configured
	}
	vm := &model.VM{}
	if err := r.Source.Inventory.Find(vm, vmRef); err != nil {
		return nil, liberr.Wrap(err, "vm", vmRef.String())
	}
	return vm, nil
}

// FallbackPreferenceName implements base.PreferenceFallback. It returns the
// generic cluster preference for the guest OS family so a migrated VM still
// references a VirtualMachinePreference when the specific preference was not
// detected or is absent from the destination cluster (MTV-8046). The family is
// derived from the inspected OS when available: the inventory guest identity
// can disagree with what is actually on the converted disk.
func (r *Builder) FallbackPreferenceName(vmRef ref.Ref) (string, error) {
	os := r.detectedOperatingSystem(vmRef)
	if os == "" {
		vm, err := r.sourceVM(vmRef)
		if err != nil || vm == nil {
			return "", err
		}
		if os = vm.GuestID; os == "" {
			os = vm.GuestName
		}
	}
	switch guestOSFamily(os) {
	case familyWindows:
		return WindowsPreference, nil
	case familyLinux:
		return LinuxPreference, nil
	}
	return "", nil
}

// Guest OS families.
const (
	familyWindows = "windows"
	familyLinux   = "linux"
)

// guestOSFamily identifies the OS family from a vSphere guest ID or guest name.
// Only positive matches are classified; anything else is an unknown family.
func guestOSFamily(os string) string {
	os = strings.ToLower(strings.TrimSpace(os))
	if os == "" {
		return ""
	}
	if strings.HasPrefix(os, WindowsPrefix) || strings.Contains(os, "windows") {
		return familyWindows
	}
	for _, marker := range []string{
		"linux", "rhel", "centos", "fedora", "ubuntu", "debian", "sles", "opensuse", "oracle", "rocky", "alma",
	} {
		if strings.Contains(os, marker) {
			return familyLinux
		}
	}
	return ""
}

func (r *Builder) TemplateLabels(vmRef ref.Ref) (labels map[string]string, err error) {
	os := r.detectedOperatingSystem(vmRef)

	switch {
	case osMap[os] != "":
		os = osMap[os]
	case strings.Contains(strings.ToLower(os), "linux") || strings.Contains(strings.ToLower(os), "rhel"):
		os = DefaultLinux
	case strings.Contains(os, WindowsPrefix):
		os = DefaultWindows
	default:
		os = Unknown
	}

	labels = make(map[string]string)
	labels[fmt.Sprintf(TemplateOSLabel, os)] = "true"
	labels[TemplateWorkloadLabel] = "true"
	labels[TemplateFlavorLabel] = "true"

	return
}

// Return a stable identifier for a VDDK DataVolume.
func (r *Builder) ResolveDataVolumeIdentifier(dv *cdi.DataVolume) string {
	return baseVolume(dv.Annotations[planbase.AnnDiskSource], r.Plan.IsWarm())
}

// Return a stable identifier for a PersistentDataVolume.
func (r *Builder) ResolvePersistentVolumeClaimIdentifier(pvc *core.PersistentVolumeClaim) string {
	if source, ok := pvc.Annotations[planbase.AnnDiskSource]; ok {
		return baseVolume(source, r.Plan.IsWarm())
	}
	return baseVolume(pvc.Annotations[planbase.AnnImportBackingFile], r.Plan.IsWarm())
}

// Load
func (r *Builder) Load() (err error) {
	err = r.loadHosts()
	if err != nil {
		return
	}

	return
}

// Load host CRs.
func (r *Builder) loadHosts() (err error) {
	list := &api.HostList{}
	err = r.List(
		context.TODO(),
		list,
		&client.ListOptions{
			Namespace: r.Source.Provider.Namespace,
		},
	)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	hostMap := map[string]*api.Host{}
	for i := range list.Items {
		host := &list.Items[i]
		ref := host.Spec.Ref
		if !libref.Equals(&host.Spec.Provider, &r.Plan.Spec.Provider.Source) {
			continue
		}

		if !host.Status.HasCondition(libcnd.Ready) {
			continue
		}
		m := &model.Host{}
		pErr := r.Source.Inventory.Find(m, ref)
		if pErr != nil {
			if errors.As(pErr, &web.NotFoundError{}) {
				continue
			} else {
				err = pErr
				return
			}
		}
		// Ready can be stale (a cached status), so the binding is
		// re-verified against the current state before staging credentials.
		secret := &core.Secret{}
		if r.Get(
			context.TODO(),
			client.ObjectKey{
				Namespace: host.Spec.Secret.Namespace,
				Name:      host.Spec.Secret.Name,
			},
			secret) != nil {
			continue
		}
		if model.CheckHostBinding(host, r.Source.Provider, secret, m) != nil {
			continue
		}
		ref.ID = m.ID
		ref.Name = m.Name
		hostMap[ref.ID] = host
	}

	r.hosts = hostMap

	return
}

// Find host ID for VM.
func (r *Builder) hostID(vmRef ref.Ref) (hostID string, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}

	hostID = vm.Host

	return
}

// esxiCloneMethod returns the copy-offload clone method configured on the
// source provider, defaulting to the VIB method when unset.
func (r *Builder) esxiCloneMethod() string {
	if method, ok := r.Source.Provider.Spec.Settings[api.ESXiCloneMethod]; ok && method != "" {
		return method
	}
	return api.ESXiCloneMethodVIB
}

// HostCredentialsError reports that the api clone method was selected but the
// credentials of the ESXi host performing the copy could not be resolved.
type HostCredentialsError struct {
	HostID string
	Reason string
}

func (e *HostCredentialsError) Error() string {
	return fmt.Sprintf(
		"esxiCloneMethod is %q, which requires credentials for the ESXi host performing the copy, but %s",
		api.ESXiCloneMethodAPI, e.Reason)
}

// resolveHostCredentials looks up the Host CR for hostID and returns the SDK
// address and credentials the api clone method logs in with.
func (r *Builder) resolveHostCredentials(hostID string) (address string, user, password []byte, err error) {
	if hostID == "" {
		err = &HostCredentialsError{Reason: "the ESXi host for this disk could not be determined"}
		return
	}
	hostDef, found := r.hosts[hostID]
	if !found {
		err = &HostCredentialsError{
			HostID: hostID,
			Reason: fmt.Sprintf(
				"no Ready Host CR for ESXi host %q exists in namespace %q. Create a Host CR for that host with spec.ipAddress and a secret holding 'user' and 'password'",
				hostID, r.Source.Provider.Namespace),
		}
		return
	}
	if hostDef.Spec.IpAddress == "" {
		err = &HostCredentialsError{
			HostID: hostID,
			Reason: fmt.Sprintf("Host CR %q for ESXi host %q has an empty spec.ipAddress", hostDef.Name, hostID),
		}
		return
	}

	hostSecret, sErr := r.hostSecret(hostDef)
	if sErr != nil {
		err = &HostCredentialsError{
			HostID: hostID,
			Reason: fmt.Sprintf("secret %q referenced by Host CR %q could not be read: %s",
				hostDef.Spec.Secret.Name, hostDef.Name, sErr),
		}
		return
	}
	// Re-verify the binding at staging time; the address was verified at
	// load time, so only the generation, secret namespace and provider key
	// are re-checked here (nil inventory host).
	if bErr := model.CheckHostBinding(hostDef, r.Source.Provider, hostSecret, nil); bErr != nil {
		err = &HostCredentialsError{HostID: hostID, Reason: bErr.Error()}
		return
	}
	user, password = hostSecret.Data["user"], hostSecret.Data["password"]
	if len(user) == 0 || len(password) == 0 {
		err = &HostCredentialsError{
			HostID: hostID,
			Reason: fmt.Sprintf("secret %q referenced by Host CR %q is missing 'user' or 'password'",
				hostDef.Spec.Secret.Name, hostDef.Name),
		}
		return
	}

	address = hostDef.Spec.IpAddress
	return
}

// addHostCredentialsToSecret injects the ESXi host SDK credentials the api
// clone method needs into the per-disk populator secret.
func (r *Builder) addHostCredentialsToSecret(secret *core.Secret, hostID string) error {
	address, user, password, err := r.resolveHostCredentials(hostID)
	if err != nil {
		return err
	}
	secret.Data["ESXI_HOST_ADDRESS"] = []byte(address)
	secret.Data["ESXI_HOST_USERNAME"] = user
	secret.Data["ESXI_HOST_PASSWORD"] = password
	hostSecret, err := r.hostSecret(r.hosts[hostID])
	if err != nil {
		return err
	}
	secret.Data["ESXI_HOST_INSECURE_SKIP_VERIFY"] = []byte(strconv.FormatBool(basecontroller.GetInsecureSkipVerifyFlag(hostSecret)))
	if caCert, found := util.GetCACert(hostSecret); found {
		secret.Data["ESXI_HOST_CA_CERT"] = caCert
	}
	return nil
}

// Find host CR secret. The returned secret carries the credentials a host
// connection would use: the host secret's own values. Only the source
// provider secret of an ESXi endpoint provider (sdkEndpoint=esxi) can
// supply missing keys; for vCenter providers the provider secret
// authenticates to vCenter, not to ESXi, so the host secret alone is used.
// The stored secret is left unchanged.
func (r *Builder) hostSecret(host *api.Host) (secret *core.Secret, err error) {
	ref := host.Spec.Secret
	secret = &core.Secret{}
	err = r.Get(
		context.TODO(),
		client.ObjectKey{
			Namespace: ref.Namespace,
			Name:      ref.Name,
		},
		secret)
	if err != nil {
		return nil, liberr.Wrap(err)
	}
	if r.Source.Provider.Spec.Settings[api.SDK] == api.ESXI {
		secret = util.SecretWithFallback(secret, r.Source.Secret, "user", "password", "insecureSkipVerify")
	}
	return secret, nil
}

// Find host in the inventory.
func (r *Builder) host(hostID string) (host *model.Host, err error) {
	host = &model.Host{}
	err = r.Source.Inventory.Get(host, hostID)
	if err != nil {
		err = liberr.Wrap(err, "host", hostID)
	}

	return
}

// Build LUN PVs.
func (r *Builder) LunPersistentVolumes(vmRef ref.Ref) (pvs []core.PersistentVolume, err error) {
	// do nothing
	return
}

// Build LUN PVCs.
func (r *Builder) LunPersistentVolumeClaims(vmRef ref.Ref) (pvcs []core.PersistentVolumeClaim, err error) {
	// do nothing
	return
}

// FIXME rgolan - the behaviour needs to be per disk hense this method is flawed. Needs a bigger change.
// For now this method returns true, if there's a mapping (backend by copy-offload-mapping ConfigMap, that
// maps StoragetClasses to Vsphere data stores
func (r *Builder) SupportsVolumePopulators() bool {
	if !settings.Settings.CopyOffload {
		return false
	}
	if r.Map.Storage == nil {
		return false
	}
	dsMapIn := r.Map.Storage.Spec.Map
	for _, m := range dsMapIn {
		ref := m.Source
		ds := &model.Datastore{}
		err := r.Source.Inventory.Find(ds, ref)
		if err != nil {
			klog.Errorf("failed to get datastore to detect volume populators support: %s", err)
			return false
		}

		if m.OffloadPlugin != nil && (m.OffloadPlugin.VSphereXcopyPluginConfig != nil ||
			m.OffloadPlugin.VSphereNfsCopyPluginConfig != nil || m.OffloadPlugin.CsiVolumeImport != nil) {
			klog.V(2).Infof("found offload plugin on ds map %+v", dsMapIn)
			return true
		}
	}
	return false
}

// PopulatorVolumes creates PVC in case the their are needed for the disks
// in context, and according to the offload plugin configuration in the StorageMap
func (r *Builder) PopulatorVolumes(vmRef ref.Ref, annotations map[string]string, secretName string) (pvcs []*core.PersistentVolumeClaim, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}
	uuid := vm.UUID
	if r.canUseInstanceUUID() && vm.InstanceUUID != "" {
		uuid = vm.InstanceUUID
	}

	// Get a list of existing PVCs to avoid creating duplicates
	pvcLabels := map[string]string{
		"migration": string(r.Migration.UID),
		"vmID":      vmRef.ID,
	}
	pvcList := &core.PersistentVolumeClaimList{}
	err = r.Destination.List(
		context.TODO(),
		pvcList,
		&client.ListOptions{
			LabelSelector: labels.SelectorFromSet(pvcLabels),
			Namespace:     r.Plan.Spec.TargetNamespace,
		})
	if err != nil {
		err = liberr.Wrap(err)
		return
	}

	if !r.shouldMigrateSharedDisks(vm) {
		vm.RemoveSharedDisks()
	}
	r.removeExcludedDisks(vm)
	// Get sorted disks to maintain consistent indexing with other parts of the system
	sortedDisks := vm.SortedDisksAsVmware()

	dsMapIn := r.Map.Storage.Spec.Map
	naaPrefixes := loadNAAPrefixes(r.Client)
	dsNaaMap := make(map[string]string)

	rdmMapped := r.rdmStorageMappings(dsMapIn, sortedDisks, naaPrefixes)

	// Warm offload PVC markers must use the same checkpoint id CDI will see on
	// the DataVolume (transfer-client MoRef when Host CRs are present).
	warmCheckpoint := ""
	if r.Plan.IsWarm() {
		if v := r.getPlanVMStatus(vm); v != nil && v.Warm != nil && len(v.Warm.Precopies) > 0 {
			warmCheckpoint = v.Warm.Precopies[len(v.Warm.Precopies)-1].Snapshot
			if strings.TrimSpace(warmCheckpoint) != "" {
				vsphereClient := &Client{Context: r.Context}
				if err = vsphereClient.connect(); err != nil {
					return
				}
				hostsFn := func() (map[string]*api.Host, error) { return r.hosts, nil }
				warmCheckpoint, err = vsphereClient.checkpointIDForTransfer(vmRef, warmCheckpoint, hostsFn)
				vsphereClient.Close()
				if err != nil {
					return
				}
			}
		}
	}

	for i := range dsMapIn {
		mapped := &dsMapIn[i]
		sourceRef := mapped.Source
		ds := &model.Datastore{}
		fErr := r.Source.Inventory.Find(ds, sourceRef)
		if fErr != nil {
			err = fErr
			return
		}

		pvblock := core.PersistentVolumeBlock
		for diskIndex, disk := range sortedDisks {
			var effectiveMapped *api.StoragePair
			if disk.RDM && disk.DeviceName != "" {
				if entry, ok := rdmMapped[diskIndex]; ok {
					if mapped != entry {
						continue
					}
					effectiveMapped = entry
				} else if disk.Datastore.ID == ds.ID {
					effectiveMapped = mapped
					r.Log.Info("RDM disk matched by datastore fallback",
						"diskKey", disk.Key, "deviceName", disk.DeviceName,
						"datastoreID", ds.ID)
				} else {
					continue
				}
			} else if disk.Datastore.ID == ds.ID {
				effectiveMapped = mapped
			} else {
				continue
			}

			diskSource := baseVolume(disk.File, r.Plan.IsWarm())
			if r.diskHandledByCsiImport(pvcList, diskSource) {
				r.Log.Info("Skipping disk in PopulatorVolumes (already handled by CSI import)", "disk", disk.File, "key", disk.Key)
				continue
			}

			if effectiveMapped.OffloadPlugin == nil ||
				(effectiveMapped.OffloadPlugin.VSphereXcopyPluginConfig == nil &&
					effectiveMapped.OffloadPlugin.VSphereNfsCopyPluginConfig == nil) {
				continue
			}

			{
				// For RDM disks, look up the NAA from the resolved storage map entry's
				// source datastore (not the outer-loop ds) since the RDM may be on a
				// different array. Use the storage map ref directly as a synthetic
				// Datastore to ensure the correct cache key and vSphere query.
				naaDS := ds
				if disk.RDM && disk.DeviceName != "" {
					naaDS = &model.Datastore{}
					naaDS.ID = effectiveMapped.Source.ID
					naaDS.Name = effectiveMapped.Source.Name
				}
				naa := r.lookupDatastoreNAA(naaDS, dsNaaMap)
				storageClass := effectiveMapped.Destination.StorageClass
				r.Log.Info(fmt.Sprintf("getting storage mapping by storage class %q and datastore %v datastore name %s datastore", storageClass, disk.Datastore, disk.Datastore))
				vsphereInstance := r.Plan.Provider.Source.GetName()
				// The NFS plugin copies on the array alone, so it has no migration hosts
				var migrationHosts []string
				var storageVendorProduct api.StorageVendorProduct
				var storageVendorSecretRef string
				priorityClassName := ""
				nfsCopy := false
				if nfs := effectiveMapped.OffloadPlugin.VSphereNfsCopyPluginConfig; nfs != nil {
					nfsCopy = true
					storageVendorProduct = nfs.StorageVendorProduct
					storageVendorSecretRef = nfs.SecretRef
				} else {
					xcopy := effectiveMapped.OffloadPlugin.VSphereXcopyPluginConfig
					migrationHosts = xcopy.DedicatedMigrationHosts
					storageVendorProduct = xcopy.StorageVendorProduct
					storageVendorSecretRef = xcopy.SecretRef
					priorityClassName = r.Plan.Spec.OffloadPopulatorPriorityClassName
				}

				r.Log.Info(fmt.Sprintf("vsphere provider %v storage vendor product %v storage secret name %v ", vsphereInstance, storageVendorProduct, storageVendorSecretRef))

				if vsphereInstance == "" || storageVendorProduct == "" || storageVendorSecretRef == "" {
					return nil, fmt.Errorf(
						"the offload plugin configuration has missing details, cannot continue with PVC and populator resource creation")
				}

				namespace := r.Plan.Spec.TargetNamespace
				labels := map[string]string{
					"migration": string(r.Migration.UID),
					"plan":      string(r.Plan.GetUID()),
					// we need uniqness and a value which is less than 64 chars, hence using vmRef.id + disk.key
					"vmdkKey": fmt.Sprint(disk.Key),
					"vmID":    vmRef.ID,
				}
				// Only add the NAA label if it's a valid Kubernetes label value
				if errs := k8svalidation.IsValidLabelValue(naa); len(errs) == 0 {
					labels[TemplateNAALabel] = naa
				}
				if errs := k8svalidation.IsValidLabelValue(vm.Host); vm.Host != "" && len(errs) == 0 {
					labels[api.LabelSourceHost] = vm.Host
				}

				if disk.Shared {
					labels[Shareable] = "true"
				}
				r.Log.Info("target namespace for migration", "namespace", namespace)
				// The NFS plugin copies into an NFS destination export, which is a
				// Filesystem volume. Block offload (XCOPY) targets stay Block.
				volumeMode := pvblock
				if nfsCopy {
					volumeMode = core.PersistentVolumeFilesystem
				}
				pvc := core.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{
						Namespace:   namespace,
						Labels:      labels,
						Annotations: annotations,
					},
					Spec: core.PersistentVolumeClaimSpec{
						StorageClassName: &storageClass,
						VolumeMode:       &volumeMode,
						Resources: core.VolumeResourceRequirements{
							Requests: core.ResourceList{
								core.ResourceStorage: *resource.NewQuantity(disk.Capacity, resource.BinarySI),
							},
						},
						DataSourceRef: &core.TypedObjectReference{
							APIGroup: &api.SchemeGroupVersion.Group,
							Kind:     api.VSphereXcopyVolumePopulatorKind,
						},
					},
				}
				if effectiveMapped.Destination.AccessMode != "" {
					pvc.Spec.AccessModes = []core.PersistentVolumeAccessMode{effectiveMapped.Destination.AccessMode}
				} else {
					pvc.Spec.AccessModes = []core.PersistentVolumeAccessMode{core.ReadWriteMany}
				}

				if annotations == nil {
					pvc.Annotations = make(map[string]string)
				} else {
					pvc.Annotations = annotations
				}
				pvc.Annotations[planbase.AnnDiskSource] = baseVolume(disk.File, r.Plan.IsWarm())
				pvc.Annotations["copy-offload"] = baseVolume(disk.File, r.Plan.IsWarm())

				// Apply PVC template naming
				if err = r.setPVCNameFromTemplate(&pvc.ObjectMeta, vm, diskIndex, disk); err != nil {
					return
				}
				if pvc.GenerateName != "" {
					suffix := r.generatePopulatorSuffix(string(r.Migration.UID), vmRef.ID, disk.Key, disk.File, diskIndex)
					pvc.Name = strings.TrimSuffix(pvc.GenerateName, "-") + "-" + suffix
					pvc.GenerateName = ""
				}

				// populator name is the name of the populator, and we can't use generateName for the populator
				populatorName := pvc.Name
				r.Log.V(2).Info("Initial populator name from new PVC", "populatorName", populatorName, "pvcName", pvc.Name)

				// For warm migration, add annotations to jump-start the DataVolume
				v := r.getPlanVMStatus(vm)
				if v != nil && v.Warm != nil {
					url := r.Source.Provider.Spec.URL
					thumbprint := r.Source.Provider.Status.Fingerprint
					url, thumbprint, err = r.applyHostsConfig(vmRef, url, thumbprint)
					if err != nil {
						return nil, err
					}

					pvc.Annotations[planbase.AnnEndpoint] = url
					pvc.Annotations[planbase.AnnImportBackingFile] = baseVolume(disk.File, r.Plan.IsWarm())
					pvc.Annotations[planbase.AnnUUID] = uuid
					pvc.Annotations[planbase.AnnThumbprint] = thumbprint
					pvc.Annotations[planbase.AnnVddkInitImageURL] = settings.GetStreamingImage(r.Source.Provider.Spec.Settings, r.Plan)
					pvc.Annotations[planbase.AnnPodPhase] = "Succeeded"
					pvc.Annotations[planbase.AnnSource] = "vddk"

					if warmCheckpoint != "" {
						pvc.Annotations[planbase.AnnFinalCheckpoint] = "false"
						pvc.Annotations[planbase.AnnCurrentCheckpoint] = warmCheckpoint
						pvc.Annotations[planbase.AnnPreviousCheckpoint] = ""

						copied := fmt.Sprintf("%s.%s", planbase.AnnCheckpointsCopied, warmCheckpoint)
						pvc.Annotations[copied] = "xcopy-initial-offload"                // Any value should work here
						pvc.Annotations[planbase.AnnImportPod] = "xcopy-initial-offload" // Should match above
					}
				}

				// Update DataSourceRef to point to the volume populator
				pvc.Spec.DataSourceRef.Name = populatorName
				diskSecretName := fmt.Sprintf("%s-%d", secretName, diskIndex)
				pvc.Annotations[planbase.AnnSecret] = diskSecretName
				pvcs = append(pvcs, &pvc)

				migrationHost := ""
				if len(migrationHosts) > 0 {
					i := rand.Intn(len(migrationHosts))
					migrationHost = migrationHosts[i]
				}
				// The api clone method logs in to the host that runs the copy, so
				// the secret below has to carry that one host's credentials. Pin
				// the host here rather than letting the populator resolve it at
				// run time: a vMotion in between would leave the populator
				// holding credentials for a host it is not using.
				if !nfsCopy && r.esxiCloneMethod() == api.ESXiCloneMethodAPI && migrationHost == "" {
					migrationHost = vm.Host
				}
				vp := api.VSphereXcopyVolumePopulator{
					ObjectMeta: metav1.ObjectMeta{
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: "v1",
								Kind:       "PersistentVolumeClaim",
								Name:       pvc.Name,
								UID:        pvc.UID,
							},
						},
						Name:      populatorName,
						Namespace: namespace,
						Labels:    labels,
					},
					Spec: api.VSphereXcopyVolumePopulatorSpec{
						VmId:                 vmRef.ID,
						VmdkPath:             baseVolume(disk.File, r.Plan.IsWarm()),
						SecretName:           diskSecretName,
						StorageVendorProduct: string(storageVendorProduct),
						MigrationHost:        migrationHost,
						PriorityClassName:    priorityClassName,
					},
				}
				createdPVC := &core.PersistentVolumeClaim{}
				// Check if a PVC was created for the current disk
				if !r.isPVCExistsInList(&pvc, pvcList) {
					r.Log.Info("Creating pvc", "pvc", pvc)
					err = r.Destination.Create(context.TODO(), &pvc, &client.CreateOptions{})
					if err != nil {
						if k8serr.IsAlreadyExists(err) {
							r.Log.Info("PVC already exists in Kubernetes, skipping", "pvcName", pvc.Name)
							continue
						}
						return nil, err
					}
				}
				// Fetch the PVC back to get the UID assigned by Kubernetes
				err = r.Destination.Get(context.TODO(), client.ObjectKey{
					Namespace: pvc.Namespace,
					Name:      pvc.Name,
				}, createdPVC)
				if err != nil {
					return nil, err
				}

				vp.OwnerReferences[0].UID = createdPVC.UID
				err = r.mergeSecrets(secretName, namespace, storageVendorSecretRef, r.Source.Provider.Namespace, diskSecretName, createdPVC, migrationHost, nfsCopy)
				if err != nil {
					return nil, fmt.Errorf("failed to merge secrets for populators %w", err)
				}

				r.Log.Info("Ensuring a populator service account")
				err = r.ensurePopulatorServiceAccount(namespace)
				if err != nil {
					return nil, err
				}
				err = r.ensureXCopyVolumePopulator(&vp)
				if err != nil {
					return nil, err
				}
			}
		}
		if len(pvcs) > 0 {
			secret := &core.Secret{}
			err = r.Destination.Get(context.TODO(), client.ObjectKey{
				Namespace: r.Plan.Spec.TargetNamespace,
				Name:      secretName,
			}, secret)
			if err != nil {
				return nil, err
			}
			err := controllerutil.SetOwnerReference(pvcs[0], secret, r.Scheme())
			if err != nil {
				r.Log.Error(err, "Failed to set pvc as owner reference for migration secret '%s'", secret.Name)
			} else {
				err = r.Destination.Update(context.TODO(), secret)
				if err != nil {
					r.Log.Error(err, "Failed to update migration secret '%s' with owner reference", secret.Name)
				}
			}
		}
	}

	return pvcs, nil
}

// lookupDatastoreNAA returns the NAA identifier for a datastore, using the
// cache or querying vSphere if not cached yet.
func (r *Builder) lookupDatastoreNAA(ds *model.Datastore, cache map[string]string) string {
	if naa, ok := cache[ds.ID]; ok {
		return naa
	}
	vsphereClient := &Client{Context: r.Context}
	if err := vsphereClient.connect(); err != nil {
		r.Log.Error(err, "failed to connect to vSphere client, continue without storage affinity label")
		cache[ds.ID] = ""
		return ""
	}
	defer vsphereClient.Close()
	naa, err := vsphereClient.getNAAFromDatastore(context.TODO(), ref.Ref{ID: ds.ID, Name: ds.Name})
	if err != nil {
		r.Log.Error(err, "failed to get NAA from datastore, continue without storage affinity label", "datastore", ds.Name)
	}
	cache[ds.ID] = naa
	return naa
}

// buildCsiImportPVC creates a PVC with CSI import annotations for VVol/RDM disks.
// The CSI driver reads the annotation and clones the named source array volume; no
// populator pod, CR, or service account is created.
func (r *Builder) buildCsiImportPVC(
	ctx context.Context,
	vmRef ref.Ref,
	vm *model.VM,
	disk vsphere.Disk,
	diskIndex int,
	mapped *api.StoragePair,
	annotations map[string]string,
) (*core.PersistentVolumeClaim, error) {
	if mapped.OffloadPlugin == nil || mapped.OffloadPlugin.CsiVolumeImport == nil {
		return nil, liberr.New("CSI import plugin not configured for storage pair")
	}

	csiCfg := mapped.OffloadPlugin.CsiVolumeImport
	r.Log.V(2).Info("CSI import: processing disk", "disk", disk.File, "vendor", csiCfg.StorageVendorProduct, "secretRef", csiCfg.SecretRef)

	if mapped.Destination.StorageClass == "" {
		return nil, liberr.New("CSI import requires a destination StorageClass to be specified in the storage mapping")
	}

	if r.Plan.IsWarm() {
		r.Log.Info("CSI import: warm migration not supported, falling through", "disk", disk.File)
		return nil, nil //nolint:nilnil
	}

	vsphereClient := &Client{Context: r.Context}
	if err := vsphereClient.connect(); err != nil {
		return nil, liberr.Wrap(err, "failed to connect to vSphere for disk backing detection")
	}
	defer vsphereClient.Close()

	backing, err := vsphereClient.getDiskBacking(ctx, vmRef.ID, disk.File)
	if err != nil {
		return nil, liberr.Wrap(err, "disk", disk.File)
	}
	diskType := resolver.DetectDiskType(backing)
	r.Log.V(2).Info("CSI import: detected disk backing", "disk", disk.File, "type", diskType, "vvolId", backing.VVolID, "isRDM", backing.IsRDM, "deviceName", backing.DeviceName)

	if diskType == resolver.DiskTypeVMDK {
		r.Log.Info("CSI import: VMDK disk, falling through", "disk", disk.File)
		return nil, nil //nolint:nilnil
	}

	// Read storage credentials from the secret in the source provider's namespace
	storageSecret := &core.Secret{}
	if err = r.Destination.Get(ctx, client.ObjectKey{
		Name:      csiCfg.SecretRef,
		Namespace: r.Source.Provider.Namespace,
	}, storageSecret); err != nil {
		return nil, liberr.Wrap(err, "secretRef", csiCfg.SecretRef)
	}
	// Instantiate vendor plugin (xcopy pattern: switch in newCsiImportPlugin creates concrete type)
	plugin, err := newCsiImportPlugin(csiCfg.StorageVendorProduct, storageSecret.Data, r.Destination.Client, mapped.Destination.StorageClass)
	if err != nil {
		return nil, liberr.Wrap(err, "vendor", string(csiCfg.StorageVendorProduct))
	}

	r.Log.V(2).Info("CSI import: resolving vendor annotations", "disk", disk.File, "type", diskType, "deviceName", backing.DeviceName)
	vendorAnnotations, err := plugin.Resolve(backing)
	if err != nil {
		return nil, liberr.Wrap(err, "disk", disk.File)
	}
	if vendorAnnotations == nil {
		r.Log.Info("CSI import: vendor cannot handle this disk, deferring to other migration paths", "disk", disk.File)
		return nil, nil //nolint:nilnil
	}
	r.Log.V(2).Info("CSI import: vendor resolution succeeded", "annotations", vendorAnnotations)

	// Merge annotations: forklift tracking first, then vendor (vendor wins on collision)
	// AnnDiskSource must match the task name (vSphere disk file) for GetPopulatorTaskName
	pvcAnnotations := map[string]string{
		planbase.AnnDiskSource:  baseVolume(disk.File, r.Plan.IsWarm()),
		planbase.AnnCopyMethod:  planbase.CopyMethodCsiImport,
		planbase.AnnCopyOffload: baseVolume(disk.File, r.Plan.IsWarm()),
	}
	for k, v := range annotations {
		pvcAnnotations[k] = v
	}
	for k, v := range vendorAnnotations {
		pvcAnnotations[k] = v
	}

	namespace := r.Plan.Spec.TargetNamespace
	storageClass := mapped.Destination.StorageClass
	pvblock := core.PersistentVolumeBlock
	pvcLabels := map[string]string{
		"migration": string(r.Migration.UID),
		"vmdkKey":   fmt.Sprint(disk.Key),
		"vmID":      vmRef.ID,
	}
	if vm.UUID != "" {
		pvcLabels[planbase.LabelVMUUID] = vm.UUID
	}

	pvc := &core.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   namespace,
			Labels:      pvcLabels,
			Annotations: pvcAnnotations,
		},
		Spec: core.PersistentVolumeClaimSpec{
			StorageClassName: &storageClass,
			VolumeMode:       &pvblock,
			AccessModes:      []core.PersistentVolumeAccessMode{core.ReadWriteMany},
			Resources: core.VolumeResourceRequirements{
				Requests: core.ResourceList{
					core.ResourceStorage: *resource.NewQuantity(disk.Capacity, resource.BinarySI),
				},
			},
			// No DataSourceRef — CSI driver handles provisioning via import annotation
		},
	}
	if mapped.Destination.AccessMode != "" {
		pvc.Spec.AccessModes = []core.PersistentVolumeAccessMode{mapped.Destination.AccessMode}
	}

	if err = r.setPVCNameFromTemplate(&pvc.ObjectMeta, vm, diskIndex, disk); err != nil {
		return nil, liberr.Wrap(err)
	}

	return pvc, nil
}

func (r *Builder) PrePopulateActions(c planbase.Client, vmRef ref.Ref) (ready bool, err error) {
	err = planbase.VolumePopulatorNotSupportedError
	return
}

func (r *Builder) getPopulatorForPVC(pvc *core.PersistentVolumeClaim) (api.VSphereXcopyVolumePopulator, error) {
	vmdkKey := pvc.Labels["vmdkKey"]
	vmId := pvc.Labels["vmID"]
	return r.getVolumePopulator(vmId, vmdkKey)
}

func (r *Builder) PopulatorTransferredBytes(pvc *core.PersistentVolumeClaim) (transferredBytes int64, err error) {
	if pvc.Annotations[planbase.AnnCopyMethod] == planbase.CopyMethodCsiImport {
		pvcSize := pvc.Spec.Resources.Requests[core.ResourceStorage]
		if pvc.Status.Phase == core.ClaimBound {
			transferredBytes = pvcSize.Value()
		} else {
			transferredBytes = 0
		}
		return transferredBytes, nil
	}

	populatorCr, err := r.getPopulatorForPVC(pvc)
	if err != nil {
		return 0, err
	}

	if populatorCr.Status.Progress == "" {
		transferredBytes = 0
		return
	}

	progressPercentage, err := strconv.ParseInt(populatorCr.Status.Progress, 10, 64)
	if err != nil {
		r.Log.Error(err, "Couldn't parse the progress percentage.", "pvcName", pvc.Name, "progressPercentage", progressPercentage)
		return 0, nil
	}

	pvcSize := pvc.Spec.Resources.Requests["storage"]
	return (progressPercentage * pvcSize.Value()) / 100, nil
}

func (r *Builder) PopulatorOffloadInfo(pvc *core.PersistentVolumeClaim) (map[string]string, error) {
	populatorCr, err := r.getPopulatorForPVC(pvc)
	if err != nil {
		return nil, err
	}
	info := make(map[string]string)
	for key, value := range map[string]string{
		"xcopyUsed":           populatorCr.Status.XcopyUsed,
		"copyDurationSeconds": populatorCr.Status.CopyDurationSeconds,
		"result":              populatorCr.Status.Result,
		"storageVendor":       populatorCr.Status.StorageVendor,
		"cloneMethod":         populatorCr.Status.CloneMethod,
		"storageProtocol":     populatorCr.Status.StorageProtocol,
		"provisionedBytes":    populatorCr.Status.ProvisionedBytes,
		"allocatedBytes":      populatorCr.Status.AllocatedBytes,
	} {
		if value != "" {
			info[key] = value
		}
	}
	return info, nil
}

func (r *Builder) getVolumePopulator(vmId, vmdkKey string) (api.VSphereXcopyVolumePopulator, error) {
	list := api.VSphereXcopyVolumePopulatorList{}
	err := r.Destination.List(context.TODO(), &list, &client.ListOptions{
		Namespace: r.Plan.Spec.TargetNamespace,
		LabelSelector: labels.SelectorFromSet(map[string]string{
			"migration": string(r.Migration.UID),
			"vmdkKey":   vmdkKey,
			"vmID":      vmId,
		}),
	})
	if err != nil {
		return api.VSphereXcopyVolumePopulator{}, liberr.Wrap(err)
	}
	if len(list.Items) == 0 {
		return api.VSphereXcopyVolumePopulator{},
			liberr.New(
				"No VSphereXcopyVolumePopulator CR found - populator may not have been created or was deleted",
				"namespace", r.Plan.Spec.TargetNamespace,
				"migration", string(r.Migration.UID),
				"vmID", vmId,
				"vmdkKey", vmdkKey)
	}
	if len(list.Items) > 1 {
		names := make([]string, len(list.Items))
		for i, item := range list.Items {
			names[i] = item.Name
		}
		return api.VSphereXcopyVolumePopulator{},
			liberr.New(
				"Multiple VSphereXcopyVolumePopulator CRs found for the same VMDK disk",
				"namespace", r.Plan.Spec.TargetNamespace,
				"migration", string(r.Migration.UID),
				"vmID", vmId,
				"vmdkKey", vmdkKey,
				"populators", strings.Join(names, ", "))
	}
	return list.Items[0], nil
}

func (r *Builder) SetPopulatorDataSourceLabels(vmRef ref.Ref, pvcs []*core.PersistentVolumeClaim) (err error) {
	err = planbase.VolumePopulatorNotSupportedError
	return
}

func (r *Builder) GetPopulatorTaskName(pvc *core.PersistentVolumeClaim) (taskName string, err error) {
	// copy-offload only
	taskName = baseVolume(pvc.Annotations[planbase.AnnDiskSource], r.Plan.IsWarm())
	return
}

// getPlanVM get the plan VM for the given vsphere VM
func (r *Builder) getPlanVM(vm *model.VM) *plan.VM {
	for i := range r.Plan.Spec.VMs {
		planVM := &r.Plan.Spec.VMs[i]
		if planVM.ID != "" && planVM.ID == vm.ID {
			return planVM
		}
	}
	// Fallback: match by Name when the spec VM has no ID
	for i := range r.Plan.Spec.VMs {
		planVM := &r.Plan.Spec.VMs[i]
		if planVM.ID == "" && planVM.Name != "" && planVM.Name == vm.Name {
			return planVM
		}
	}

	return nil
}

// shouldMigrateSharedDisks returns whether shared disks should be migrated for the given VM.
// VM-level setting takes precedence; falls back to plan-level setting.
func (r *Builder) shouldMigrateSharedDisks(vm *model.VM) bool {
	if planVM := r.getPlanVM(vm); planVM != nil && planVM.MigrateSharedDisks != nil {
		return *planVM.MigrateSharedDisks
	}
	return r.Plan.Spec.MigrateSharedDisks
}

func (r *Builder) removeExcludedDisks(vm *model.VM) {
	if planVM := r.getPlanVM(vm); planVM != nil && len(planVM.ExcludeDisks) > 0 {
		vm.RemoveExcludedDisks(planVM.ExcludeDisks)
	}
}

// shouldRDMAsLun returns whether RDM disks should be mapped as LUN devices for the given VM.
// VM-level setting takes precedence; falls back to plan-level setting.
func (r *Builder) shouldRDMAsLun(vm *model.VM) bool {
	if planVM := r.getPlanVM(vm); planVM != nil && planVM.RDMAsLun != nil {
		return *planVM.RDMAsLun
	}
	return r.Plan.Spec.RDMAsLun
}

// shouldSCSIReservation returns whether SCSI persistent reservation should be
// enabled for shared RDM LUN disks on the given VM.
// VM-level setting takes precedence; falls back to plan-level setting.
func (r *Builder) shouldSCSIReservation(vm *model.VM) bool {
	if planVM := r.getPlanVM(vm); planVM != nil && planVM.SCSIReservation != nil {
		return *planVM.SCSIReservation
	}
	return r.Plan.Spec.SCSIReservation
}

// getPlanVMStatus get the plan VM status for the given vsphere VM
func (r *Builder) getPlanVMStatus(vm *model.VM) *plan.VMStatus {
	if r.Plan == nil || r.Plan.Status.Migration.VMs == nil {
		return nil
	}

	for _, planVMStatus := range r.Plan.Status.Migration.VMs {
		if planVMStatus.ID != "" && planVMStatus.ID == vm.ID {
			return planVMStatus
		}
	}
	// Fallback: match by Name when the status VM has no ID
	for _, planVMStatus := range r.Plan.Status.Migration.VMs {
		if planVMStatus.ID == "" && planVMStatus.Name != "" && planVMStatus.Name == vm.Name {
			return planVMStatus
		}
	}

	return nil
}

func (r *Builder) executeTemplate(templateText string, templateData any) (string, error) {
	return templateutil.ExecuteTemplate(templateText, templateData)
}

// setPVCNameFromTemplate sets PVC name/generateName using the PVC template.
// The template is guaranteed non-empty by the CRD default and validator.
func (r *Builder) setPVCNameFromTemplate(objectMeta *metav1.ObjectMeta, vm *model.VM, diskIndex int, disk vsphere.Disk) error {
	pvcNameTemplate := planbase.GetPVCNameTemplate(r.Plan, vm.ID)

	planVM := r.getPlanVM(vm)
	rootDiskIndex := 0
	if planVM != nil {
		rootDiskIndex = utils.GetBootDiskNumber(planVM.RootDisk)
	}

	targetVmName := planbase.ResolveTargetVmName(r.Plan, vm.ID, vm.Name)

	templateData := &api.PVCNameTemplateData{
		VmName:         vm.Name,
		TargetVmName:   targetVmName,
		PlanName:       r.Plan.Name,
		DiskIndex:      diskIndex,
		VmId:           vm.ID,
		RootDiskIndex:  rootDiskIndex,
		Shared:         disk.Shared,
		FileName:       extractDiskFileName(baseVolume(disk.File, r.Plan.IsWarm())),
		WinDriveLetter: disk.WinDriveLetter,
	}

	if err := planbase.SetPVCNameOnObject(objectMeta, pvcNameTemplate, planbase.GetPVCNameTemplateUseGenerateName(r.Plan), templateData); err != nil {
		return liberr.Wrap(err, "vm", vm.ID, "diskIndex", diskIndex)
	}
	return nil
}

// setVolumeNameFromTemplate generates volume name using volume template
func (r *Builder) setVolumeNameFromTemplate(vm *model.VM, pvcName string, volumeIndex int) (string, error) {
	volumeNameTemplate := r.getVolumeNameTemplate(vm)
	if volumeNameTemplate == "" {
		return "", nil
	}

	// Create template data
	templateData := api.VolumeNameTemplateData{
		PVCName:     pvcName,
		VolumeIndex: volumeIndex,
	}

	return r.executeTemplate(volumeNameTemplate, &templateData)
}

// setNetworkNameFromTemplate generates network name using network template
func (r *Builder) setNetworkNameFromTemplate(vm *model.VM, mapped *api.NetworkPair, networkIndex int) (string, error) {
	networkNameTemplate := r.getNetworkNameTemplate(vm)
	if networkNameTemplate == "" {
		return "", nil
	}

	// Create template data
	templateData := api.NetworkNameTemplateData{
		NetworkName:      mapped.Destination.Name,
		NetworkNamespace: mapped.Destination.Namespace,
		NetworkType:      mapped.Destination.Type,
		NetworkIndex:     networkIndex,
	}

	return r.executeTemplate(networkNameTemplate, &templateData)
}

// getVolumeNameTemplate returns the volume name template
func (r *Builder) getVolumeNameTemplate(vm *model.VM) string {
	// Check VM-level template first
	planVM := r.getPlanVM(vm)
	if planVM != nil && planVM.VolumeNameTemplate != "" {
		return planVM.VolumeNameTemplate
	}

	// Check Plan-level template
	if r.Plan.Spec.VolumeNameTemplate != "" {
		return r.Plan.Spec.VolumeNameTemplate
	}

	return ""
}

// getNetworkNameTemplate returns the network name template
func (r *Builder) getNetworkNameTemplate(vm *model.VM) string {
	// Check VM-level template first
	planVM := r.getPlanVM(vm)
	if planVM != nil && planVM.NetworkNameTemplate != "" {
		return planVM.NetworkNameTemplate
	}

	// Check Plan-level template
	if r.Plan.Spec.NetworkNameTemplate != "" {
		return r.Plan.Spec.NetworkNameTemplate
	}

	return ""
}

// MergeSecrets merges the storage vendor secret into the migration secret
func (r *Builder) mergeSecrets(migrationSecret, migrationSecretNS, storageVendorSecret, storageVendorSecretNS, diskSecretName string, pvc *core.PersistentVolumeClaim, migrationHostID string, nfsCopy bool) error {
	baseMigrationSecret := &core.Secret{}
	if err := r.Destination.Get(context.Background(), client.ObjectKey{
		Name:      migrationSecret,
		Namespace: migrationSecretNS,
	}, baseMigrationSecret); err != nil {
		return fmt.Errorf("failed to get base migration secret: %w", err)
	}

	dst := &core.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      diskSecretName,
			Namespace: migrationSecretNS,
			Labels: map[string]string{
				"migration": string(r.Migration.UID),
				"plan":      string(r.Plan.GetUID()),
				"vmID":      pvc.Labels["vmID"],
			},
		},
		Data: make(map[string][]byte),
	}

	maps.Copy(dst.Data, baseMigrationSecret.Data)

	src := &core.Secret{}
	if err := r.Destination.Get(context.Background(), client.ObjectKey{
		Name:      storageVendorSecret,
		Namespace: storageVendorSecretNS,
	},
		src); err != nil {
		return fmt.Errorf("failed to get storage secret: %w", err)
	}

	if dst.Data == nil {
		dst.Data = make(map[string][]byte)
	}
	for key, value := range src.Data {
		if _, exists := dst.Data[key]; exists {
			r.Log.Info(fmt.Sprintf("secret key %s is going to be overriden in secret %s", key, dst.Name))
		}
		dst.Data[key] = value
	}

	for key, value := range baseMigrationSecret.Data {
		switch key {
		case "user":
			dst.Data["GOVMOMI_USERNAME"] = value
			dst.Data["accessKeyId"] = value
		case "password":
			dst.Data["GOVMOMI_PASSWORD"] = value
			dst.Data["secretKey"] = value
		case "insecureSkipVerify":
			dst.Data["GOVMOMI_INSECURE"] = value
		}
	}

	// Map storage vendor keys to the env var names the populator expects.
	// Uses src.Data (the vendor secret) to avoid picking up overwritten
	// keys from dst.Data.
	for key, value := range src.Data {
		switch key {
		case "management_address":
			dst.Data["STORAGE_HOSTNAME"] = value
		case "username":
			dst.Data["STORAGE_USERNAME"] = value
		case "password":
			dst.Data["STORAGE_PASSWORD"] = value
		}
	}

	if r.Plan.IsWarm() {
		hostsSecret := &core.Secret{}
		if err := r.Secret(ref.Ref{ID: pvc.Labels["vmID"]}, dst, hostsSecret); err != nil {
			return fmt.Errorf("failed to get hosts configuration for secret: %w", err)
		}
		dst.Data["accessKeyId"] = hostsSecret.Data["accessKeyId"]
		dst.Data["secretKey"] = hostsSecret.Data["secretKey"]
	}

	// Always derive GOVMOMI_HOSTNAME from the provider spec, which is the
	// authoritative source for the vCenter URL.
	providerURL := r.Source.Provider.Spec.URL
	if providerURL == "" {
		return fmt.Errorf("provider %s/%s has an empty spec.url", r.Source.Provider.Namespace, r.Source.Provider.Name)
	}
	h, err := liburl.Parse(providerURL)
	if err != nil {
		dst.Data["GOVMOMI_HOSTNAME"] = []byte(providerURL)
	} else {
		dst.Data["GOVMOMI_HOSTNAME"] = []byte(h.Hostname())
	}

	// NFS copies on the storage array and does not use an ESXi clone transport.
	if nfsCopy {
		delete(dst.Data, "ESXI_CLONE_METHOD")
	} else if esxiCloneMethod, ok := r.Source.Provider.Spec.Settings[api.ESXiCloneMethod]; ok {
		dst.Data["ESXI_CLONE_METHOD"] = []byte(esxiCloneMethod)
	}

	// The api clone method issues CopyVirtualDisk against the ESXi host itself,
	// so it needs that host's credentials; the vCenter credentials above are not
	// enough. Plan validation reports the same problem as a Critical condition
	// before the migration starts, so reaching this error means the Host CR went
	// away after the plan was validated.
	if !nfsCopy && r.esxiCloneMethod() == api.ESXiCloneMethodAPI {
		if err := r.addHostCredentialsToSecret(dst, migrationHostID); err != nil {
			return err
		}
	}

	// Add controller-level settings for host leases (copy offload)
	if settings.Settings.HostLeaseNamespace != "" {
		dst.Data["HOST_LEASE_NAMESPACE"] = []byte(settings.Settings.HostLeaseNamespace)
	}
	if settings.Settings.HostLeaseDurationSeconds != "" {
		dst.Data["HOST_LEASE_DURATION_SECONDS"] = []byte(settings.Settings.HostLeaseDurationSeconds)
	}

	// Add SSH keys for vSphere providers
	if r.Source.Provider.Type() == api.VSphere {
		err := r.addSSHKeysToSecret(dst)
		if err != nil {
			r.Log.Error(err, "Failed to add SSH keys to secret", "secret", dst.Name)
			// Continue without SSH keys - this will fall back to VIB method or fail gracefully
		}
	}

	if err := controllerutil.SetOwnerReference(pvc, dst, r.Scheme()); err != nil {
		return fmt.Errorf("failed to set owner reference: %w", err)
	}

	existing := &core.Secret{}
	if err := r.Destination.Get(context.Background(), client.ObjectKey{
		Name:      diskSecretName,
		Namespace: migrationSecretNS,
	}, existing); err != nil {
		if !k8serr.IsNotFound(err) {
			return fmt.Errorf("failed to get disk secret: %w", err)
		}
		if err := r.Destination.Create(context.Background(), dst); err != nil {
			return fmt.Errorf("failed to create disk secret: %w", err)
		}
	} else {
		maps.Copy(existing.Data, dst.Data)
		if err := controllerutil.SetOwnerReference(pvc, existing, r.Scheme()); err != nil {
			return fmt.Errorf("failed to set owner reference: %w", err)
		}
		if err := r.Destination.Update(context.Background(), existing); err != nil {
			return fmt.Errorf("failed to update disk secret: %w", err)
		}
	}

	return nil
}

func (r *Builder) ensurePopulatorServiceAccount(namespace string) error {
	r.Log.Info("Ensuring a ServiceAccount for the volume-populator SA")
	sa := core.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "populator",
			Namespace: namespace,
		},
	}
	err := r.Destination.Create(context.TODO(), &sa, &client.CreateOptions{})
	if err != nil && !k8serr.IsAlreadyExists(err) {
		return err
	}
	role := rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "populator-pvc-reader",
			Namespace: namespace,
		},
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups: []string{""},
				Resources: []string{"persistentvolumeclaims"},
				Verbs:     []string{"get", "list", "watch"},
			},
			{
				APIGroups: []string{"coordination.k8s.io"},
				Resources: []string{"leases"},
				Verbs:     []string{"get", "list", "watch", "create", "update", "patch"},
			},
		},
	}
	err = r.Destination.Create(context.TODO(), &role, &client.CreateOptions{})
	if err != nil && !k8serr.IsAlreadyExists(err) {
		return err
	}

	// Create the RoleBinding to bind the ServiceAccount to the ClusterRole
	binding := rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "populator-pvc-reader-binding",
			Namespace: namespace,
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:      "ServiceAccount",
				Name:      "populator",
				Namespace: namespace,
			},
		},
		RoleRef: rbacv1.RoleRef{
			Kind:     "Role",
			Name:     "populator-pvc-reader",
			APIGroup: "rbac.authorization.k8s.io",
		},
	}

	err = r.Destination.Create(context.TODO(), &binding, &client.CreateOptions{})
	if err != nil && !k8serr.IsAlreadyExists(err) {
		return err
	}

	// Create or update Role in openshift-mtv namespace for cross-namespace lease + secret access
	desiredRules := []rbacv1.PolicyRule{
		{
			APIGroups: []string{"coordination.k8s.io"},
			Resources: []string{"leases"},
			Verbs:     []string{"get", "list", "watch", "create", "update"},
		},
		{
			APIGroups:     []string{""},
			Resources:     []string{"secrets"},
			Verbs:         []string{"get", "update", "patch"},
			ResourceNames: []string{storageArraySecretName},
		},
	}
	updatedMtvRole := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: "populator-lease-reader", Namespace: storageArraySecretNSName}}
	_, err = controllerutil.CreateOrPatch(
		context.TODO(),
		r.Destination.Client,
		updatedMtvRole, func() error {
			updatedMtvRole.Rules = desiredRules
			return nil
		})
	if err != nil {
		return err
	}

	// Create RoleBinding in openshift-mtv namespace
	mtvBinding := rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "populator-lease-reader-binding",
			Namespace: storageArraySecretNSName,
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:      "ServiceAccount",
				Name:      "populator",
				Namespace: namespace,
			},
		},
		RoleRef: rbacv1.RoleRef{
			Kind:     "Role",
			Name:     "populator-lease-reader",
			APIGroup: "rbac.authorization.k8s.io",
		},
	}

	updatedMtvBinding := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: mtvBinding.Name, Namespace: mtvBinding.Namespace}}
	_, err = controllerutil.CreateOrPatch(
		context.TODO(),
		r.Destination.Client,
		updatedMtvBinding, func() error {
			if updatedMtvBinding.CreationTimestamp.IsZero() {
				updatedMtvBinding.Subjects = mtvBinding.Subjects
				updatedMtvBinding.RoleRef = mtvBinding.RoleRef
			} else {
				if !slices.Contains(updatedMtvBinding.Subjects, mtvBinding.Subjects[0]) {
					updatedMtvBinding.Subjects = append(updatedMtvBinding.Subjects, mtvBinding.Subjects[0])
				}
			}
			return nil
		})
	if err != nil {
		return err
	}

	// Pre-create the shared storage-array-secret so populator pods can
	// cache FlashSystem auth tokens in it via Patch.
	storageSecret := &core.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      storageArraySecretName,
			Namespace: storageArraySecretNSName,
		},
		Data: map[string][]byte{},
	}
	if err := r.Destination.Create(context.TODO(), storageSecret, &client.CreateOptions{}); err != nil && !k8serr.IsAlreadyExists(err) {
		return err
	}

	clusterRole := rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{
			Name: "populator-pv-reader",
		},
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups: []string{""},
				Resources: []string{"persistentvolumes"},
				Verbs:     []string{"get"},
			},
		},
	}

	err = r.Destination.Create(context.TODO(), &clusterRole, &client.CreateOptions{})
	if err != nil && !k8serr.IsAlreadyExists(err) {
		return err
	}
	crBinding := rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name: "populator-pv-reader-binding",
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:      "ServiceAccount",
				Name:      "populator",
				Namespace: namespace,
			},
		},
		RoleRef: rbacv1.RoleRef{
			Kind:     "ClusterRole",
			Name:     "populator-pv-reader",
			APIGroup: "rbac.authorization.k8s.io",
		},
	}

	deploy := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: crBinding.Name}}
	_, err = controllerutil.CreateOrPatch(
		context.TODO(),
		r.Destination.Client,
		deploy, func() error {
			if deploy.CreationTimestamp.IsZero() {
				deploy.Subjects = crBinding.Subjects
				deploy.RoleRef = crBinding.RoleRef
			} else {
				if !slices.Contains(deploy.Subjects, crBinding.Subjects[0]) {
					deploy.Subjects = append(deploy.Subjects, crBinding.Subjects[0])
				}
			}
			return nil
		})
	if err != nil {
		return err
	}

	return nil
}

const (
	storageArraySecretName   = "storage-array-secret"
	storageArraySecretNSName = "openshift-mtv"
)

// addSSHKeysToSecret adds SSH keys from provider controller to the migration secret
func (r *Builder) addSSHKeysToSecret(secret *core.Secret) error {
	// Generate secret names based on provider name
	providerName := r.Source.Provider.Name
	if providerName == "" {
		return fmt.Errorf("provider name is empty")
	}

	privateSecretName, err := util.GenerateSSHPrivateSecretName(providerName)
	if err != nil {
		return fmt.Errorf("error generating private ssh key %v", err)
	}
	publicSecretName, err := util.GenerateSSHPublicSecretName(providerName)
	if err != nil {
		return fmt.Errorf("error generating public ssh key %v", err)
	}
	// Get SSH private key
	privateSecret := &core.Secret{}
	err = r.Get(context.Background(), client.ObjectKey{
		Name:      privateSecretName,
		Namespace: r.Source.Provider.Namespace,
	}, privateSecret)
	if err != nil {
		return fmt.Errorf("failed to get SSH private key secret %s: %w", privateSecretName, err)
	}

	// Get SSH public key
	publicSecret := &core.Secret{}
	err = r.Get(context.Background(), client.ObjectKey{
		Name:      publicSecretName,
		Namespace: r.Source.Provider.Namespace,
	}, publicSecret)
	if err != nil {
		return fmt.Errorf("failed to get SSH public key secret %s: %w", publicSecretName, err)
	}

	// Add SSH keys to the migration secret as base64-encoded environment variables
	if privateKeyData, found := privateSecret.Data["private-key"]; found {
		secret.Data["SSH_PRIVATE_KEY"] = []byte(base64.StdEncoding.EncodeToString(privateKeyData))
	} else {
		return fmt.Errorf("private key not found in secret %s", privateSecretName)
	}

	if publicKeyData, found := publicSecret.Data["public-key"]; found {
		secret.Data["SSH_PUBLIC_KEY"] = []byte(base64.StdEncoding.EncodeToString(publicKeyData))
	} else {
		return fmt.Errorf("public key not found in secret %s", publicSecretName)
	}

	r.Log.Info("SSH keys added to migration secret", "secret", secret.Name)
	return nil
}

func (r *Builder) isPVCExistsInList(pvc *core.PersistentVolumeClaim, pvcList *core.PersistentVolumeClaimList) bool {
	return r.findExistingPVCInList(pvc, pvcList) != nil
}

func (r *Builder) findExistingPVCInList(pvc *core.PersistentVolumeClaim, pvcList *core.PersistentVolumeClaimList) *core.PersistentVolumeClaim {
	pvcIdentifier := r.ResolvePersistentVolumeClaimIdentifier(pvc)
	if pvcIdentifier == "" {
		return nil
	}
	for i := range pvcList.Items {
		item := &pvcList.Items[i]
		if r.ResolvePersistentVolumeClaimIdentifier(item) == pvcIdentifier {
			return item
		}
	}
	return nil
}

func (r *Builder) diskHandledByCsiImport(pvcList *core.PersistentVolumeClaimList, diskSource string) bool {
	for i := range pvcList.Items {
		pvc := &pvcList.Items[i]
		if pvc.Annotations[planbase.AnnDiskSource] == diskSource &&
			pvc.Annotations[planbase.AnnCopyMethod] == planbase.CopyMethodCsiImport {
			return true
		}
	}
	return false
}

func (r *Builder) generatePopulatorSuffix(migrationUID, vmID string, diskKey int32, diskFile string, diskIndex int) string {
	input := fmt.Sprintf("%s-%s-%d-%s-%d", migrationUID, vmID, diskKey, diskFile, diskIndex)
	hash := sha256.Sum256([]byte(input))
	return hex.EncodeToString(hash[:])[:8]
}

func (r *Builder) ensureXCopyVolumePopulator(vp *api.VSphereXcopyVolumePopulator) error {
	existingPopulator := &api.VSphereXcopyVolumePopulator{}
	err := r.Destination.Get(context.TODO(), client.ObjectKey{
		Namespace: vp.Namespace,
		Name:      vp.Name,
	}, existingPopulator)
	if err != nil {
		if k8serr.IsNotFound(err) {
			r.Log.Info("Creating the populator resource", "VSphereXcopyVolumePopulator", vp.Name, "namespace", vp.Namespace)
			err = r.Destination.Create(context.TODO(), vp, &client.CreateOptions{})
			if err != nil {
				return err
			}
		} else {
			return err
		}
	} else {
		r.Log.Info("Populator already exists", "populator", vp.Name, "namespace", vp.Namespace)
	}
	return nil
}

// CsiImportPVCs creates PVCs for disks that have CsiVolumeImport configured.
// VMDK disks are skipped (handled by DataVolumes via VDDK or PopulatorVolumes via xcopy).
func (r *Builder) CsiImportPVCs(vmRef ref.Ref, pvcLabels map[string]string) (pvcs []core.PersistentVolumeClaim, err error) {
	vm := &model.VM{}
	if err = r.Source.Inventory.Find(vm, vmRef); err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}
	if !r.shouldMigrateSharedDisks(vm) {
		vm.RemoveSharedDisks()
	}
	r.removeExcludedDisks(vm)

	dsMap, err := r.buildDatastoreMap()
	if err != nil {
		return
	}

	disks := vm.SortedDisksAsVmware()
	for diskIndex, disk := range disks {
		mapped, found := dsMap[disk.Datastore.ID]
		if !found {
			continue
		}
		if mapped.OffloadPlugin == nil || mapped.OffloadPlugin.CsiVolumeImport == nil {
			continue
		}

		pvc, pErr := r.buildCsiImportPVC(context.TODO(), vmRef, vm, disk, diskIndex, mapped, pvcLabels)
		if pErr != nil {
			err = pErr
			return
		}
		if pvc != nil {
			pvcs = append(pvcs, *pvc)
		}
	}
	return
}

// ConversionPodConfig returns provider-specific configuration for the virt-v2v conversion pod.
// vSphere provider does not require any special configuration.
func (r *Builder) ConversionPodConfig(_ ref.Ref) (*planbase.ConversionPodConfigResult, error) {
	return &planbase.ConversionPodConfigResult{}, nil
}

// NetAppShiftPVCs builds PVCs for disks mapped to a NetApp Shift
// StorageClass. The PVC size is computed using CDIConfig filesystem overhead (same
// formula CDI applies to DataVolumes). Returns nil when no disks map to Shift classes.
func (r *Builder) NetAppShiftPVCs(vmRef ref.Ref, labels map[string]string) (pvcs []core.PersistentVolumeClaim, err error) {
	vm := &model.VM{}
	if err = r.Source.Inventory.Find(vm, vmRef); err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}
	if !r.shouldMigrateSharedDisks(vm) {
		vm.RemoveSharedDisks()
	}
	r.removeExcludedDisks(vm)

	dsMap, err := r.buildDatastoreMap()
	if err != nil {
		return
	}

	disks := vm.SortedDisksAsVmware()
	for diskIndex, disk := range disks {
		mapped, found := dsMap[disk.Datastore.ID]
		if !found {
			continue
		}

		isShift, sErr := mapped.Destination.IsNetAppShiftStorageClass(r.Destination.Client)
		if sErr != nil {
			err = sErr
			return
		}
		if !isShift {
			continue
		}

		volumeMode := core.PersistentVolumeFilesystem
		storageClass := mapped.Destination.StorageClass
		if mapped.Destination.VolumeMode != "" {
			volumeMode = mapped.Destination.VolumeMode
		}
		var capacity int64
		if volumeMode == core.PersistentVolumeFilesystem {
			capacity, err = utils.CalculateSpaceWithCDIOverhead(
				r.Destination.Client, storageClass, disk.Capacity)
			if err != nil {
				err = liberr.Wrap(err, "CDIConfig overhead", storageClass)
				return
			}
		} else {
			capacity = disk.Capacity
		}

		accessModes := []core.PersistentVolumeAccessMode{core.ReadWriteMany}
		if mapped.Destination.AccessMode != "" {
			accessModes = []core.PersistentVolumeAccessMode{mapped.Destination.AccessMode}
		}
		pvc := &core.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:    r.Plan.Spec.TargetNamespace,
				Labels:       maps.Clone(labels),
				Annotations:  make(map[string]string),
				GenerateName: r.Plan.Name + "-" + vmRef.ID + "-",
			},
			Spec: core.PersistentVolumeClaimSpec{
				AccessModes:      accessModes,
				VolumeMode:       &volumeMode,
				StorageClassName: &storageClass,
				Resources: core.VolumeResourceRequirements{
					Requests: core.ResourceList{
						core.ResourceStorage: *resource.NewQuantity(capacity, resource.BinarySI),
					},
				},
			},
		}

		if err = r.setPVCNameFromTemplate(&pvc.ObjectMeta, vm, diskIndex, disk); err != nil {
			return
		}

		ann := pvc.Annotations
		ann[planbase.AnnDiskSource] = baseVolume(disk.File, r.Plan.IsWarm())
		ann[planbase.AnnDiskIndex] = fmt.Sprintf("%d", diskIndex)
		ann[planbase.AnnVmId] = vmRef.ID
		ann[planbase.AnnVmUUID] = vm.UUID
		ann[planbase.AnnNetAppShift] = "true"

		ds := &model.Datastore{}
		if fErr := r.Source.Inventory.Find(ds, ref.Ref{ID: disk.Datastore.ID}); fErr != nil {
			err = liberr.Wrap(fErr, "datastore", disk.Datastore.ID)
			return
		}
		ann[planbase.AnnNfsPath] = ds.NasRemotePath
		n := len(ds.NasRemoteHostNames)
		if n > 0 {
			ann[planbase.AnnNfsServer] = ds.NasRemoteHostNames[n-1]
		} else {
			ann[planbase.AnnNfsServer] = ds.NasRemoteHost
		}

		if disk.Shared {
			pvc.Labels[Shareable] = "true"
		}

		pvcs = append(pvcs, *pvc)
	}
	return
}

func (r *Builder) AdoptDownloadCookieSecretOwner(_ *cdi.DataVolume) error {
	return nil
}

func (r *Builder) RefreshImportCredentials(_ *cdi.DataVolume) (bool, error) {
	return false, nil
}

func (r *Builder) RefreshPopulatorCredentials(_ *core.PersistentVolumeClaim) (bool, error) {
	return false, nil
}

// SourceVMLabelsAndAnnotations converts vSphere tags to labels and custom attributes to annotations.
func (r *Builder) SourceVMLabelsAndAnnotations(vmRef ref.Ref, tagMapping *api.TagMapping) (labels map[string]string, annotations map[string]string, sanitizationReport map[string]string, err error) {
	vm := &model.VM{}
	err = r.Source.Inventory.Find(vm, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}

	labels = make(map[string]string)
	annotations = make(map[string]string)
	sanitizationReport = make(map[string]string)

	// Tags to labels (skipped entirely when tagMapping.Disabled is true)
	labelOriginalKeys := make(map[string]string)
	tagsDisabled := tagMapping != nil && tagMapping.Disabled
	if !tagsDisabled {
		for _, tag := range vm.Tags {
			if tagMapping != nil && len(tagMapping.LabelTags) > 0 {
				if !isInLabelTags(tag.Name, tagMapping.LabelTags) {
					continue
				}
			}

			originalKey := tag.Name
			sanitizedKey := sanitizeForK8sMetadata(originalKey)
			if sanitizedKey == "" {
				continue
			}

			key := fmt.Sprintf("vsphere.forklift.konveyor.io/%s", sanitizedKey)

			if sanitizedKey != originalKey {
				sanitizationReport[fmt.Sprintf("tag.name.%s", originalKey)] = sanitizedKey
			}

			if existingOriginal, exists := labelOriginalKeys[key]; exists {
				r.Log.Info("Tag key collision, later tag overwrites earlier",
					"sanitizedKey", key,
					"previousTag", existingOriginal,
					"currentTag", originalKey)
				sanitizationReport[fmt.Sprintf("tag.collision.%s", key)] = fmt.Sprintf("%s overwrites %s", originalKey, existingOriginal)
			}
			labelOriginalKeys[key] = originalKey

			originalValue := tag.Description
			value := sanitizeForK8sMetadata(originalValue)
			if value != originalValue && originalValue != "" {
				sanitizationReport[fmt.Sprintf("tag.value.%s", originalKey)] = value
			}

			labels[key] = value
		}
	}

	// Custom attributes to annotations
	annotationOriginalKeys := make(map[string]string)
	customDefs := []model.CustomFieldDef{}
	err = r.Source.Inventory.List(&customDefs, web.Param{
		Key:   web.DetailParam,
		Value: "all",
	})
	if err != nil {
		err = liberr.Wrap(err, "custom field definitions")
		return
	}
	customDefByKey := make(map[int32]model.CustomFieldDef, len(customDefs))
	for _, def := range customDefs {
		customDefByKey[def.Key] = def
	}
	for _, cv := range vm.CustomValues {
		def, ok := customDefByKey[cv.Key]
		if !ok {
			continue
		}
		originalName := def.Name
		sanitizedName := sanitizeForK8sMetadata(originalName)
		if sanitizedName == "" {
			continue
		}
		if sanitizedName != originalName {
			sanitizationReport[fmt.Sprintf("customAttribute.name.%s", originalName)] = sanitizedName
		}

		key := fmt.Sprintf("vsphere.forklift.konveyor.io/%s", sanitizedName)
		if existingOriginal, exists := annotationOriginalKeys[key]; exists {
			r.Log.Info("Custom attribute key collision, later attribute overwrites earlier",
				"sanitizedKey", key,
				"previousAttribute", existingOriginal,
				"currentAttribute", originalName)
			sanitizationReport[fmt.Sprintf("customAttribute.collision.%s", sanitizedName)] = fmt.Sprintf("%s overwrites %s", originalName, existingOriginal)
		}
		annotationOriginalKeys[key] = originalName

		annotations[key] = cv.Value
	}

	return
}

func isInLabelTags(tagName string, labelTags []string) bool {
	for _, lt := range labelTags {
		if strings.EqualFold(tagName, lt) {
			return true
		}
	}
	return false
}

func isValidK8sMetadataValue(s string) bool {
	if s == "" {
		return true
	}
	errs := k8svalidation.IsValidLabelValue(s)
	return len(errs) == 0
}

// sanitizeForK8sMetadata makes a string safe for use as a K8s label key/value.
func sanitizeForK8sMetadata(s string) string {
	if s == "" {
		return ""
	}
	if isValidK8sMetadataValue(s) {
		return s
	}
	sanitized := sanitizeNameRx.ReplaceAllString(s, "_")
	sanitized = strings.Trim(sanitized, "_.-")
	if len(sanitized) > 63 {
		sanitized = sanitized[:63]
		sanitized = strings.TrimRight(sanitized, "_.-")
	}
	return sanitized
}

func (r *Builder) DomainXML(vmRef ref.Ref, pvcs []*core.PersistentVolumeClaim) (string, error) {
	return "", nil
}
