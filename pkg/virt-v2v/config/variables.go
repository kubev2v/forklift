package config

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

type MountPath string

// Enviroment variables
const (
	EnvLibvirtUrlName                   = "V2V_libvirtURL"
	EnvFingerprintName                  = "V2V_fingerprint"
	EnvInPlaceName                      = "V2V_inPlace"
	EnvExtraArgsName                    = "V2V_extra_args"
	EnvInspectorExtraArgsName           = "V2V_inspector_extra_args"
	EnvNewNameName                      = "V2V_NewName"
	EnvVmNameName                       = "V2V_vmName"
	EnvRootDiskName                     = "V2V_RootDisk"
	EnvStaticIPsName                    = "V2V_staticIPs"
	EnvLinuxMacToIPName                 = "V2V_linuxMacToIP"
	EnvSourceName                       = "V2V_source"
	EnvDiskPathName                     = "V2V_diskPath"
	EnvNbdDisksName                     = "V2V_nbdDisks"
	EnvSecretKeyName                    = "V2V_secretKey"
	EnvLocalMigrationName               = "LOCAL_MIGRATION"
	EnvVirtIoWinLegacyDriversName       = "VIRTIO_WIN"
	EnvHostName                         = "V2V_HOSTNAME"
	EnvNbdeClevis                       = "V2V_NBDE_CLEVIS"
	EnvMultipleIpsPerNicName            = "V2V_multipleIPsPerNic"
	EnvPodNetworkIPv6MACsName           = "V2V_podNetworkIPv6MACs"
	EnvRemoteInspection                 = "V2V_remoteInspection"
	EnvRemoteInspectionDisk             = "V2V_remoteInspectDisk_"
	EnvMemSizeName                      = "V2V_memSize"
	EnvSmpName                          = "V2V_smp"
	EnvVsphereVmwareDriverRemovalName   = "V2V_vsphereVmwareDriverRemoval"
	EnvNutanixDriverRemovalName         = "V2V_nutanixDriverRemoval"
	EnvWindowsRegistryNetworkConfigName = "V2V_windowsRegistryNetworkConfig"
	EnvWaitForGuestRebootName           = "V2V_waitForGuestReboot"
	EnvSelinuxRelabelAtBootName         = "V2V_selinuxRelabelAtBoot"
	EnvSelinuxRelabelExcludeName        = "V2V_selinuxRelabelExclude"
	EnvXfsCompatibilityName             = "V2V_xfsCompatibility"
	EnvXfsRepairIgnoreName              = "V2V_xfsRepairIgnore"
	EnvFstrimName                       = "V2V_fstrim"
	EnvOverlayEnabledName               = "V2V_overlayEnabled"
	EnvExcludeDiskBusAddressesName      = "V2V_excludeDiskBusAddresses"
	EnvSplitVirtCustomizeName           = "V2V_splitVirtCustomize"
)

const (
	OVA     = "ova"
	VSPHERE = "vSphere"
	EC2     = "ec2"
	HYPERV  = "hyperv"
)

// Disk globs
const (
	FS    = "/mnt/disks/disk[0-9]*"
	BLOCK = "/dev/block[0-9]*"
)

// Paths
const (
	V2vOutputDir            = "/var/tmp/v2v"
	InspectionOutputFile    = V2vOutputDir + "/inspection.xml"
	VddkLib                 = "/opt/vmware-vix-disklib-distrib"
	NfcPlugin               = "/opt/nbdkit-nfc-plugin.so"
	NfcPluginBuiltin        = "/usr/lib64/nbdkit/plugins/nbdkit-nfc-plugin.so"
	Luksdir                 = "/etc/luks"
	VddkConfFile            = "/mnt/vddk-conf/vddk-config-file"
	DynamicScriptsMountPath = "/mnt/dynamic_scripts"

	AccessKeyId = "/etc/secret/accessKeyId"
	SecretKey   = "/etc/secret/secretKey"

	V2vInPlaceLibvirtDomain = "/tmp/input.xml"
)

