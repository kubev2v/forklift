package populator

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	hversion "github.com/hashicorp/go-version"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/logger"
	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware"
	vmkfstoolswrapper "github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/vmkfstools-wrapper"
	"github.com/kubev2v/forklift/pkg/lib/util"
	"github.com/vmware/govmomi/object"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/klog/v2"
)

const (
	taskPollingInterval    = 5 * time.Second
	rescanSleepInterval    = 5 * time.Second
	rescanRetries          = 5
	sshInstructionTemplate = `Version mismatch detected!
  - Just uploaded script version: %s
  - SSH returned version: %s

This indicates the SSH key is executing a different script file.
Most likely cause: You are using the old Python-based SSH key format
which executes a file with .py extension or UUID in the filename.

The new shell-based format executes:
  /vmfs/volumes/%s/secure-vmkfstools-wrapper (no extension)

To fix this issue:
1. SSH to the ESXi host
2. Edit /etc/ssh/keys-root/authorized_keys: vi /etc/ssh/keys-root/authorized_keys
3. Find the line containing the old Python wrapper
4. DELETE the line containing .py extension or UUID in filename
   Examples of old format to remove:
     - Lines ending with: secure-vmkfstools-wrapper.py
     - Lines ending with: secure-vmkfstools-wrapper-$UUID.py
5. Add the following NEW SSH key line:

  %s

6. Save and exit
7. Retry the operation`
)

// CloneMethod represents the method used for cloning operations
type CloneMethod string

const (
	// CloneMethodSSH uses SSH to perform cloning operations
	CloneMethodSSH CloneMethod = "ssh"
	// CloneMethodVIB uses VIB to perform cloning operations
	CloneMethodVIB CloneMethod = "vib"
	// CloneMethodAPI uses VirtualDiskManager.CopyVirtualDisk against the ESXi
	// host SDK, requiring neither the VIB nor SSH access.
	CloneMethodAPI CloneMethod = "api"
)

type vmkfstoolsTask struct {
	Pid       int    `json:"pid"`
	ExitCode  string `json:"exitCode"`
	Stderr    string `json:"stdErr"`
	LastLine  string `json:"lastLine"`
	XcopyUsed *bool  `json:"xcopyUsed"` // nil means unknown/not determined
	TaskId    string `json:"taskId"`
}

type EsxCli interface {
	ListVibs() ([]string, error)
	VmkfstoolsClone(sourceVMDKFile, targetLUN string) error
}

type RemoteEsxcliPopulator struct {
	VSphereClient vmware.Client
	StorageApi    VMDKCapable
	// SSH-related fields (only used when using SSH method)
	SSHPrivateKey []byte
	SSHPublicKey  []byte
	UseSSHMethod  bool
	// APIConfig holds the ESXi host credentials for the API method. Non-nil only
	// when the clone method is "api".
	APIConfig *APIConfig
	copyCtx   CopyContext
}

// APIConfig carries what the API clone method needs that the other methods do
// not: a direct login to the ESXi host performing the copy. Going through
// vCenter would copy the data without offloading to XCOPY.
type APIConfig struct {
	// HostAddress is the Host CR's spec.ipAddress.
	HostAddress        string
	Username           string
	Password           string
	InsecureSkipVerify bool
	CACert             []byte
	// DescriptorName names the transient RDM mapping file; derived from the
	// populator CR so it is stable per disk and unique between disks.
	DescriptorName string
}

// method returns the clone method this populator was built for.
func (p *RemoteEsxcliPopulator) method() CloneMethod {
	switch {
	case p.APIConfig != nil:
		return CloneMethodAPI
	case p.UseSSHMethod:
		return CloneMethodSSH
	default:
		return CloneMethodVIB
	}
}

func (p *RemoteEsxcliPopulator) GetCopyContext() CopyContext {
	return p.copyCtx
}

func NewWithRemoteEsxcli(storageApi VMDKCapable, vmwareClient vmware.Client, copyCtx CopyContext) (Populator, error) {
	return &RemoteEsxcliPopulator{
		VSphereClient: vmwareClient,
		StorageApi:    storageApi,
		UseSSHMethod:  false, // VIB method
		copyCtx:       copyCtx,
	}, nil
}

