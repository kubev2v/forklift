package conversion

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/kubev2v/forklift/pkg/virt-v2v/config"
	"github.com/kubev2v/forklift/pkg/virt-v2v/customize"
	"github.com/kubev2v/forklift/pkg/virt-v2v/utils"
	"libvirt.org/go/libvirt"
	libvirtxml "libvirt.org/go/libvirtxml"
)

type Conversion struct {
	*config.AppConfig
	// Disks to be converted
	Disks []*Disk
	// Used for injecting mock to the builder
	CommandBuilder utils.CommandBuilder

	fileSystem utils.FileSystem
}

func NewConversion(env *config.AppConfig) (*Conversion, error) {
	conversion := Conversion{
		AppConfig:      env,
		CommandBuilder: &utils.CommandBuilderImpl{},
		fileSystem:     &utils.FileSystemImpl{},
	}

	disks, err := conversion.getDisk()
	if err != nil {
		return nil, err
	}
	conversion.Disks = disks

	return &conversion, nil
}

func (c *Conversion) getDisk() ([]*Disk, error) {
	var disks []*Disk
	diskPaths, err := filepath.Glob(config.FS)
	if err != nil {
		return nil, err
	}
	disksBlock, err := filepath.Glob(config.BLOCK)
	if err != nil {
		return nil, err
	}
	diskPaths = append(diskPaths, disksBlock...)
	for _, path := range diskPaths {
		disk, err := NewDisk(c.AppConfig, path)
		if err != nil {
			return nil, err
		}
		disks = append(disks, disk)
	}
	return disks, nil
}

// addCommonArgs adds v2v arguments which are shared between all virt-v2v commands
// (virt-v2v, virt-v2v-in-place, and virt-v2v-inspector)
func (c *Conversion) addCommonArgs(cmd utils.CommandBuilder) error {
	// Allow specifying which disk should be the bootable disk
	if c.RootDisk != "" {
		cmd.AddArg("--root", c.RootDisk)
	} else {
		cmd.AddArg("--root", "first")
	}

	if c.MemSize > 0 {
		cmd.AddArg("--memsize", fmt.Sprintf("%d", c.MemSize))
	}
	if c.Smp > 0 {
		cmd.AddArg("--smp", fmt.Sprintf("%d", c.Smp))
	}

	// Add the mapping to the virt-v2v, used mainly in the windows when migrating VMs with static IP.
	// When V2V_macRemap is set, rewrite --mac keys to the regenerated MACs so virt-v2v's
	// built-in network-configure matches the live adapters (MTV complementary scripts
	// already remap via customize).
	if c.StaticIPs != "" {
		for _, mac := range strings.Split(remapStaticIPs(c.StaticIPs, c.MacRemap), "_") {
			cmd.AddArg("--mac", mac)
		}
	}
	if c.NbdeClevis {
		cmd.AddArgs("--key", "all:clevis")
	} else if c.Luksdir != "" {
		// Adds LUKS keys, if they exist
		err := utils.AddLUKSKeys(c.fileSystem, cmd, c.Luksdir)
		if err != nil {
			return fmt.Errorf("error adding LUKS keys: %v", err)
		}
	}
	return nil
}

// addConversionExtraArgs adds extra args that apply ONLY to virt-v2v and virt-v2v-in-place
func (c *Conversion) addConversionExtraArgs(cmd utils.CommandBuilder) {
	if c.SelinuxRelabelAtBoot {
		cmd.AddFlag("--selinux-relabel-at-boot")
	}
	for _, dir := range c.SelinuxRelabelExclude {
		cmd.AddArg("--selinux-relabel-exclude", dir)
	}
	if c.ExtraArgs != nil {
		cmd.AddExtraArgs(c.ExtraArgs...)
	}
}

// addInspectorExtraArgs adds extra args that apply ONLY to virt-v2v-inspector
func (c *Conversion) addInspectorExtraArgs(cmd utils.CommandBuilder) {
	if c.InspectorExtraArgs != nil {
		cmd.AddExtraArgs(c.InspectorExtraArgs...)
	}
}

