package customize

import (
	"bytes"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"text/template"

	"github.com/kubev2v/forklift/pkg/virt-v2v/config"
	"github.com/kubev2v/forklift/pkg/virt-v2v/utils"
)

const (
	WinFirstbootPath        = "/Program Files/Guestfs/Firstboot"
	WinFirstbootScriptsPath = "/Program Files/Guestfs/Firstboot/scripts"
	WindowsDynamicRegex     = `^([0-9]+_win_firstboot(([\w\-]*).ps1))$`
	LinuxDynamicRegex       = `^([0-9]+_linux_(run|firstboot)(([\w\-]*).sh))$`
	ShellSuffix             = ".sh"
	UploadCmd               = "--upload"
	RunCmd                  = "--run"
	FirstbootCmd            = "--firstboot"
)

const vsphereVmwareCleanupScript = "9100_cleanup_vmware.ps1"
const vsphereVmwareVerifyScript = "verify_vmware_cleanup.ps1"
const nutanixCleanupScript = "9200_cleanup_nutanix.ps1"

const qemuGAInstallScript = "5001_win_firstboot_qemu_ga_install.ps1"

//go:embed scripts
var scriptFS embed.FS

type Customize struct {
	disks           []string
	operatingSystem utils.InspectionOS
	appConfig       *config.AppConfig
	// Used for injecting mock to the builder
	commandBuilder     utils.CommandBuilder
	fileSystem         utils.FileSystem
	embeddedFileSystem EmbedTool
}

type IPConfig struct {
	MAC string
	IPs []IPEntry
}

type IPEntry struct {
	IP           string
	Gateway      string
	PrefixLength string
	DNS          []string
}

type ScriptMatch struct {
	Path   string
	Groups []string
}