func NewWithRemoteEsxcliAPI(storageApi VMDKCapable, vmwareClient vmware.Client, copyCtx CopyContext, apiConfig *APIConfig) (Populator, error) {
	if apiConfig == nil {
		return nil, fmt.Errorf("api clone method requires ESXi host credentials")
	}
	if apiConfig.HostAddress == "" || apiConfig.Username == "" || apiConfig.Password == "" {
		return nil, fmt.Errorf(
			"api clone method requires a Host CR with spec.ipAddress and a secret with user and password")
	}
	return &RemoteEsxcliPopulator{
		VSphereClient: vmwareClient,
		StorageApi:    storageApi,
		APIConfig:     apiConfig,
		copyCtx:       copyCtx,
	}, nil
}

func NewWithRemoteEsxcliSSH(storageApi VMDKCapable, vmwareClient vmware.Client, copyCtx CopyContext, sshPrivateKey, sshPublicKey []byte) (Populator, error) {
	if len(sshPrivateKey) == 0 || len(sshPublicKey) == 0 {
		return nil, fmt.Errorf("ssh key material must be non-empty")
	}
	return &RemoteEsxcliPopulator{
		VSphereClient: vmwareClient,
		StorageApi:    storageApi,
		SSHPrivateKey: sshPrivateKey,
		SSHPublicKey:  sshPublicKey,
		UseSSHMethod:  true,
		copyCtx:       copyCtx,
	}, nil
}