// addNoFstrimUnlessRequested passes --no-fstrim when the binary supports it
// and neither XFS compatibility mode nor an explicit fstrim request is set.
// Omitting the flag lets virt-v2v trim guest filesystems, discarding unused
// blocks (UNMAP) on the destination volumes — the way to reclaim space on
// copy methods that copy every block (XCOPY offload). The --no-fstrim flag
// is a RHEL-only downstream patch. upstream virt-v2v (CentOS/Fedora) lacks it.
func (c *Conversion) addNoFstrimUnlessRequested(cmd utils.CommandBuilder) {
	if !c.XfsCompatibility && !c.Fstrim && c.SupportsNoFstrim {
		cmd.AddFlag("--no-fstrim")
	}
}

// RunInputInspection inspects an OVA or HyperV source before virt-v2v writes the output disks.
func (c *Conversion) RunInputInspection() error {
	cmd := c.CommandBuilder.New("virt-v2v-inspector").
		AddFlag("-v").
		AddFlag("-x").
		AddArg("-O", c.InspectionOutputFile)
	switch c.Source {
	case config.OVA:
		cmd.AddArg("-i", "ova")
		if err := c.addCommonArgs(cmd); err != nil {
			return err
		}
	case config.HYPERV:
		cmd.AddArg("-i", "disk")
		if err := c.addCommonArgs(cmd); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported migration source: %s", c.Source)
	}
	c.addNoFstrimUnlessRequested(cmd)
	c.addInspectorExtraArgs(cmd)
	switch c.Source {
	case config.OVA:
		cmd.AddPositional(c.DiskPath)
	case config.HYPERV:
		if err := c.addVirtV2vHyperVGuestArgs(cmd); err != nil {
			return err
		}
	}
	v2vCmd := cmd.Build()
	v2vCmd.SetStdout(os.Stdout)
	v2vCmd.SetStderr(os.Stderr)
	return v2vCmd.Run()
}

func (c *Conversion) RunVirtV2VInspection() error {
	v2vCmdBuilder := c.CommandBuilder.New("virt-v2v-inspector").
		AddFlag("-v").
		AddFlag("-x").
		AddArg("-if", "raw").
		AddArg("-i", "disk").
		AddArg("-O", c.InspectionOutputFile)
	if err := c.addCommonArgs(v2vCmdBuilder); err != nil {
		return err
	}
	c.addNoFstrimUnlessRequested(v2vCmdBuilder)
	c.addInspectorExtraArgs(v2vCmdBuilder)
	for _, disk := range c.Disks {
		v2vCmdBuilder.AddPositional(disk.Link)
	}
	v2vCmd := v2vCmdBuilder.Build()
	v2vCmd.SetStdout(os.Stdout)
	v2vCmd.SetStderr(os.Stderr)
	return v2vCmd.Run()
}

func (c *Conversion) RunVirtV2vInPlace(osinfo *utils.InspectionOS) error {
	v2vCmdBuilder := c.CommandBuilder.New("virt-v2v-in-place").
		AddFlag("-v").
		AddFlag("-x").
		AddArg("-i", "libvirtxml")
	err := c.addCommonArgs(v2vCmdBuilder)
	if err != nil {
		return err
	}
	c.addNoFstrimUnlessRequested(v2vCmdBuilder)
	c.addConversionExtraArgs(v2vCmdBuilder)
	if osinfo != nil {
		if err := customize.NewCustomize(c.AppConfig, nil, *osinfo).AppendConversionArgs(v2vCmdBuilder); err != nil {
			return err
		}
	}
	v2vCmdBuilder.AddPositional(c.LibvirtDomainFile)
	v2vCmd := v2vCmdBuilder.Build()
	v2vCmd.SetStdout(os.Stdout)
	v2vCmd.SetStderr(os.Stderr)
	return v2vCmd.Run()
}

// RunVirtV2vInPlaceDisk runs virt-v2v-in-place using disk mode (-i disk).
// This is used for providers like EC2 that don't have libvirt and where
// the disks are already populated and mounted as block devices or files.
func (c *Conversion) RunVirtV2vInPlaceDisk(osinfo *utils.InspectionOS) error {
	if len(c.Disks) == 0 {
		return fmt.Errorf("no disks found for in-place conversion")
	}

	v2vCmdBuilder := c.CommandBuilder.New("virt-v2v-in-place").
		AddFlag("-v").
		AddFlag("-x").
		AddArg("-i", "disk")

	err := c.addCommonArgs(v2vCmdBuilder)
	if err != nil {
		return err
	}
	c.addNoFstrimUnlessRequested(v2vCmdBuilder)
	c.addConversionExtraArgs(v2vCmdBuilder)
	if osinfo != nil {
		if err := customize.NewCustomize(c.AppConfig, nil, *osinfo).AppendConversionArgs(v2vCmdBuilder); err != nil {
			return err
		}
	}

	// Add all disks as positional arguments
	for _, disk := range c.Disks {
		v2vCmdBuilder.AddPositional(disk.Link)
	}

	v2vCmd := v2vCmdBuilder.Build()
	v2vCmd.SetStdout(os.Stdout)
	v2vCmd.SetStderr(os.Stderr)
	return v2vCmd.Run()
}