func formatIPs(ips []IPEntry) string {
	var b strings.Builder
	b.WriteString("(\n")
	for i, ip := range ips {
		fmt.Fprintf(&b, "    @{ IPAddress = '%s'; Gateway = '%s'; PrefixLength = %s }", ip.IP, ip.Gateway, ip.PrefixLength)
		if i < len(ips)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString(")")
	return b.String()
}

func formatDNS(dns []string) string {
	var b strings.Builder
	b.WriteString("(\n")

	// Filter out blank/empty DNS entries
	var validDNS []string
	for _, ip := range dns {
		trimmed := strings.TrimSpace(ip)
		if trimmed != "" {
			validDNS = append(validDNS, trimmed)
		}
	}

	for i, ip := range validDNS {
		fmt.Fprintf(&b, "'%s'", ip)
		if i < len(validDNS)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString(")")
	return b.String()
}

func NewCustomize(cfg *config.AppConfig, disks []string, operatingSystem utils.InspectionOS) *Customize {
	return &Customize{
		appConfig:          cfg,
		disks:              disks,
		operatingSystem:    operatingSystem,
		commandBuilder:     &utils.CommandBuilderImpl{},
		fileSystem:         &utils.FileSystemImpl{},
		embeddedFileSystem: &EmbedToolImpl{Filesystem: &scriptFS},
	}
}

func (c *Customize) Run() (err error) {
	fmt.Printf("Customizing disks '%s'\n", c.disks)
	if err = c.embeddedFileSystem.CreateFilesFromFS(c.appConfig.Workdir); err != nil {
		return fmt.Errorf("failed to create files from filesystem: %w", err)
	}

	if c.operatingSystem.IsWindows() {
		err = c.runWindowsCustomize()
		if err != nil {
			fmt.Println("Error customizing disk image:", err)
			return err
		}
	}

	if !c.operatingSystem.IsWindows() {
		err = c.runLinuxCustomize()
		if err != nil {
			fmt.Println("Error customizing disk image:", err)
			return err
		}
	}
	return nil
}

// customizeWindows customizes a windows disk image by uploading scripts.
//
// The function writes two bash scripts to the specified local tmp directory,
// uploads them to the disk image using `virt-customize`.
//
// Arguments:
//   - disks ([]string): The list of disk paths which should be customized
//
// Returns:
//   - error: An error if something goes wrong during the process, or nil if successful.
func (c *Customize) runWindowsCustomize() error {
	cmdBuilder := c.commandBuilder.New("virt-customize")
	cmdBuilder.AddFlag("--verbose")
	cmdBuilder.AddArg("--format", "raw")

	if err := c.appendWindowsCustomizeArgs(cmdBuilder); err != nil {
		return fmt.Errorf("failed to append Windows virt-customize args: %w", err)
	}

	c.addDisksToCustomize(cmdBuilder)
	return c.runCmd(cmdBuilder)
}

func (c *Customize) appendWindowsCustomizeArgs(cmdBuilder utils.CommandBuilder) error {
	if _, err := c.fileSystem.Stat(c.appConfig.DynamicScriptsDir); !os.IsNotExist(err) {
		fmt.Println("Adding windows dynamic scripts")
		if err := c.addWinDynamicScripts(cmdBuilder, c.appConfig.DynamicScriptsDir); err != nil {
			return err
		}
	}

	if c.appConfig.VsphereVmwareDriverRemoval && c.appConfig.IsVsphereMigration() {
		fmt.Println("Adding vSphere VMware driver removal scripts")
		c.addVsphereVmwareDriverRemoval(cmdBuilder)
	}

	if c.appConfig.NutanixDriverRemoval {
		fmt.Println("Adding Nutanix driver removal scripts")
		c.addNutanixDriverRemoval(cmdBuilder)
	}

	return c.addWinFirstbootScripts(cmdBuilder)
}

// addDisksToCustomize appends disk arguments to extraArgs
func (c *Customize) addDisksToCustomize(cmdBuilder utils.CommandBuilder) {
	for _, disk := range c.disks {
		cmdBuilder.AddArg("--add", disk)
	}
}

// parseMacRemap parses V2V_macRemap "old=new,old2=new2" into a map keyed by
// lower-case colon or dash normalized forms of the old MAC.
func parseMacRemap(macRemap string) map[string]string {
	if macRemap == "" {
		return nil
	}
	out := make(map[string]string)
	for _, part := range strings.Split(macRemap, ",") {
		part = strings.TrimSpace(part)
		old, neu, ok := strings.Cut(part, "=")
		if !ok || old == "" || neu == "" {
			continue
		}
		old = strings.ToLower(strings.TrimSpace(old))
		neu = strings.ToLower(strings.TrimSpace(neu))
		out[old] = neu
		out[strings.ReplaceAll(old, ":", "-")] = strings.ReplaceAll(neu, ":", "-")
		out[strings.ReplaceAll(old, "-", ":")] = strings.ReplaceAll(neu, "-", ":")
	}
	return out
}

// applyMacRemapToConfigs replaces config MAC keys with regenerated MACs when present in remap.
func applyMacRemapToConfigs(configs []IPConfig, remap map[string]string) []IPConfig {
	if len(remap) == 0 {
		return configs
	}
	for i := range configs {
		mac := strings.ToLower(configs[i].MAC)
		if neu, ok := remap[mac]; ok {
			configs[i].MAC = neu
			continue
		}
		if neu, ok := remap[strings.ReplaceAll(mac, "-", ":")]; ok {
			configs[i].MAC = strings.ReplaceAll(neu, ":", "-")
		}
	}
	return configs
}

// parseStaticIPConfigs parses the encoded V2V_staticIPs transport string
// into typed []IPConfig grouped by MAC. Each MAC:ip:IP,GW,PREFIX[,DNS...]
// segment becomes an IPEntry under its MAC.
func parseStaticIPConfigs(staticIPs string) []IPConfig {
	segments := strings.Split(staticIPs, "_")
	macMap := map[string][]IPEntry{}
	var macOrder []string

	for _, segment := range segments {
		parts := strings.SplitN(segment, ":ip:", 2)
		if len(parts) != 2 {
			continue
		}
		mac := strings.ReplaceAll(parts[0], ":", "-")
		ipParts := strings.Split(parts[1], ",")
		if len(ipParts) < 3 {
			continue
		}

		dns := []string{}
		if len(ipParts) > 3 {
			dns = ipParts[3:]
		}

		entry := IPEntry{
			IP:           ipParts[0],
			Gateway:      ipParts[1],
			PrefixLength: ipParts[2],
			DNS:          dns,
		}
		if _, seen := macMap[mac]; !seen {
			macOrder = append(macOrder, mac)
		}
		macMap[mac] = append(macMap[mac], entry)
	}

	var configs []IPConfig
	for _, mac := range macOrder {
		configs = append(configs, IPConfig{MAC: mac, IPs: macMap[mac]})
	}
	return configs
}

// templateFuncMap returns the shared Go template helpers used by all
// Windows network configuration templates.
func templateFuncMap() template.FuncMap {
	return template.FuncMap{
		"lower": strings.ToLower,
		"add": func(a, b int) int {
			return a + b
		},
		"len": func(v interface{}) int {
			return reflect.ValueOf(v).Len()
		},
		"formatIPs": formatIPs,
		"formatDNS": func(cfg IPConfig) string {
			if len(cfg.IPs) > 0 {
				return formatDNS(cfg.IPs[0].DNS)
			}
			return "()"
		},
	}
}

// renderIPv6PodGatewayScript renders the IPv6 gateway template with Pod network MACs.
// If no Pod MACs are configured, renders with an empty list (script will self-skip).
func (c *Customize) renderIPv6PodGatewayScript(windowsScriptsPath string) error {
	type TemplateData struct {
		PodMACs []string
	}

	remap := parseMacRemap(c.appConfig.MacRemap)
	var podMACs []string
	if c.appConfig.PodNetworkIPv6MACs != "" {
		podMACs = strings.Split(c.appConfig.PodNetworkIPv6MACs, ",")
		for i := range podMACs {
			podMACs[i] = strings.TrimSpace(podMACs[i])
			mac := strings.ToLower(podMACs[i])
			if neu, ok := remap[mac]; ok {
				podMACs[i] = neu
			} else if neu, ok := remap[strings.ReplaceAll(mac, "-", ":")]; ok {
				podMACs[i] = neu
			}
		}
	}

	templatePath := filepath.Join(windowsScriptsPath, "9999-ensure-ipv6-pod-gateway.ps1.tmpl")
	outputPath := filepath.Join(windowsScriptsPath, "9999-ensure-ipv6-pod-gateway.ps1")

	return renderTemplate(templatePath, outputPath, "ipv6PodGatewayScript", TemplateData{PodMACs: podMACs})
}

// renderTemplate parses a Go template from file, executes it with data, and writes the result.
func renderTemplate(templatePath, outputPath, name string, data interface{}) error {
	tmplContent, err := os.ReadFile(templatePath)
	if err != nil {
		return fmt.Errorf("failed to read template: %w", err)
	}

	tmpl, err := template.New(name).Funcs(templateFuncMap()).Parse(string(tmplContent))
	if err != nil {
		return fmt.Errorf("failed to parse template: %w", err)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return fmt.Errorf("failed to render template: %w", err)
	}

	if err := os.WriteFile(outputPath, buf.Bytes(), 0644); err != nil {
		return fmt.Errorf("failed to write output script: %w", err)
	}
	return nil
}

// injectComplementaryStaticIPTemplate renders the complementary-IP template
// with secondary IPs only (primary IPs are handled by the main network config script).
func (c *Customize) injectComplementaryStaticIPTemplate(templatePath, outputPath string) error {
	allConfigs := applyMacRemapToConfigs(parseStaticIPConfigs(c.appConfig.StaticIPs), parseMacRemap(c.appConfig.MacRemap))

	var complementary []IPConfig
	for _, cfg := range allConfigs {
		if len(cfg.IPs) > 1 {
			complementary = append(complementary, IPConfig{MAC: cfg.MAC, IPs: cfg.IPs[1:]})
		}
	}

	return renderTemplate(templatePath, outputPath, "preserveComplementaryStaticIpScript", complementary)
}

// injectStaticIPTemplate renders the primary network config template with
// typed []IPConfig data parsed from the V2V_staticIPs transport string.
// When V2V_macRemap is set, template MACs are the regenerated (new) values so
// Windows firstboot matches the live adapter.
func (c *Customize) injectStaticIPTemplate(templatePath, outputPath string) error {
	configs := applyMacRemapToConfigs(parseStaticIPConfigs(c.appConfig.StaticIPs), parseMacRemap(c.appConfig.MacRemap))
	return renderTemplate(templatePath, outputPath, "netConfigScript", configs)
}

func (c *Customize) runCmd(builder utils.CommandBuilder) error {
	customizeCmd := builder.Build()

	customizeCmd.SetStdout(os.Stdout)
	customizeCmd.SetStderr(os.Stderr)

	if err := customizeCmd.Run(); err != nil {
		return fmt.Errorf("error executing virt-customize command: %w", err)
	}
	return nil
}

// addNutanixDriverRemoval uploads the Nutanix cleanup script to the guest Firstboot scripts directory.
func (c *Customize) addNutanixDriverRemoval(cmdBuilder utils.CommandBuilder) {
	windowsScriptsPath := filepath.Join(c.appConfig.Workdir, "scripts", "windows")
	src := filepath.Join(windowsScriptsPath, nutanixCleanupScript)
	cmdBuilder.AddArg(UploadCmd, c.formatUpload(src, filepath.Join(WinFirstbootScriptsPath, nutanixCleanupScript)))
}

// addVsphereVmwareDriverRemoval uploads the VMware cleanup and verification scripts to the guest Firstboot scripts directory.
func (c *Customize) addVsphereVmwareDriverRemoval(cmdBuilder utils.CommandBuilder) {
	windowsScriptsPath := filepath.Join(c.appConfig.Workdir, "scripts", "windows")
	src := filepath.Join(windowsScriptsPath, vsphereVmwareCleanupScript)
	cmdBuilder.AddArg(UploadCmd, c.formatUpload(src, filepath.Join(WinFirstbootScriptsPath, vsphereVmwareCleanupScript)))
	verifySrc := filepath.Join(windowsScriptsPath, vsphereVmwareVerifyScript)
	cmdBuilder.AddArg(UploadCmd, c.formatUpload(verifySrc, filepath.Join(WinFirstbootScriptsPath, vsphereVmwareVerifyScript)))
}

// addWinFirstbootScripts appends firstboot script arguments to extraArgs
func (c *Customize) addWinFirstbootScripts(cmdBuilder utils.CommandBuilder) error {
	windowsScriptsPath := filepath.Join(c.appConfig.Workdir, "scripts", "windows")
	initPath := filepath.Join(windowsScriptsPath, "9999-run-mtv-ps-scripts.bat")

	// Upload scripts to the windows
	uploadPreserveIpPath := ""
	uploadRemoveDuplicatesPath := ""
	uploadPreserveMultipleIpPath := ""
	if c.appConfig.VirtIoWinLegacyDrivers != "" {
		initPath = filepath.Join(windowsScriptsPath, "9999-run-mtv-ps-scripts-legacy.bat")
	}

	if c.appConfig.StaticIPs != "" {
		var networkConfigTemplate string
		var removeDuplicatesPersistentRoutesPath string
		var preserveIpsTemplate string
		if c.appConfig.WindowsRegistryNetworkConfig {
			networkConfigTemplate = filepath.Join(windowsScriptsPath, "9999-network-config-registry.ps1.tmpl")
			removeDuplicatesPersistentRoutesPath = filepath.Join(windowsScriptsPath, "9999-remove_duplicate_persistent_routes-registry.ps1")
			preserveIpsTemplate = filepath.Join(windowsScriptsPath, "9999-preserve_complementry_ips_per_nic-registry.ps1.tmpl")
		} else {
			networkConfigTemplate = filepath.Join(windowsScriptsPath, "9999-network-config.ps1.tmpl")
			removeDuplicatesPersistentRoutesPath = filepath.Join(windowsScriptsPath, "9999-remove_duplicate_persistent_routes.ps1")
			preserveIpsTemplate = filepath.Join(windowsScriptsPath, "9999-preserve_complementry_ips_per_nic.ps1.tmpl")
		}

		injectNetworkConfig := c.appConfig.VirtIoWinLegacyDrivers != "" || c.appConfig.WindowsRegistryNetworkConfig
		if injectNetworkConfig {
			networkConfigScript := filepath.Join(windowsScriptsPath, "9999-network-config.ps1")
			if err := c.injectStaticIPTemplate(networkConfigTemplate, networkConfigScript); err != nil {
				return fmt.Errorf("inject static IP template from %q to %q: %w", networkConfigTemplate, networkConfigScript, err)
			}
			uploadPreserveIpPath = c.formatUpload(networkConfigScript, WinFirstbootScriptsPath)
		}
		uploadRemoveDuplicatesPath = c.formatUpload(removeDuplicatesPersistentRoutesPath, WinFirstbootScriptsPath)

		if c.appConfig.MultipleIpsPerNicName != "" {
			preserveMultipleNicsPath := filepath.Join(windowsScriptsPath, "9999-preserve_complementry_ips_per_nic.ps1")
			if err := c.injectComplementaryStaticIPTemplate(preserveIpsTemplate, preserveMultipleNicsPath); err != nil {
				return fmt.Errorf("inject complementary static IP template from %q to %q: %w", preserveIpsTemplate, preserveMultipleNicsPath, err)
			}
			uploadPreserveMultipleIpPath = c.formatUpload(preserveMultipleNicsPath, WinFirstbootScriptsPath)
		}
	}

	// Render IPv6 Pod network gateway script with the list of Pod network MACs.
	// Only render if the template exists and at least one Pod MAC is configured.
	if c.appConfig.PodNetworkIPv6MACs != "" {
		if err := c.renderIPv6PodGatewayScript(windowsScriptsPath); err != nil {
			return err
		}
		ipv6GwScript := filepath.Join(windowsScriptsPath, "9999-ensure-ipv6-pod-gateway.ps1")
		cmdBuilder.AddArg(UploadCmd, c.formatUpload(ipv6GwScript, WinFirstbootScriptsPath))
	}
	// TODO: Remove once https://redhat.atlassian.net/browse/RHEL-184971 is resolved.
	qemuGAPath := filepath.Join(windowsScriptsPath, qemuGAInstallScript)
	cmdBuilder.AddArg(UploadCmd, c.formatUpload(qemuGAPath, filepath.Join(WinFirstbootScriptsPath, qemuGAInstallScript)))

	uploadInitPath := c.formatUpload(initPath, WinFirstbootScriptsPath)
	cmdBuilder.AddArgs(UploadCmd, uploadPreserveIpPath, uploadInitPath, uploadRemoveDuplicatesPath, uploadPreserveMultipleIpPath)
	if c.appConfig.WaitForGuestReboot {
		signalScript := filepath.Join(windowsScriptsPath, "99999-signal-conversion-done.ps1")
		cmdBuilder.AddArg(UploadCmd, c.formatUpload(signalScript, filepath.Join(WinFirstbootScriptsPath, "99999-signal-conversion-done.ps1")))
	}
	return nil
}

func (c *Customize) addWinDynamicScripts(cmdBuilder utils.CommandBuilder, dir string) error {
	dynamicScripts, err := c.getScriptsWithRegex(dir, WindowsDynamicRegex)
	if err != nil {
		return err
	}
	for _, script := range dynamicScripts {
		fmt.Printf("Adding windows dynamic scripts '%s'\n", script.Path)
		upload := c.formatUpload(script.Path, filepath.Join(WinFirstbootScriptsPath, filepath.Base(script.Path)))
		cmdBuilder.AddArg(UploadCmd, upload)
	}
	return nil
}

// getScriptsWithRegex retrieves all scripts matching the regex from the specified directory
// and returns both the script paths and their regex match groups
func (c *Customize) getScriptsWithRegex(directory string, regex string) ([]ScriptMatch, error) {
	files, err := c.fileSystem.ReadDir(directory)
	if err != nil {
		return nil, fmt.Errorf("failed to read scripts directory: %w", err)
	}

	r := regexp.MustCompile(regex)
	var scripts []ScriptMatch
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		groups := r.FindStringSubmatch(file.Name())
		if groups != nil {
			scriptPath := filepath.Join(directory, file.Name())
			scripts = append(scripts, ScriptMatch{
				Path:   scriptPath,
				Groups: groups,
			})
		}
	}
	return scripts, nil
}

func (c *Customize) runLinuxCustomize() error {
	cmdBuilder := c.commandBuilder.New("virt-customize")
	cmdBuilder.AddFlag("--verbose")
	cmdBuilder.AddArg("--format", "raw")

	if c.appConfig.SelinuxRelabelAtBoot {
		cmdBuilder.AddFlag("--selinux-relabel-at-boot")
	}
	for _, dir := range c.appConfig.SelinuxRelabelExclude {
		cmdBuilder.AddArg("--selinux-relabel-exclude", dir)
	}

	if err := c.appendLinuxCustomizeArgs(cmdBuilder); err != nil {
		return fmt.Errorf("failed to append Linux virt-customize args: %w", err)
	}

	c.addDisksToCustomize(cmdBuilder)

	if err := c.addLuksKeysToCustomize(cmdBuilder); err != nil {
		return err
	}

	if err := c.runCmd(cmdBuilder); err != nil {
		return fmt.Errorf("failed to execute domain customization: %w", err)
	}

	return nil
}

func (c *Customize) appendLinuxCustomizeArgs(cmdBuilder utils.CommandBuilder) error {
	if err := c.handleStaticIPConfiguration(cmdBuilder); err != nil {
		return err
	}
	if err := c.handlePodNetworkIPv6MACsFile(cmdBuilder); err != nil {
		return err
	}

	if _, err := c.fileSystem.Stat(c.appConfig.DynamicScriptsDir); !os.IsNotExist(err) {
		fmt.Println("Adding linux dynamic scripts")
		if err = c.addRhelDynamicScripts(cmdBuilder, c.appConfig.DynamicScriptsDir); err != nil {
			return err
		}
	}

	if err := c.addRhelRunScripts(cmdBuilder); err != nil {
		return err
	}
	return c.addRhelFirstbootScripts(cmdBuilder)
}

// handleStaticIPConfiguration processes the static IP configuration and returns the initial extraArgs
func (c *Customize) handleStaticIPConfiguration(cmdBuilder utils.CommandBuilder) error {
	if c.appConfig.StaticIPs != "" {
		macToIPFilePath := filepath.Join(c.appConfig.Workdir, "macToIP")
		macToIPFileContent := strings.ReplaceAll(c.appConfig.StaticIPs, "_", "\n") + "\n"

		if err := c.fileSystem.WriteFile(macToIPFilePath, []byte(macToIPFileContent), 0755); err != nil {
			return fmt.Errorf("failed to write MAC to IP mapping file: %w", err)
		}
		cmdBuilder.AddArg(UploadCmd, fmt.Sprintf("%s:/tmp/macToIP", macToIPFilePath))
	}
	if err := c.handleMacRemapFile(cmdBuilder); err != nil {
		return err
	}

	return nil
}

// handleMacRemapFile uploads V2V_macRemap as /tmp/macRemap (old=new per line)
// for Linux customize scripts that look up by old MAC and write the new one.
func (c *Customize) handleMacRemapFile(cmdBuilder utils.CommandBuilder) error {
	if c.appConfig.MacRemap == "" {
		return nil
	}
	var lines []string
	for _, part := range strings.Split(c.appConfig.MacRemap, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		lines = append(lines, part)
	}
	if len(lines) == 0 {
		return nil
	}
	path := filepath.Join(c.appConfig.Workdir, "macRemap")
	if err := c.fileSystem.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
		return fmt.Errorf("failed to write MAC remap file: %w", err)
	}
	cmdBuilder.AddArg(UploadCmd, fmt.Sprintf("%s:/tmp/macRemap", path))
	return nil
}