type AppConfig struct {
	// V2V_libvirtURL
	LibvirtUrl string
	// V2V_fingerprint
	Fingerprint string
	// V2V_inPlace
	IsInPlace bool
	// V2V_extra_args
	ExtraArgs []string
	// V2V_inspector_extra_args
	InspectorExtraArgs []string
	// LOCAL_MIGRATION
	IsLocalMigration bool
	// V2V_NewName
	NewVmName string
	// V2V_vmName
	VmName string
	// V2V_RootDisk
	RootDisk string
	// V2V_staticIPs
	StaticIPs string
	// V2V_linuxMacToIP
	LinuxMacToIP string
	// V2V_source
	Source string
	// V2V_diskPath
	DiskPath string
	// V2V_nbdDisks — comma-separated nbd://host:port URIs for copy-appliance input
	NbdDisks []string
	// V2V_secretKey
	SecretKey string
	// V2V_AccessKeyId
	AccessKeyId string
	// V2V_virtIoWinDrivers
	VirtIoWinLegacyDrivers string
	// hostname
	HostName string

	// V2V_remoteInspection
	IsRemoteInspection bool
	// RemoteInspectionDisks
	RemoteInspectionDisks []string
	// V2V_memSize
	MemSize int
	// V2V_smp
	Smp int
	// V2V_vsphereVmwareDriverRemoval
	VsphereVmwareDriverRemoval bool
	// V2V_nutanixDriverRemoval
	NutanixDriverRemoval bool
	// V2V_windowsRegistryNetworkConfig
	WindowsRegistryNetworkConfig bool
	// V2V_waitForGuestReboot — upload first-boot script signaling CONVERSION_DONE on COM1
	WaitForGuestReboot bool
	// V2V_selinuxRelabelAtBoot — defer SELinux relabeling until first guest boot
	SelinuxRelabelAtBoot bool
	// V2V_selinuxRelabelExclude — guest directories excluded from SELinux relabeling
	SelinuxRelabelExclude []string
	// V2V_xfsCompatibility — use XFS-capable virt-v2v; omit --no-fstrim when true
	XfsCompatibility bool
	// V2V_fstrim — omit --no-fstrim so virt-v2v trims guest filesystems,
	// discarding unused blocks (UNMAP) on the destination volumes
	Fstrim bool
	// SupportsNoFstrim is true when the virt-v2v binary supports --no-fstrim
	// (RHEL-only downstream patch. upstream CentOS/Fedora builds lack this flag)
	SupportsNoFstrim bool
	// V2V_overlayEnabled — use qcow2 overlay for in-place conversions (default true)
	OverlayEnabled bool
	// V2V_excludeDiskBusAddresses — comma-separated bus addresses (e.g. "scsi0:1")
	// to exclude from domain XML before positional disk mapping.
	ExcludeDiskBusAddresses string
	// V2V_splitVirtCustomize — run virt-customize after virt-v2v instead of inlining it
	SplitVirtCustomize bool

	// V2V_multipleIPsPerNic
	MultipleIpsPerNicName string
	// V2V_podNetworkIPv6MACs
	PodNetworkIPv6MACs string
	// Paths
	VddkConfFile         string
	InspectionOutputFile string
	Luksdir              string
	NbdeClevis           bool
	DynamicScriptsDir    string
	Workdir              string
	VddkLibDir           string
	NfcPluginPath        string
	LibvirtDomainFile    string
}

