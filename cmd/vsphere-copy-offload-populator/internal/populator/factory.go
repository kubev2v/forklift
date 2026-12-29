package populator

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware"
	"github.com/kubev2v/forklift/pkg/storage/resolver"
	"k8s.io/klog/v2"
)

var settings = populatorSettings{
	VVolDisabled: envBool("DISABLE_VVOL_METHOD"),
	RDMDisabled:  envBool("DISABLE_RDM_METHOD"),
}

func envBool(name string) bool {
	v, err := strconv.ParseBool(os.Getenv(name))
	return err == nil && v
}

// SSHConfig holds SSH configuration for VMDK/Xcopy populator
type SSHConfig struct {
	UseSSH     bool
	PrivateKey []byte
	PublicKey  []byte
}

// CloneConfig selects how the VMDK/Xcopy populator issues the clone. At most one
// of SSH or API is set; both nil means the VIB method.
type CloneConfig struct {
	SSH *SSHConfig
	API *APIConfig
}

// NewPopulator creates a Populator with an embedded CopyContext describing how the
// copy will be performed (clone method, source disk sizes). StorageProtocol is
// detected by the populator during Populate() and available via GetCopyContext().
func NewPopulator(
	storageApi StorageApi,
	vsphereHostname string,
	vsphereUsername string,
	vspherePassword string,
	vmId string,
	vmdkPath string,
	cloneConfig CloneConfig,
) (Populator, error) {
	// Create vSphere client for type detection
	vsphereClient, err := vmware.NewClient(vsphereHostname, vsphereUsername, vspherePassword)
	if err != nil {
		return nil, fmt.Errorf("failed to create vSphere client: %w", err)
	}

	ctx := context.Background()
	log := klog.Background().WithName("copy-offload").WithName("setup")

	// Single vSphere roundtrip: fetch source disk sizes and backing info.
	sourceDiskCap, sourceDatastoreAlloc, backing := fetchDiskInfo(ctx, log, vsphereClient, vmId, vmdkPath)

	diskType := resolver.DetectDiskType(backing)
	log.Info("disk type detected", "type", diskType)

	switch diskType {
	case resolver.DiskTypeVVol:
		if canUse(storageApi, resolver.DiskTypeVVol) {
			log.Info("using VVol populator")
			return createVVolPopulator(storageApi, vsphereClient, sourceDiskCap, sourceDatastoreAlloc)
		}

	case resolver.DiskTypeRDM:
		if canUse(storageApi, resolver.DiskTypeRDM) {
			log.Info("using RDM populator")
			return createRDMPopulator(storageApi, vsphereClient, sourceDiskCap, sourceDatastoreAlloc)
		}

	case resolver.DiskTypeNFS:
		// The VMDK/Xcopy populator cannot copy from an NFS datastore, so do not fall back to it
		if !canUse(storageApi, resolver.DiskTypeNFS) {
			return nil, fmt.Errorf("disk %s is on an NFS datastore, but the storage vendor does not support NFS copy", vmdkPath)
		}
		log.Info("using NFS populator")
		return createNFSPopulator(storageApi, vsphereClient, sourceDiskCap, sourceDatastoreAlloc)
	}

	log.Info("using VMDK/Xcopy populator")
	return createVMDKPopulator(storageApi, vsphereClient, cloneConfig, sourceDiskCap, sourceDatastoreAlloc)
}

// fetchDiskInfo retrieves provisioned capacity, datastore-allocated bytes, and disk
// backing info from vSphere in a single VM lookup. Best-effort: returns zeros and
// an empty DiskBacking on failure.
func fetchDiskInfo(ctx context.Context, log klog.Logger, vsphereClient vmware.Client, vmId, vmdkPath string) (int64, int64, *resolver.DiskBacking) {
	sourceDiskCap, sourceDatastoreAlloc, backing, err := vsphereClient.GetVirtualDiskSizes(ctx, vmId, vmdkPath)
	if err != nil {
		log.V(1).Info("could not read source disk info for metrics", "err", err)
		return 0, 0, &resolver.DiskBacking{}
	}
	if sourceDiskCap > 0 {
		log.V(1).Info("source virtual disk provisioned size for metrics", "bytes", sourceDiskCap)
	}
	if sourceDatastoreAlloc > 0 {
		if sourceDiskCap > 0 && sourceDatastoreAlloc > sourceDiskCap {
			sourceDatastoreAlloc = sourceDiskCap
		}
		log.V(1).Info("source VMDK datastore allocated bytes for metrics", "bytes", sourceDatastoreAlloc)
	}
	if backing == nil {
		backing = &resolver.DiskBacking{}
	}
	return sourceDiskCap, sourceDatastoreAlloc, backing
}