func (c *Customize) handlePodNetworkIPv6MACsFile(cmdBuilder utils.CommandBuilder) error {
	if c.appConfig.PodNetworkIPv6MACs == "" {
		return nil
	}
	// Match Windows IPv6 template path: when regenerateNicMacAddress is set,
	// upload regenerated MACs so Linux firstboot finds the live adapters.
	remap := parseMacRemap(c.appConfig.MacRemap)
	var lines []string
	for _, mac := range strings.Split(c.appConfig.PodNetworkIPv6MACs, ",") {
		mac = strings.TrimSpace(mac)
		if mac == "" {
			continue
		}
		key := strings.ToLower(mac)
		if neu, ok := remap[key]; ok {
			mac = neu
		} else if neu, ok := remap[strings.ReplaceAll(key, "-", ":")]; ok {
			mac = neu
		}
		lines = append(lines, mac)
	}
	if len(lines) == 0 {
		return nil
	}
	podMacsPath := filepath.Join(c.appConfig.Workdir, "podNetworkIPv6MACs")
	if err := c.fileSystem.WriteFile(podMacsPath, []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
		return fmt.Errorf("failed to write Pod network IPv6 MAC file: %w", err)
	}
	cmdBuilder.AddArg(UploadCmd, fmt.Sprintf("%s:/tmp/podNetworkIPv6MACs", podMacsPath))
	return nil
}