func (c *Conversion) addVirtV2vArgs(cmd utils.CommandBuilder, osinfo *utils.InspectionOS) error {
	if err := c.addVirtV2vArgsExceptGuest(cmd); err != nil {
		return err
	}
	if osinfo != nil {
		if err := customize.NewCustomize(c.AppConfig, nil, *osinfo).AppendConversionArgs(cmd); err != nil {
			return err
		}
	}
	return c.addVirtV2vGuestArgs(cmd)
}

func (c *Conversion) addVirtV2vArgsExceptGuest(cmd utils.CommandBuilder) error {
	outputName := c.NewVmName
	// HyperV uses -i disk, so virt-v2v derives -on from the input filename
	if outputName == "" && c.Source == config.HYPERV {
		outputName = c.VmName
	}
	cmd.AddFlag("-v").
		AddFlag("-x").
		AddArg("-o", "kubevirt").
		AddArg("-os", c.Workdir).
		AddArg("-on", outputName)
	c.addConversionExtraArgs(cmd)
	switch c.Source {
	case config.VSPHERE:
		if len(c.NbdDisks) > 0 {
			return c.addVirtV2vNbdLibvirtConnectionArgs(cmd)
		}
		return c.addVirtV2vVsphereConnectionArgs(cmd)
	case config.OVA:
		cmd.AddArg("-i", "ova")
		return nil
	case config.HYPERV:
		cmd.AddArg("-i", "disk")
		return c.addCommonArgs(cmd)
	default:
		return fmt.Errorf("unsupported migration source: %s", c.Source)
	}
}

func (c *Conversion) addVirtV2vGuestArgs(cmd utils.CommandBuilder) error {
	switch c.Source {
	case config.VSPHERE:
		if len(c.NbdDisks) > 0 {
			cmd.AddPositional(c.LibvirtDomainFile)
			return nil
		}
		cmd.AddPositional("--")
		cmd.AddPositional(c.VmName)
	case config.OVA:
		cmd.AddPositional(c.DiskPath)
	case config.HYPERV:
		return c.addVirtV2vHyperVGuestArgs(cmd)
	default:
		return fmt.Errorf("unsupported migration source: %s", c.Source)
	}
	return nil
}

func (c *Conversion) addVirtV2vVsphereConnectionArgs(cmd utils.CommandBuilder) error {
	cmd.AddArg("-i", "libvirt").
		AddArg("-ic", c.LibvirtUrl).
		AddArg("-ip", c.SecretKey).
		AddArg("--hostname", c.HostName)

	if err := c.addCommonArgs(cmd); err != nil {
		return err
	}
	if c.addVsphereInputTransport(cmd) == vsphereTransportVddk {
		if _, err := os.Stat(c.VddkConfFile); !errors.Is(err, os.ErrNotExist) && len(c.ExtraArgs) == 0 {
			cmd.AddArg("-io", fmt.Sprintf("vddk-config=%s", c.VddkConfFile))
		}
	}
	return nil
}

func (c *Conversion) addVirtV2vNbdLibvirtConnectionArgs(cmd utils.CommandBuilder) error {
	domainXML, err := c.fetchDomainXML()
	if err != nil {
		return err
	}
	domainXML, err = c.updateDiskSourcesToNbd(domainXML)
	if err != nil {
		return err
	}
	if err := os.WriteFile(c.LibvirtDomainFile, []byte(domainXML), 0644); err != nil {
		return fmt.Errorf("write nbd domain XML: %w", err)
	}
	cmd.AddArg("-i", "libvirtxml")
	for _, u := range c.NbdDisks {
		if strings.HasPrefix(u, "nbds://") {
			cmd.AddArg("-io", "nbd-tls-certificates=/etc/secret")
			break
		}
	}
	return c.addCommonArgs(cmd)
}