func (s *AppConfig) Load() (err error) {
	s.ExtraArgs = s.getExtraArgs()
	s.InspectorExtraArgs = s.getInspectorExtraArgs()
	flag.BoolVar(&s.IsLocalMigration, "local-migration", s.getEnvBool(EnvLocalMigrationName, true), "Migration is in local or remote cluster")
	flag.BoolVar(&s.IsInPlace, "in-place", s.getEnvBool(EnvInPlaceName, false), "Run virt-v2v-in-place on already populated disks")
	flag.BoolVar(&s.OverlayEnabled, "overlay-enabled", s.getEnvBool(EnvOverlayEnabledName, true), "Use qcow2 overlay for in-place conversions")
	flag.BoolVar(&s.SplitVirtCustomize, "split-virt-customize", s.getEnvBool(EnvSplitVirtCustomizeName, false), "Run virt-v2v and virt-customize as separate commands")
	flag.BoolVar(&s.NbdeClevis, "nbde-clevis", s.getEnvBool(EnvNbdeClevis, false), "virt-v2v should unencrypt the disks via clevis client")
	flag.StringVar(&s.Source, "source", os.Getenv(EnvSourceName), "Source of VM ['ova','vSphere']")
	flag.StringVar(&s.LibvirtUrl, "libvirt-url", os.Getenv(EnvLibvirtUrlName), "Libvirt domain to the vSphere")
	flag.StringVar(&s.Fingerprint, "fingerprint", os.Getenv(EnvFingerprintName), "Fingerprint for the vddk")
	flag.StringVar(&s.NewVmName, "new-vm-name", os.Getenv(EnvNewNameName), "Rename the VM in virt-v2v output")
	flag.StringVar(&s.VmName, "vm-name", os.Getenv(EnvVmNameName), "Original VM name")
	flag.StringVar(&s.RootDisk, "root-disk", os.Getenv(EnvRootDiskName), "Specify which disk should be converted (default \"first\")")
	flag.StringVar(&s.StaticIPs, "static-ips", os.Getenv(EnvStaticIPsName), "Preserve static IPs, format <mac:network|bridge|ip:out>_<mac:network|bridge|ip:out>")
	flag.StringVar(&s.LinuxMacToIP, "linux-mac-to-ip", os.Getenv(EnvLinuxMacToIPName), "Additional MAC to IP mappings used only to keep Linux interface names, format <mac:ip:ip>_<mac:ip:ip>")
	flag.StringVar(&s.DiskPath, "disk-path", os.Getenv(EnvDiskPathName), "Path to disk(s) - single for OVA, comma-separated for HyperV")
	flag.StringVar(&s.AccessKeyId, "access-key", AccessKeyId, "Path to the Username for the vSphere")
	flag.StringVar(&s.SecretKey, "secret-key", SecretKey, "Path to the secret to the vSphere")
	flag.StringVar(&s.Luksdir, "luks-dir", Luksdir, "Directory path containing the luks keys")
	flag.StringVar(&s.DynamicScriptsDir, "dynamic-scripts-dir", DynamicScriptsMountPath, "Directory path to specify dynamic scripts which will edit the guest")
	flag.StringVar(&s.Workdir, "work-dir", V2vOutputDir, "Directory path to which the virt-v2v will output the disks and data")
	flag.StringVar(&s.VddkLibDir, "vddk-lib-dir", VddkLib, "Directory path containing the vddk library")
	flag.StringVar(&s.NfcPluginPath, "nfc-plugin", NfcPlugin, "Path to nbdkit-nfc-plugin.so from the init image sidecar")
	flag.StringVar(&s.VddkConfFile, "vddk-conf-file", VddkConfFile, "Path for additional vddk configuration")
	flag.StringVar(&s.InspectionOutputFile, "inspection-output-file", InspectionOutputFile, "Path where the virt-v2v-inspector will output the metadata")
	flag.StringVar(&s.LibvirtDomainFile, "libvirt-domain-file", V2vInPlaceLibvirtDomain, "Path to the libvirt domain used in the in-place conversion")
	flag.StringVar(&s.VirtIoWinLegacyDrivers, "virtio-win-legacy-drivers", os.Getenv(EnvVirtIoWinLegacyDriversName), "Path to the virtio-win legacy drivers ISO")
	flag.StringVar(&s.HostName, "hostname", os.Getenv(EnvHostName), "Hostname of the vm")
	flag.StringVar(&s.MultipleIpsPerNicName, "multiple-ips-per-nic", os.Getenv(EnvMultipleIpsPerNicName), "Multiple IPs per NIC")
	flag.StringVar(&s.PodNetworkIPv6MACs, "pod-network-ipv6-macs", os.Getenv(EnvPodNetworkIPv6MACsName), "Comma-separated MAC addresses for Pod network interfaces needing IPv6 masquerade config")
	flag.StringVar(&s.ExcludeDiskBusAddresses, "exclude-disk-bus-addresses", os.Getenv(EnvExcludeDiskBusAddressesName), "Comma-separated source bus addresses (e.g. scsi0:1) of disks excluded via excludeDisks")
	flag.BoolVar(&s.IsRemoteInspection, "remote-inspection", s.getEnvBool(EnvRemoteInspection, false), "Run virt-v2v-inspection on remote disks")
	flag.IntVar(&s.MemSize, "memsize", s.getEnvInt(EnvMemSizeName, 0), "Amount of memory (in MB) allocated for the conversion appliance")
	flag.IntVar(&s.Smp, "smp", s.getEnvInt(EnvSmpName, 0), "Number of virtual CPUs used for the conversion appliance")
	flag.BoolVar(&s.VsphereVmwareDriverRemoval, "vsphere-vmware-driver-removal", s.getEnvBool(EnvVsphereVmwareDriverRemovalName, false), "Run VMware driver removal scripts during Windows vSphere conversion")
	flag.BoolVar(&s.NutanixDriverRemoval, "nutanix-driver-removal", s.getEnvBool(EnvNutanixDriverRemovalName, false), "Run Nutanix driver removal scripts during Windows Nutanix conversion")
	flag.BoolVar(&s.WindowsRegistryNetworkConfig, "windows-registry-network-config", s.getEnvBool(EnvWindowsRegistryNetworkConfigName, false), "Use registry-based network configuration scripts for Windows static IP setup")
	flag.BoolVar(&s.WaitForGuestReboot, "wait-for-guest-reboot", s.getEnvBool(EnvWaitForGuestRebootName, false), "Inject first-boot script to signal conversion completion on guest serial (COM1)")
	flag.BoolVar(&s.SelinuxRelabelAtBoot, "selinux-relabel-at-boot", s.getEnvBool(EnvSelinuxRelabelAtBootName, false), "Defer SELinux relabeling until the guest's first boot after conversion")
	excludeDirs := stringSliceFlag(s.getSelinuxRelabelExclude())
	flag.Var(&excludeDirs, "selinux-relabel-exclude", "Exclude guest directory from SELinux relabeling (repeatable)")
	flag.BoolVar(&s.XfsCompatibility, "xfs-compatibility", s.getEnvBool(EnvXfsCompatibilityName, false), "XFS compatibility mode: do not pass --no-fstrim to virt-v2v")
	flag.BoolVar(&s.Fstrim, "fstrim", s.getEnvBool(EnvFstrimName, false), "Run fstrim on guest filesystems during conversion (do not pass --no-fstrim to virt-v2v)")
	s.RemoteInspectionDisks = s.getRemoteInspectionDisks()
	s.NbdDisks = s.getNbdDisks()
	flag.Parse()
	s.SelinuxRelabelExclude = []string(excludeDirs)

	s.SupportsNoFstrim = detectNoFstrimSupport("/etc/os-release")

	if s.getEnvBool(EnvXfsRepairIgnoreName, false) {
		const token = "xfs_repair_ignore=1"
		if existing := os.Getenv("LIBGUESTFS_APPEND"); existing != "" {
			_ = os.Setenv("LIBGUESTFS_APPEND", existing+" "+token)
		} else {
			_ = os.Setenv("LIBGUESTFS_APPEND", token)
		}
		fmt.Fprintf(os.Stderr, "xfs_repair ignore enabled (LIBGUESTFS_APPEND += %s)\n", token)
	}

	return s.validate()
}