func (p *RemoteEsxcliPopulator) Populate(ctx context.Context, vmId string, migrationHostId, sourceVMDKFile string, pv PersistentVolume, hostLocker Hostlocker, progress chan<- uint64, xcopyUsed chan<- int, quit chan error) (errFinal error) {
	log := logger.New("xcopy")
	setupLog := log.WithName("setup")
	mapLog := log.WithName("map-volume")
	rescanLog := log.WithName("rescan")
	cloneLog := log.WithName("clone")
	cleanupLog := log.WithName("cleanup")

	defer func() {
		r := recover()
		if r != nil {
			log.Info("recovered from panic", "panic", r)
			quit <- fmt.Errorf("recovered failure: %v", r)
			return
		}
		quit <- errFinal
	}()
	vmDisk, err := ParseVmdkPath(sourceVMDKFile)
	if err != nil {
		return err
	}

	cloneMethod := p.method()
	setupLog.Info("VMDK/Xcopy populate started", "method", cloneMethod, "source", sourceVMDKFile, "target", pv.Name)

	setupCtx := klog.NewContext(ctx, setupLog)
	var host *object.HostSystem
	if migrationHostId == "" {
		host, err = p.VSphereClient.GetEsxByVm(setupCtx, vmId)
		if err != nil {
			return err
		}
	} else {
		host, err = p.VSphereClient.GetEsxById(setupCtx, migrationHostId)
		if err != nil {
			return err
		}
	}
	setupLog.Info("ESXi host", "host", host.String())

	if cloneMethod == CloneMethodVIB {
		vibVersion, vibErr := validateVibVersion(setupCtx, p.VSphereClient, host)
		p.copyCtx.VibVersion = vibVersion
		if vibErr != nil {
			return vibErr
		}
	}

	hostID := strings.ReplaceAll(strings.ToLower(host.String()), ":", "-")
	xcopyInitiatorGroup := fmt.Sprintf("xcopy-%s", hostID)
	setupLog.Info("initiator group", "group", xcopyInitiatorGroup)

	// TODO(workaround): revisit — see MTV-5780.
	_, destinationRequiresScini := p.StorageApi.(SciniAware)
	setupLog.Info("destination vendor check", "destinationRequiresScini", destinationRequiresScini)

	// Filter HBA UIDs based on datastore active adapters
	var dsActiveAdapters []vmware.HostAdapter
	dsActiveAdapters, err = p.VSphereClient.GetDatastoreActiveAdapters(ctx, host, vmDisk.Datastore, destinationRequiresScini)
	if err != nil {
		return fmt.Errorf("failed to get active adapters for datastore %s: %w", vmDisk.Datastore, err)
	}
	initiators := []string{}
	setupLog.Info("Datastore active adapters", "datastore", vmDisk.Datastore, "activeAdapters", dsActiveAdapters)
	for _, a := range dsActiveAdapters {
		initiators = append(initiators, a.Id)
		if p.copyCtx.StorageProtocol == "" {
			if strings.HasPrefix(a.Id, "iqn.") || strings.HasPrefix(a.Id, "eui.") {
				p.copyCtx.StorageProtocol = "iscsi"
			} else if strings.HasPrefix(a.Id, "fc.") || strings.HasPrefix(a.Id, "20:") {
				p.copyCtx.StorageProtocol = "fc"
			}
		}
	}
	mappingContext, err := p.StorageApi.EnsureClonnerIgroup(xcopyInitiatorGroup, initiators)
	if err != nil {
		return fmt.Errorf("failed to add the ESX HBA UID %s to the initiator group %w", initiators, err)
	}

	setupLog.Info("resolving PV to LUN", "pv", pv.Name)
	lun, err := p.StorageApi.ResolvePVToLUN(pv)
	if err != nil {
		return err
	}

	setupLog.Info("checking current mapped groups of LUN", "lun", lun.Name)
	originalInitiatorGroups, err := p.StorageApi.CurrentMappedGroups(lun, mappingContext)
	if err != nil {
		return fmt.Errorf("failed to fetch the current initiator groups of the lun %s: %w", lun.Name, err)
	}
	setupLog.V(2).Info("current initiator groups for LUN", "lun", lun.IQN, "groups", originalInitiatorGroups)

	// If the storage backend supports protocol-conflict resolution, evict any hosts that
	// are connected via an incompatible transport family (e.g. NVMe-oF hosts when we
	// are about to attach an iSCSI/FC xcopy initiator).  The evicted hosts are stored in
	// mappingContext and restored unconditionally in the cleanup defer below.
	if resolver, ok := p.StorageApi.(ProtocolConflictResolver); ok {
		setupLog.Info("checking for protocol-conflicting connections before mapping", "lun", lun.Name)
		if err := resolver.EvictConflictingConnections(lun, mappingContext); err != nil {
			return fmt.Errorf("failed to evict conflicting connections for lun %s: %w", lun.Name, err)
		}
	}

	fullCleanUpAttempted := false

	defer func() {
		if fullCleanUpAttempted {
			return
		}
		if !slices.Contains(originalInitiatorGroups, xcopyInitiatorGroup) {
			// Only attempt cleanup if lun was successfully resolved
			if lun.Name != "" {
				if mappingContext != nil {
					mappingContext["UnmapAllSdc"] = false
				}
				errUnmap := p.StorageApi.UnmapTarget(lun, mappingContext)
				if errUnmap != nil {
					setupLog.Info("partial cleanup: failed to unmap", "err", errUnmap)
				}
			} else {
				setupLog.V(2).Info("skipping partial cleanup unmap (LUN not resolved)")
			}
		}
		// Restore any connections that were evicted for protocol-conflict reasons.
		if resolver, ok := p.StorageApi.(ProtocolConflictResolver); ok {
			if errRestore := resolver.RestoreConflictingConnections(lun, mappingContext); errRestore != nil {
				setupLog.Info("partial cleanup: failed to restore evicted connections", "err", errRestore)
			}
		}
	}()

	mapLog.Info("mapping volume to initiator group", "initiator_group", xcopyInitiatorGroup, "lun", lun.Name)
	lun, err = p.StorageApi.MapTarget(lun, mappingContext)
	if err != nil {
		return fmt.Errorf("failed to map lun %s to initiator group %s: %w", lun, xcopyInitiatorGroup, err)
	}

	targetLUN := fmt.Sprintf("/vmfs/devices/disks/%s", lun.NAA)
	mapLog.Info("volume mapped to initiator group", "initiator_group", xcopyInitiatorGroup, "device", targetLUN)

	leaseHostID := strings.ReplaceAll(strings.ToLower(host.String()), ":", "-")
	rescanLog.Info("rescanning host for device", "device", lun.NAA)
	err = hostLocker.WithLock(ctx, leaseHostID,
		func(lockCtx context.Context) error {
			return rescan(lockCtx, p.VSphereClient, host, lun.NAA)
		},
	)
	if err != nil {
		return fmt.Errorf("failed to find the device %s after scanning: %w", targetLUN, err)
	}
	rescanLog.Info("device visible on ESXi", "device", targetLUN)

	defer func() {
		cleanupLog.Info("cleanup started: unmap and remove device")
		fullCleanUpAttempted = true
		cleanupCtx := klog.NewContext(context.Background(), cleanupLog)
		if mappingContext != nil {
			mappingContext["UnmapAllSdc"] = true
		}

		// set device state to off and prevents any i/o to it
		_, err = p.VSphereClient.RunEsxCommand(cleanupCtx, host, []string{"storage", "core", "device", "set", "--state", "off", "-d", lun.NAA})
		if err != nil {
			cleanupLog.Info("failed to set device state off", "device", lun.Name, "err", err)
		} else {
			err = waitForDeviceStateOff(cleanupCtx, p.VSphereClient, host, lun.NAA)
			if err != nil {
				cleanupLog.Info("timeout waiting for device off", "device", lun.Name, "err", err)
			}
		}
		_, err = p.VSphereClient.RunEsxCommand(cleanupCtx, host, []string{"storage", "core", "device", "detached", "remove", "-d", lun.NAA})
		if err != nil {
			cleanupLog.Info("failed to remove device from detached list", "device", lun.Name, "err", err)
		}
		// finaly after the kernel have it detached and not having any i/o we can unmap
		mapLog.Info("volume unmapped from initiatorgroup", "initiator_group", xcopyInitiatorGroup, "device", targetLUN)
		errUnmap := p.StorageApi.UnmapTarget(lun, mappingContext)
		if errUnmap != nil {
			cleanupLog.Info("failed to unmap during cleanup", "lun", lun.Name, "err", errUnmap)
		}

		// Restore any connections that were evicted for protocol-conflict reasons before
		// we re-map the volume back to its original initiator groups.
		if resolver, ok := p.StorageApi.(ProtocolConflictResolver); ok {
			if errRestore := resolver.RestoreConflictingConnections(lun, mappingContext); errRestore != nil {
				cleanupLog.Info("failed to restore evicted connections during cleanup", "lun", lun.Name, "err", errRestore)
			}
		}

		cleanupLog.V(2).Info("mapping volume back to original initiator groups", "groups", originalInitiatorGroups)
		for _, group := range originalInitiatorGroups {
			_, errMap := p.StorageApi.Map(group, lun, mappingContext)
			if errMap != nil {
				cleanupLog.Info("failed to map volume back to original holder", "group", group, "err", errMap)
			}
		}
		cleanupLog.V(2).Info("deleting dead devices after short delay")
		time.Sleep(5 * time.Second)
		deleteDeadDevices(cleanupCtx, p.VSphereClient, host, dsActiveAdapters)
		cleanupLog.Info("cleanup finished")
	}()

	// Execute the clone using the unified task handling approach
	var executor TaskExecutor
	if cloneMethod == CloneMethodAPI {
		// The copy must be issued against the host's own SDK endpoint; the same
		// call made through vCenter does not offload to XCOPY.
		hostClient, err := vmware.NewHostClient(
			klog.NewContext(ctx, setupLog),
			p.APIConfig.HostAddress,
			p.APIConfig.Username,
			p.APIConfig.Password,
			p.APIConfig.InsecureSkipVerify,
			p.APIConfig.CACert)
		if err != nil {
			return fmt.Errorf("failed to connect to ESXi host SDK at %s: %w", p.APIConfig.HostAddress, err)
		}
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			hostClient.Close(closeCtx)
		}()
		setupLog.Info("connected to ESXi host SDK", "address", p.APIConfig.HostAddress)

		executor = NewAPITaskExecutor(hostClient, p.APIConfig.DescriptorName)
	} else if p.UseSSHMethod {
		sshSetupCtx := klog.NewContext(ctx, setupLog)

		// Get host IP (needed for SSH version check and connection)
		hostIP, err := vmware.GetHostIPAddress(sshSetupCtx, host)
		if err != nil {
			return fmt.Errorf("failed to get host IP address: %w", err)
		}

		err = vmware.EnableSSHAccess(sshSetupCtx, p.VSphereClient, host, p.SSHPrivateKey, p.SSHPublicKey, "")
		if err != nil {
			return fmt.Errorf("failed to enable SSH access: %w", err)
		}

		// Setup secure script (skips upload if remote version already matches)
		finalScriptPath, err := ensureSecureScript(sshSetupCtx, p.VSphereClient, host, vmDisk.Datastore, hostIP, p.SSHPrivateKey)
		if err != nil {
			return fmt.Errorf("failed to ensure secure script: %w", err)
		}
		setupLog.V(2).Info("secure script ready", "path", finalScriptPath)

		// Create SSH client; pass setup context so SSH logs show under setup.ssh
		sshClient := vmware.NewSSHClient()
		err = sshClient.Connect(sshSetupCtx, hostIP, "root", p.SSHPrivateKey)
		if err != nil {
			return fmt.Errorf("failed to connect via SSH: %w", err)
		}
		defer sshClient.Close()

		setupLog.V(2).Info("SSH connection established with restricted commands")
		// Validate the uploaded script version matches the embedded script version
		scriptVersionCtx := klog.NewContext(sshSetupCtx, setupLog)
		err = checkScriptVersion(scriptVersionCtx, sshClient, vmDisk.Datastore, vmkfstoolswrapper.Version, p.SSHPublicKey)
		if err != nil {
			return fmt.Errorf("script version check failed: %w", err)
		}

		executor = NewSSHTaskExecutor(sshClient)
	} else {
		executor = NewVIBTaskExecutor(p.VSphereClient)
	}

	// Use unified task execution (clone context so all clone/SSH logs show under clone)
	cloneCtx := klog.NewContext(ctx, cloneLog)
	return ExecuteCloneTask(cloneCtx, executor, host, vmDisk.Datastore, vmDisk.Path(), targetLUN, progress, xcopyUsed)
}