// addVirtV2vVsphereInspectionConnectionArgs adds vSphere inspector options without
// conversion extra args or the guest positional.
func (c *Conversion) addVirtV2vVsphereInspectionConnectionArgs(cmd utils.CommandBuilder) error {
	cmd.AddArg("-i", "libvirt").
		AddArg("-ic", c.LibvirtUrl).
		AddArg("-ip", c.SecretKey)

	if err := c.addCommonArgs(cmd); err != nil {
		return err
	}
	if c.addVsphereInputTransport(cmd) == vsphereTransportVddk {
		if _, err := os.Stat(c.VddkConfFile); !errors.Is(err, os.ErrNotExist) {
			cmd.AddArg("-io", fmt.Sprintf("vddk-config=%s", c.VddkConfFile))
		}
	}
	c.addNoFstrimUnlessRequested(cmd)
	return nil
}

func (c *Conversion) addVirtV2vHyperVGuestArgs(cmd utils.CommandBuilder) error {
	var addedDisks int
	for _, diskPath := range strings.Split(c.DiskPath, ",") {
		diskPath = strings.TrimSpace(diskPath)
		if diskPath != "" {
			cmd.AddPositional(diskPath)
			addedDisks++
		}
	}
	if addedDisks == 0 {
		return fmt.Errorf("no valid disk paths provided for HyperV conversion")
	}
	return nil
}

// RunVirtV2v runs virt-v2v cold migration. When osinfo is non-nil, virt-customize
// options are appended inline (vSphere pre-inspection flow).
func (c *Conversion) RunVirtV2v(osinfo *utils.InspectionOS) error {
	v2vCmdBuilder := c.CommandBuilder.New("virt-v2v")
	if err := c.addVirtV2vArgs(v2vCmdBuilder, osinfo); err != nil {
		return err
	}
	return c.runVirtV2vWithMonitor(v2vCmdBuilder)
}

func (c *Conversion) runVirtV2vWithMonitor(v2vCmdBuilder utils.CommandBuilder) error {
	v2vCmd := v2vCmdBuilder.Build()
	// The virt-v2v-monitor reads the virt-v2v stdout and processes it and exposes the progress of the migration.
	monitorCmd := c.CommandBuilder.New("/usr/local/bin/virt-v2v-monitor").Build()
	monitorCmd.SetStdout(os.Stdout)
	monitorCmd.SetStderr(os.Stderr)

	pipe, writer := io.Pipe()
	monitorCmd.SetStdin(pipe)
	stdoutCapture := newCaptureWriter(writer, virtV2vCaptureLimit)
	stderrCapture := newCaptureWriter(writer, virtV2vCaptureLimit)
	v2vCmd.SetStdout(stdoutCapture)
	v2vCmd.SetStderr(stderrCapture)
	defer func() { _ = writer.Close() }()

	if err := monitorCmd.Start(); err != nil {
		fmt.Printf("Error executing monitor command: %v\n", err)
		return err
	}
	v2vErr := v2vCmd.Run()
	if closeErr := writer.Close(); closeErr != nil {
		fmt.Printf("Error closing virt-v2v monitor pipe: %v\n", closeErr)
	}
	monitorErr := monitorCmd.Wait()
	if v2vErr != nil {
		c.writeTerminationFailure(stdoutCapture.Bytes(), stderrCapture.Bytes())
		fmt.Printf("Error executing v2v command: %v\n", v2vErr)
		return fmt.Errorf("run virt-v2v: %w", v2vErr)
	}

	if monitorErr != nil {
		fmt.Printf("Error waiting for virt-v2v-monitor to finish: %v\n", monitorErr)
		return fmt.Errorf("wait for virt-v2v-monitor: %w", monitorErr)
	}

	return nil
}

func (c *Conversion) RunCustomize(inspection utils.InspectionV2V) error {
	if len(c.Disks) == 0 {
		return fmt.Errorf("no disks found for customization")
	}
	// virt-customize only needs the OS disk to inject firstboot scripts. Adding
	// the other disks takes a write lock, which fails while nbdkit still holds
	// one on a shared disk.
	idx := customizeDiskIndex(c.RootDisk, inspection)
	if idx < 0 || idx >= len(c.Disks) {
		idx = 0
	}
	custom := customize.NewCustomize(c.AppConfig, []string{c.Disks[idx].Link}, inspection.OS)
	return custom.Run()
}