func (s *AppConfig) IsVsphereMigration() bool {
	return s.Source == VSPHERE
}

func (s *AppConfig) getExtraArgs() []string {
	var extraArgs []string
	if envExtraArgs, found := os.LookupEnv(EnvExtraArgsName); found && envExtraArgs != "" {
		if err := json.Unmarshal([]byte(envExtraArgs), &extraArgs); err != nil {
			return nil
		}
	}
	return extraArgs
}

func (s *AppConfig) getInspectorExtraArgs() []string {
	var extraArgs []string
	if envExtraArgs, found := os.LookupEnv(EnvInspectorExtraArgsName); found && envExtraArgs != "" {
		if err := json.Unmarshal([]byte(envExtraArgs), &extraArgs); err != nil {
			return nil
		}
	}
	return extraArgs
}

func (s *AppConfig) getSelinuxRelabelExclude() []string {
	var dirs []string
	if envDirs, found := os.LookupEnv(EnvSelinuxRelabelExcludeName); found && envDirs != "" {
		if err := json.Unmarshal([]byte(envDirs), &dirs); err != nil {
			return nil
		}
	}
	return dirs
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string {
	return fmt.Sprintf("%v", *s)
}

func (s *stringSliceFlag) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func (s *AppConfig) getRemoteInspectionDisks() []string {
	// Create the array filled with disk keys from env variable
	var keys []string
	for _, envVar := range os.Environ() {
		key, _, ok := strings.Cut(envVar, "=")
		if ok && strings.HasPrefix(key, EnvRemoteInspectionDisk) {
			keys = append(keys, key)
		}
	}

	// Sort the key array
	sort.Slice(keys, func(i, j int) bool {
		si, _ := strconv.Atoi(keys[i][len(EnvRemoteInspectionDisk):])
		sj, _ := strconv.Atoi(keys[j][len(EnvRemoteInspectionDisk):])
		return si < sj
	})

	// Get disk names from array
	disks := make([]string, len(keys))
	for i, key := range keys {
		disks[i] = os.Getenv(key)
	}
	return disks
}

func (s *AppConfig) getNbdDisks() []string {
	raw := os.Getenv(EnvNbdDisksName)
	if raw == "" {
		return nil
	}
	var disks []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			disks = append(disks, part)
		}
	}
	return disks
}

