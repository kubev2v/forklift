package populator

import (
	"context"
	"fmt"

	"github.com/kubev2v/forklift/cmd/vsphere-copy-offload-populator/internal/vmware"
	"k8s.io/klog/v2"
)

// RDMPopulator handles population of RDM-backed disks
type RDMPopulator struct {
	vSphereClient vmware.Client
	storageApi    RDMCapable
	copyCtx       CopyContext
}

func (p *RDMPopulator) GetCopyContext() CopyContext {
	return p.copyCtx
}

// NewRDMPopulator creates a new RDM populator
func NewRDMPopulator(storageApi RDMCapable, vmwareClient vmware.Client, copyCtx CopyContext) (Populator, error) {
	return &RDMPopulator{
		vSphereClient: vmwareClient,
		storageApi:    storageApi,
		copyCtx:       copyCtx,
	}, nil
}

// Populate performs the RDM copy operation
func (p *RDMPopulator) Populate(ctx context.Context, vmId string, migrationHostId, sourceVMDKFile string, pv PersistentVolume, hostLocker Hostlocker, progress chan<- uint64, xcopyUsed chan<- int, quit chan error) (errFinal error) {
	log := klog.Background().WithName("copy-offload").WithName("rdm")
	defer func() {
		r := recover()
		if r != nil {
			log.Info("recovered from panic", "panic", r)
			quit <- fmt.Errorf("recovered failure: %v", r)
			return
		}
		log.Info("RDM copy exiting", "err", errFinal)
		quit <- errFinal
	}()

	log.Info("RDM copy started", "vm", vmId, "source", sourceVMDKFile, "target", pv.Name)

	// RDM copy does not use xcopy
	xcopyUsed <- 0

	err := p.storageApi.RDMCopy(ctx, p.vSphereClient, vmId, sourceVMDKFile, pv, progress)
	if err != nil {
		log.Error(err, "RDM copy failed")
		return fmt.Errorf("failed to copy RDM disk: %w", err)
	}

	log.Info("RDM copy finished")
	return nil
}