// customizeDiskIndex picks which disk to --add for virt-customize.
// Prefers plan RootDisk, then inspection <root>, then boot-order 1.
// Returns -1 when none of those resolve.
func customizeDiskIndex(rootDisk string, inspection utils.InspectionV2V) int {
	if n := rootDiskIndex(rootDisk); n >= 0 {
		return n
	}
	if n := rootDiskIndex(inspection.OS.Root); n >= 0 {
		return n
	}
	return inspection.BootDiskIndex()
}

// rootDiskIndex maps a device string such as /dev/sdb, /dev/sdb2, or
// /dev/sdaa2 to a zero-based disk index (inverse of Disk.genName).
// Returns -1 for anything else, including the "first" keyword.
func rootDiskIndex(device string) int {
	const prefix = "/dev/sd"
	if !strings.HasPrefix(device, prefix) || len(device) <= len(prefix) {
		return -1
	}
	suffix := device[len(prefix):]
	// Drop trailing partition digits so sdb2 → sdb and sdaa2 → sdaa.
	end := len(suffix)
	for end > 0 && suffix[end-1] >= '0' && suffix[end-1] <= '9' {
		end--
	}
	letters := suffix[:end]
	if len(letters) == 0 {
		return -1
	}
	n := 0
	for i := 0; i < len(letters); i++ {
		letter := letters[i]
		if letter < 'a' || letter > 'z' {
			return -1
		}
		n = n*LettersLength + int(letter-'a'+1)
	}
	return n - 1
}

func (c *Conversion) RunRemoteV2vInspection() error {
	v2vCmdBuilder := c.CommandBuilder.New("virt-v2v-inspector").
		AddFlag("-v").
		AddFlag("-x")

	if err := c.addVirtV2vRemoteInspectionArgs(v2vCmdBuilder); err != nil {
		return err
	}

	if err := c.addVirtV2vVsphereInspectionConnectionArgs(v2vCmdBuilder); err != nil {
		return err
	}
	c.addInspectorExtraArgs(v2vCmdBuilder)
	v2vCmdBuilder.AddPositional("--")
	v2vCmdBuilder.AddPositional(c.VmName)

	v2vCmd := v2vCmdBuilder.Build()
	v2vCmd.SetStdout(os.Stdout)
	v2vCmd.SetStderr(os.Stderr)
	return v2vCmd.Run()
}

type vsphereTransport string

const (
	vsphereTransportVddk vsphereTransport = "vddk"
	vsphereTransportNfc  vsphereTransport = "nfc"
)

func (t vsphereTransport) String() string { return string(t) }

func (c *Conversion) vsphereInputTransport() vsphereTransport {
	if info, err := os.Stat(c.VddkLibDir); err == nil && info.IsDir() {
		return vsphereTransportVddk
	}
	if c.NfcPluginPath != "" {
		if _, err := os.Stat(c.NfcPluginPath); err == nil {
			return vsphereTransportNfc
		}
	}
	if _, err := os.Stat(config.NfcPluginBuiltin); err == nil {
		return vsphereTransportNfc
	}
	return ""
}

func (c *Conversion) addVsphereInputTransport(cmd utils.CommandBuilder) vsphereTransport {
	t := c.vsphereInputTransport()
	switch t {
	case vsphereTransportVddk:
		cmd.AddArg("-it", t.String())
		cmd.AddArg("-io", fmt.Sprintf("vddk-libdir=%s", c.VddkLibDir))
		cmd.AddArg("-io", fmt.Sprintf("vddk-thumbprint=%s", c.Fingerprint))
	case vsphereTransportNfc:
		cmd.AddArg("-it", t.String())
		cmd.AddArg("-io", fmt.Sprintf("nfc-thumbprint=%s", c.Fingerprint))
	}
	return t
}

func (c *Conversion) addVirtV2vRemoteInspectionArgs(cmd utils.CommandBuilder) error {
	if len(c.RemoteInspectionDisks) == 0 {
		return fmt.Errorf("no remote disks were supplied")
	}
	fileKey := "vddk-file"
	if c.vsphereInputTransport() == vsphereTransportNfc {
		fileKey = "nfc-file"
	}
	for _, disk := range c.RemoteInspectionDisks {
		cmd.AddArg("-io", fmt.Sprintf("%s=%s", fileKey, disk))
	}
	return nil
}

// GetDomainXML retrieves the domain XML from libvirt and rewrites disk sources
// to local paths for in-place conversion.
func (c *Conversion) GetDomainXML() (string, error) {
	domainXML, err := c.fetchDomainXML()
	if err != nil {
		return "", err
	}
	modifiedXML, err := c.UpdateDiskPaths(domainXML)
	if err != nil {
		return "", fmt.Errorf("failed to update disk paths in domain XML: %w", err)
	}
	return modifiedXML, nil
}