func (s *AppConfig) getEnvInt(name string, def int) int {
	if val, found := os.LookupEnv(name); found {
		parsed, err := strconv.Atoi(val)
		if err == nil {
			return parsed
		}
	}
	return def
}

// Get boolean.
func (s *AppConfig) getEnvBool(name string, def bool) bool {
	if s, found := os.LookupEnv(name); found {
		parsed, err := strconv.ParseBool(s)
		if err == nil {
			return parsed
		}
	}
	return def
}

func (s *AppConfig) envMissingError(env string) error {
	return fmt.Errorf("the env variable '%s' is needed for the migration", env)
}

// detectNoFstrimSupport reads an os-release file and returns true if the
// OS is RHEL, which ships a downstream virt-v2v with --no-fstrim support.
// Upstream builds (CentOS Stream, Fedora) lack this flag.
func detectNoFstrimSupport(osReleasePath string) bool {
	f, err := os.Open(osReleasePath)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if key, val, ok := strings.Cut(line, "="); ok {
			if strings.TrimSpace(key) == "ID" {
				id := strings.Trim(strings.TrimSpace(val), "\"'")
				return id == "rhel"
			}
		}
	}
	return false
}

func (s *AppConfig) validate() error {
	if !s.IsInPlace {
		switch s.Source {
		case OVA, HYPERV:
			if s.DiskPath == "" {
				return s.envMissingError(EnvDiskPathName)
			}
			if s.VmName == "" {
				return s.envMissingError(EnvVmNameName)
			}
		case VSPHERE:
			if s.LibvirtUrl == "" {
				return s.envMissingError(EnvLibvirtUrlName)
			}
			if s.VmName == "" {
				return s.envMissingError(EnvVmNameName)
			}
			if s.SecretKey == "" {
				return s.envMissingError(SecretKey)
			}
			if s.VirtIoWinLegacyDrivers != "" {
				if _, err := os.Stat(s.VirtIoWinLegacyDrivers); os.IsNotExist(err) {
					if unsetErr := os.Unsetenv(EnvVirtIoWinLegacyDriversName); unsetErr != nil {
						return fmt.Errorf("legacy drivers ISO not found at %s and failed to unset %s: %v",
							s.VirtIoWinLegacyDrivers, EnvVirtIoWinLegacyDriversName, unsetErr)
					}
					fmt.Fprintf(os.Stderr, "legacy drivers ISO not found at %s; environment variable %s unset\n",
						s.VirtIoWinLegacyDrivers, EnvVirtIoWinLegacyDriversName)
				}
			} else {
				if _, err := os.Stat(s.SecretKey); os.IsNotExist(err) {
					return err
				}
			}
		default:
			return fmt.Errorf("invalid variable '%s', the valid options are 'ova', 'vSphere', or 'hyperv'", EnvSourceName)
		}
	}
	return nil
}