// addRhelFirstbootScripts appends firstboot script arguments to extraArgs
func (c *Customize) addRhelFirstbootScripts(cmdBuilder utils.CommandBuilder) error {
	firstbootScriptsPath := filepath.Join(c.appConfig.Workdir, "scripts", "rhel", "firstboot")

	firstBootScripts, err := c.getScriptsWithSuffix(firstbootScriptsPath, ShellSuffix)
	if err != nil {
		return err
	}

	if len(firstBootScripts) == 0 {
		fmt.Println("No run scripts found in directory:", firstbootScriptsPath)
		return nil
	}
	for _, scripts := range firstBootScripts {
		cmdBuilder.AddArg(FirstbootCmd, scripts)
	}
	return nil
}

// addRhelRunScripts appends run script arguments to extraArgs
func (c *Customize) addRhelRunScripts(cmdBuilder utils.CommandBuilder) error {
	runScriptsPath := filepath.Join(c.appConfig.Workdir, "scripts", "rhel", "run")

	runScripts, err := c.getScriptsWithSuffix(runScriptsPath, ShellSuffix)
	if err != nil {
		return err
	}

	if len(runScripts) == 0 {
		fmt.Println("No run scripts found in directory:", runScriptsPath)
		return nil
	}
	for _, scripts := range runScripts {
		cmdBuilder.AddArg(RunCmd, scripts)
	}
	return nil
}