// fetchDomainXML retrieves the source VM domain XML from libvirt (vSphere).
func (c *Conversion) fetchDomainXML() (string, error) {
	libvirtURL, err := url.Parse(c.LibvirtUrl)
	if err != nil {
		return "", fmt.Errorf("failed to parse libvirt URL: %w", err)
	}

	usernameData, err := os.ReadFile(c.AccessKeyId)
	if err != nil {
		return "", fmt.Errorf("failed to read username from secret: %w", err)
	}
	username := string(usernameData)

	passwordData, err := os.ReadFile(c.SecretKey)
	if err != nil {
		return "", fmt.Errorf("failed to read password from secret: %w", err)
	}
	password := string(passwordData)

	auth := &libvirt.ConnectAuth{
		CredType: []libvirt.ConnectCredentialType{
			libvirt.CRED_AUTHNAME,
			libvirt.CRED_PASSPHRASE,
		},
		Callback: func(creds []*libvirt.ConnectCredential) {
			for _, cred := range creds {
				switch cred.Type {
				case libvirt.CRED_AUTHNAME:
					cred.Result = username
					cred.ResultLen = len(username)
				case libvirt.CRED_PASSPHRASE:
					cred.Result = password
					cred.ResultLen = len(password)
				}
			}
		},
	}

	conn, err := libvirt.NewConnectWithAuth(libvirtURL.String(), auth, 0)
	if err != nil {
		return "", err
	}
	defer func() { _, _ = conn.Close() }()

	domain, err := conn.LookupDomainByName(c.VmName)
	if err != nil {
		return "", fmt.Errorf("failed to lookup domain %s: %w", c.VmName, err)
	}
	defer func() {
		if err := domain.Free(); err != nil {
			fmt.Printf("Failed to free libvirt domain: %s", err)
		}
	}()

	domainXML, err := domain.GetXMLDesc(0)
	if err != nil {
		return "", fmt.Errorf("failed to get domain XML: %w", err)
	}
	return domainXML, nil
}

func updateDiskSource(disk *libvirtxml.DomainDisk, path string) bool {
	if disk.Source == nil {
		return false
	}

	switch {
	case disk.Source.File != nil:
		disk.Source.File.File = path
	case disk.Source.Block != nil:
		disk.Source.Block.Dev = path
	default:
		return false
	}
	return true
}

// diskBusAddress returns the bus address (e.g. "scsi0:1") from domain XML disk attributes, or "" if incomplete.
func diskBusAddress(disk libvirtxml.DomainDisk) string {
	if disk.Target == nil || disk.Target.Bus == "" {
		return ""
	}
	if disk.Address == nil || disk.Address.Drive == nil {
		return ""
	}
	drive := disk.Address.Drive
	if drive.Controller == nil || drive.Unit == nil {
		return ""
	}
	return strings.ToLower(fmt.Sprintf("%s%d:%d", disk.Target.Bus, *drive.Controller, *drive.Unit))
}

// parseExcludeDiskBusAddresses turns the comma-separated ExcludeDiskBusAddresses
// config value into a lookup set.
func parseExcludeDiskBusAddresses(raw string) map[string]struct{} {
	excluded := map[string]struct{}{}
	for _, bus := range strings.Split(raw, ",") {
		bus = strings.ToLower(strings.TrimSpace(bus))
		if bus != "" {
			excluded[bus] = struct{}{}
		}
	}
	return excluded
}