// waitForDeviceStateOff waits for the device state to become "off" using exponential backoff
func waitForDeviceStateOff(ctx context.Context, client vmware.Client, host *object.HostSystem, deviceNAA string) error {
	backoff := wait.Backoff{
		Duration: 1 * time.Second,
		Factor:   2.0,
		Jitter:   0.1,
		Steps:    10, // Max retries
	}

	log := klog.FromContext(ctx)
	return wait.ExponentialBackoff(backoff, func() (bool, error) {
		result, err := client.RunEsxCommand(ctx, host, []string{"storage", "core", "device", "list", "-d", deviceNAA})
		if err != nil {
			log.V(2).Info("device state check failed", "device", deviceNAA, "err", err)
			return false, nil
		}

		if len(result) > 0 && result[0] != nil && len(result[0]["Status"]) > 0 {
			status := result[0]["Status"][0]
			log.V(2).Info("device status", "device", deviceNAA, "status", status)
			if status == "off" {
				log.V(2).Info("device state is off", "device", deviceNAA)
				return true, nil
			}
		}

		return false, nil
	})
}

// After mapping a volume the ESX needs a rescan to see the device. ESXs can opt-in to do it automatically
func rescan(ctx context.Context, client vmware.Client, host *object.HostSystem, targetLUN string) error {
	log := logger.New("xcopy").WithName("rescan")
	ctx = klog.NewContext(ctx, log)
	for i := 1; i <= rescanRetries; i++ {
		if ctx.Err() != nil {
			return fmt.Errorf("rescan aborted (lease lost): %w", ctx.Err())
		}

		result, err := client.RunEsxCommand(ctx, host, []string{"storage", "core", "device", "list", "-d", targetLUN})
		if err == nil {
			status := ""
			if result != nil && result[0] != nil && len(result[0]["Status"]) > 0 {
				status = result[0]["Status"][0]
			}
			log.V(2).Info("device list", "device", targetLUN, "status", status)
			if status == "off" || status == "dead timeout" {
				log.V(2).Info("removing device from detached list (restart or same volume)")
				_, _ = client.RunEsxCommand(ctx, host, []string{"storage", "core", "device", "detached", "remove", "-d", targetLUN})
				continue
			}
			return nil
		}
		_, err = client.RunEsxCommand(ctx, host, []string{"storage", "core", "adapter", "rescan", "-t", "add", "-a", "1"})
		if err != nil {
			log.Info("rescan attempt failed", "attempt", i, "max", rescanRetries, "err", err)
		}

		select {
		case <-time.After(rescanSleepInterval):
		case <-ctx.Done():
			return fmt.Errorf("rescan aborted during retry sleep (lease lost): %w", ctx.Err())
		}
	}

	if ctx.Err() != nil {
		return fmt.Errorf("rescan aborted before final attempt (lease lost): %w", ctx.Err())
	}

	_, err := client.RunEsxCommand(ctx, host, []string{"storage", "core", "device", "list", "-d", targetLUN})
	if err == nil {
		log.Info("found device", "device", targetLUN)
		return nil
	}
	return fmt.Errorf("failed to find device %s: %w", targetLUN, err)
}