// createVVolPopulator creates VVol populator
func createVVolPopulator(storageApi StorageApi, vmwareClient vmware.Client, sourceDiskCap, sourceDatastoreAlloc int64) (Populator, error) {
	vvolApi, ok := storageApi.(VVolCapable)
	if !ok {
		return nil, fmt.Errorf("storage API does not implement VVolCapable")
	}

	copyCtx := CopyContext{CloneMethod: "vvol", SourceDiskCapacityBytes: sourceDiskCap, SourceDiskDatastoreAllocatedBytes: sourceDatastoreAlloc}
	return NewVvolPopulator(vvolApi, vmwareClient, copyCtx)
}

// createRDMPopulator creates RDM populator
func createRDMPopulator(storageApi StorageApi, vmwareClient vmware.Client, sourceDiskCap, sourceDatastoreAlloc int64) (Populator, error) {
	rdmApi, ok := storageApi.(RDMCapable)
	if !ok {
		return nil, fmt.Errorf("storage API does not implement RDMCapable")
	}

	copyCtx := CopyContext{CloneMethod: "rdm", SourceDiskCapacityBytes: sourceDiskCap, SourceDiskDatastoreAllocatedBytes: sourceDatastoreAlloc}
	return NewRDMPopulator(rdmApi, vmwareClient, copyCtx)
}

// createNFSPopulator creates the NFS file-copy populator
func createNFSPopulator(storageApi StorageApi, vmwareClient vmware.Client, sourceDiskCap, sourceDatastoreAlloc int64) (Populator, error) {
	nfsApi, ok := storageApi.(NFSCapable)
	if !ok {
		return nil, fmt.Errorf("storage API does not implement NFSCapable")
	}

	copyCtx := CopyContext{CloneMethod: "nfs", SourceDiskCapacityBytes: sourceDiskCap, SourceDiskDatastoreAllocatedBytes: sourceDatastoreAlloc}
	return NewNFSPopulator(nfsApi, vmwareClient, copyCtx)
}

// createVMDKPopulator creates VMDK/Xcopy populator (default/fallback)
func createVMDKPopulator(storageApi StorageApi, vmwareClient vmware.Client, cloneConfig CloneConfig, sourceDiskCap, sourceDatastoreAlloc int64) (Populator, error) {
	vmdkApi, ok := storageApi.(VMDKCapable)
	if !ok {
		return nil, fmt.Errorf("storage API does not implement VMDKCapable (required)")
	}

	useSSH := cloneConfig.SSH != nil && cloneConfig.SSH.UseSSH
	useAPI := cloneConfig.API != nil

	cloneMethod := CloneMethodVIB
	switch {
	case useAPI:
		cloneMethod = CloneMethodAPI
	case useSSH:
		cloneMethod = CloneMethodSSH
	}
	copyCtx := CopyContext{CloneMethod: string(cloneMethod), SourceDiskCapacityBytes: sourceDiskCap, SourceDiskDatastoreAllocatedBytes: sourceDatastoreAlloc}

	var pop Populator
	var err error
	switch cloneMethod {
	case CloneMethodAPI:
		pop, err = NewWithRemoteEsxcliAPI(vmdkApi, vmwareClient, copyCtx, cloneConfig.API)
	case CloneMethodSSH:
		pop, err = NewWithRemoteEsxcliSSH(vmdkApi,
			vmwareClient,
			copyCtx,
			cloneConfig.SSH.PrivateKey,
			cloneConfig.SSH.PublicKey)
	default:
		pop, err = NewWithRemoteEsxcli(vmdkApi, vmwareClient, copyCtx)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to create VMDK/Xcopy populator: %w", err)
	}

	return pop, nil
}

// canUse checks if a disk type method is enabled and supported
func canUse(storageApi StorageApi, diskType resolver.DiskType) bool {
	switch diskType {
	case resolver.DiskTypeVVol:
		if settings.VVolDisabled {
			return false
		}
		_, ok := storageApi.(VVolCapable)
		return ok

	case resolver.DiskTypeRDM:
		if settings.RDMDisabled {
			return false
		}
		_, ok := storageApi.(RDMCapable)
		return ok

	case resolver.DiskTypeNFS:
		_, ok := storageApi.(NFSCapable)
		return ok

	default:
		return false
	}
}