// modify the domain XML to use the local disk paths for in-place conversions.
func (c *Conversion) UpdateDiskPaths(domainXML string) (string, error) {
	fmt.Printf("Updating disk paths: found %d disks\n", len(c.Disks))
	domain := &libvirtxml.Domain{}
	err := domain.Unmarshal(domainXML)
	if err != nil {
		return "", fmt.Errorf("failed to parse domain XML: %w", err)
	}
	excludedBuses := parseExcludeDiskBusAddresses(c.ExcludeDiskBusAddresses)
	updatedDisks := []libvirtxml.DomainDisk{}
	diskIdx := 0
	for _, disk := range domain.Devices.Disks {
		if disk.Device == "cdrom" {
			continue
		}
		if bus := diskBusAddress(disk); bus != "" {
			if _, isExcluded := excludedBuses[bus]; isExcluded {
				fmt.Printf("Skipping excluded disk %s from domain XML\n", bus)
				continue
			}
		} else if len(excludedBuses) > 0 {
			fmt.Println("WARNING: cannot determine bus address for disk. cannot verify exclusion")
		}
		if diskIdx >= len(c.Disks) {
			fmt.Printf("WARNING: disk %d in domain XML but only %d disks available\n", diskIdx, len(c.Disks))
			break
		}
		newPath := c.Disks[diskIdx].Link
		if updated := updateDiskSource(&disk, newPath); updated {
			disk.Driver = &libvirtxml.DomainDiskDriver{
				Name: "qemu",
				Type: "qcow2",
			}
			updatedDisks = append(updatedDisks, disk)
		}
		diskIdx++
	}
	domain.Devices.Disks = updatedDisks

	modifiedXML, err := domain.Marshal()
	if err != nil {
		return "", fmt.Errorf("failed to marshal modified domain XML: %w", err)
	}
	return modifiedXML, nil
}

// updateDiskSourcesToNbd rewrites domain disks to NBD exports.
func (c *Conversion) updateDiskSourcesToNbd(domainXML string) (string, error) {
	if len(c.NbdDisks) == 0 {
		return "", fmt.Errorf("no NBD disks configured")
	}
	domain := &libvirtxml.Domain{}
	if err := domain.Unmarshal(domainXML); err != nil {
		return "", fmt.Errorf("failed to parse domain XML: %w", err)
	}
	if domain.Devices == nil {
		return "", fmt.Errorf("domain XML has no devices")
	}
	updatedDisks := []libvirtxml.DomainDisk{}
	diskIdx := 0
	for _, disk := range domain.Devices.Disks {
		if disk.Device == "cdrom" {
			continue
		}
		if diskIdx >= len(c.NbdDisks) {
			return "", fmt.Errorf("domain has more disks than NBD exports (%d)", len(c.NbdDisks))
		}
		u, err := url.Parse(c.NbdDisks[diskIdx])
		if err != nil {
			return "", fmt.Errorf("parse nbd URI %q: %w", c.NbdDisks[diskIdx], err)
		}
		if (u.Scheme != "nbd" && u.Scheme != "nbds") || u.Hostname() == "" || u.Port() == "" {
			return "", fmt.Errorf("nbd URI %q must be nbd[s]://host:port", c.NbdDisks[diskIdx])
		}
		disk.Source = &libvirtxml.DomainDiskSource{
			Network: &libvirtxml.DomainDiskSourceNetwork{
				Protocol: "nbd",
				Hosts: []libvirtxml.DomainDiskSourceHost{{
					Name: u.Hostname(),
					Port: u.Port(),
				}},
			},
		}
		disk.Driver = &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "raw"}
		updatedDisks = append(updatedDisks, disk)
		diskIdx++
	}
	if diskIdx != len(c.NbdDisks) {
		return "", fmt.Errorf("NBD exports (%d) do not match domain disks (%d)", len(c.NbdDisks), diskIdx)
	}
	domain.Devices.Disks = updatedDisks
	modifiedXML, err := domain.Marshal()
	if err != nil {
		return "", fmt.Errorf("failed to marshal modified domain XML: %w", err)
	}
	return modifiedXML, nil
}

// remapStaticIPs rewrites MAC prefixes in V2V_staticIPs segments using V2V_macRemap
// (old=new pairs). Segments without a matching remap are left unchanged.
func remapStaticIPs(staticIPs, macRemap string) string {
	if staticIPs == "" || macRemap == "" {
		return staticIPs
	}
	remap := map[string]string{}
	for _, part := range strings.Split(macRemap, ",") {
		old, neu, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || old == "" || neu == "" {
			continue
		}
		remap[strings.ToLower(strings.TrimSpace(old))] = strings.ToLower(strings.TrimSpace(neu))
	}
	if len(remap) == 0 {
		return staticIPs
	}
	var out []string
	for _, segment := range strings.Split(staticIPs, "_") {
		mac, rest, ok := strings.Cut(segment, ":ip:")
		if !ok {
			out = append(out, segment)
			continue
		}
		if neu, hit := remap[strings.ToLower(mac)]; hit {
			out = append(out, neu+":ip:"+rest)
			continue
		}
		out = append(out, segment)
	}
	return strings.Join(out, "_")
}