// addLuksKeysToCustomize appends key arguments to extraArgs
func (c *Customize) addLuksKeysToCustomize(cmdBuilder utils.CommandBuilder) error {
	if c.appConfig.NbdeClevis {
		cmdBuilder.AddArgs("--key", "all:clevis")
		return nil
	}
	if c.appConfig.Luksdir == "" {
		return nil
	}
	err := utils.AddLUKSKeys(c.fileSystem, cmdBuilder, c.appConfig.Luksdir)
	if err != nil {
		return fmt.Errorf("error adding LUKS kyes: %w", err)
	}

	return nil
}

func (c *Customize) addRhelDynamicScripts(cmdBuilder utils.CommandBuilder, dir string) error {
	dynamicScripts, err := c.getScriptsWithRegex(dir, LinuxDynamicRegex)
	if err != nil {
		return err
	}
	for _, script := range dynamicScripts {
		fmt.Printf("Adding linux dynamic scripts '%s'\n", script.Path)
		// Option from the second regex group `(run|firstboot)`
		action := script.Groups[2]
		var cmd string
		switch action {
		case "run":
			cmd = RunCmd
		case "firstboot":
			cmd = FirstbootCmd
		default:
			return fmt.Errorf("invalid action '%s' extracted from script filename '%s': expected 'run' or 'firstboot'", action, script.Path)
		}
		cmdBuilder.AddArg(cmd, script.Path)
	}
	return nil
}

// getScriptsWithSuffix retrieves all scripts with suffix from the specified directory
func (c *Customize) getScriptsWithSuffix(directory string, suffix string) ([]string, error) {
	files, err := c.fileSystem.ReadDir(directory)
	if err != nil {
		return nil, fmt.Errorf("failed to read scripts directory: %w", err)
	}

	var scripts []string
	for _, file := range files {
		if !file.IsDir() && strings.HasSuffix(file.Name(), suffix) && !strings.HasPrefix(file.Name(), "test-") {
			scriptPath := filepath.Join(directory, file.Name())
			scripts = append(scripts, scriptPath)
		}
	}

	return scripts, nil
}

func (c *Customize) formatUpload(src string, dst string) string {
	return fmt.Sprintf("%s:%s", src, dst)
}