func deleteDeadDevices(ctx context.Context, client vmware.Client, host *object.HostSystem, hostAdapters []vmware.HostAdapter) error {
	log := klog.FromContext(ctx)
	failedDevices := []string{}
	for _, adapter := range hostAdapters {
		log.V(2).Info("deleting dead devices for adapter", "adapter", adapter.Name)
		success := false
		for range rescanRetries {
			_, errClean := client.RunEsxCommand(
				context.Background(),
				host,
				[]string{"storage", "core", "adapter", "rescan", "-t", "delete", "-A", adapter.Name})
			if errClean == nil {
				log.Info("rescan to delete dead devices completed for adapter", "adapter", adapter.Name)
				success = true
				break
			}
			time.Sleep(rescanSleepInterval)
		}
		if !success {
			failedDevices = append(failedDevices, adapter.Name)
		}
	}
	if len(failedDevices) > 0 {
		log.V(0).Info("failed to delete dead devices for some adapters", "adapters", failedDevices, "severity", "warning")
	}
	return nil
}

// Bad authorized_keys (often over-escaped) so the secure script never ran.
var errAuthorizedKeysMisconfigured = errors.New("invalid authorized_keys")

// getScriptVersion queries the remote wrapper script version via SSH.
func getScriptVersion(ctx context.Context, sshClient vmware.SSHClient, datastore string) (string, error) {
	output, err := sshClient.ExecuteCommand(ctx, datastore, "--version")
	if err != nil {
		return "", fmt.Errorf("version command failed: %w", err)
	}

	trimmed := strings.TrimSpace(output)
	// SSH_OK/empty: DS= parse failed, wrapper skipped.
	if trimmed == "SSH_OK" || trimmed == "" {
		return "", fmt.Errorf("%w: datastore %s got %q, expected script output (check for over-escaping)",
			errAuthorizedKeysMisconfigured, datastore, trimmed)
	}

	var resp XMLResponse
	if err := xml.Unmarshal([]byte(trimmed), &resp); err != nil {
		return "", fmt.Errorf("failed to parse version response: %w", err)
	}

	var status, message string
	for _, f := range resp.Structure.Fields {
		switch f.Name {
		case "status":
			status = f.String
		case "message":
			message = f.String
		}
	}
	if status != "0" || message == "" {
		return "", fmt.Errorf("version command failed: status=%s, message=%s", status, message)
	}

	var versionInfo struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(message), &versionInfo); err != nil {
		return "", fmt.Errorf("failed to parse version JSON: %w", err)
	}

	return versionInfo.Version, nil
}

func checkScriptVersion(ctx context.Context, sshClient vmware.SSHClient, datastore, embeddedVersion string, publicKey []byte) error {
	// "dev" is the default when the binary was not built with ldflags (local development).
	// Skip the version check in that case — any script on the datastore is acceptable.
	if embeddedVersion == "dev" {
		setupLog := logger.New("xcopy").WithName("setup")
		setupLog.Info("embedded script version is 'dev' (non-release build), skipping version check")
		return nil
	}

	remoteVersion, err := getScriptVersion(ctx, sshClient, datastore)
	if err != nil {
		if errors.Is(err, errAuthorizedKeysMisconfigured) {
			return err
		}
		return fmt.Errorf("old script format detected (likely Python-based). Update script on datastore %s to version %s or newer: %w", datastore, embeddedVersion, err)
	}

	scriptVer, err := hversion.NewVersion(remoteVersion)
	if err != nil {
		return fmt.Errorf("invalid script version format %s: %w", remoteVersion, err)
	}

	embeddedVer, err := hversion.NewVersion(embeddedVersion)
	if err != nil {
		return fmt.Errorf("invalid embedded version format %s: %w", embeddedVersion, err)
	}

	if scriptVer.LessThan(embeddedVer) {
		publicKeyStr := string(publicKey)
		restrictedPublicKey := fmt.Sprintf(`command="%s",no-port-forwarding,no-agent-forwarding,no-X11-forwarding %s`,
			util.RestrictedSSHCommandTemplate, publicKeyStr)

		setupLog := logger.New("xcopy").WithName("setup")
		err := fmt.Errorf("version mismatch: uploaded %s, but SSH returned %s - old SSH key format detected", embeddedVersion, remoteVersion)
		setupLog.Error(err, "script version mismatch",
			"instructions",
			fmt.Sprintf(sshInstructionTemplate, embeddedVersion, remoteVersion, datastore, restrictedPublicKey))
		return err
	}

	return nil
}
