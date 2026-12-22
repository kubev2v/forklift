package vsphere

import (
	"path/filepath"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	model "github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	libmodel "github.com/kubev2v/forklift/pkg/lib/inventory/model"
	"github.com/kubev2v/forklift/pkg/lib/logging"
)

func TestBuildFileCountIgnoresCopyAppliance(t *testing.T) {
	path := "[ds] guest/disk.vmdk"
	vms := []model.VM{
		{Disks: []model.Disk{{File: path}}},
		{
			Annotation: api.CopyApplianceAnnotation,
			Disks:      []model.Disk{{File: path}},
		},
	}
	count := buildFileCount(vms)
	if count[path] != 1 {
		t.Fatalf("file count = %d, want 1 (appliance ignored)", count[path])
	}
	guest := vms[0]
	applySharedFlags(&guest, count)
	if guest.Disks[0].Shared {
		t.Fatal("guest disk Shared=true after appliance-only co-attach")
	}
}

func TestBuildFileCountMarksTrulyShared(t *testing.T) {
	path := "[ds] shared/disk.vmdk"
	vms := []model.VM{
		{Disks: []model.Disk{{File: path}}},
		{Disks: []model.Disk{{File: path}}},
	}
	count := buildFileCount(vms)
	if count[path] != 2 {
		t.Fatalf("file count = %d, want 2", count[path])
	}
	guest := vms[0]
	applySharedFlags(&guest, count)
	if !guest.Disks[0].Shared {
		t.Fatal("expected Shared=true for two real guests")
	}
}

// beforeBeginDB forwards to a real DB but runs a transaction just before
// the caller acquires the writer, letting a test force the ordering
// between a concurrent commit and a transaction about to begin.
type beforeBeginDB struct {
	libmodel.DB
	beforeBegin func() error
}

func (d *beforeBeginDB) Begin(labels ...string) (*libmodel.Tx, error) {
	if err := d.beforeBegin(); err != nil {
		return nil, err
	}
	return d.DB.Begin(labels...)
}

// Regression test for a lost-update race in rebuildSharedDiskFlags: rows
// read through the reader connection before Begin were written back after
// a concurrent collector commit, silently reverting it. The beforeBeginDB
// adapter commits a collector-style update right before the sweep's Begin,
// which is exactly the ordering the unfixed code lost. The injection is
// deterministic: on the unfixed code the sweep has already read its
// snapshot when the update commits; on the fixed code the update lands
// before the sweep's transaction starts and must survive it.
func TestRebuildSharedDiskFlagsDoesNotRevertConcurrentUpdate(t *testing.T) {
	const (
		victimID = "vm-victim"
		oldMAC   = "00:50:56:a2:3d:de"
		newMAC   = "00:50:56:a2:3d:d2"
	)

	db := libmodel.New(
		filepath.Join(t.TempDir(), "test.db"),
		model.All()...)
	if err := db.Open(true); err != nil {
		t.Fatalf("open db failed: %v", err)
	}
	defer func() {
		_ = db.Close(true)
	}()

	// Seed the victim with the flag disagreement the sweep corrects:
	// Shared=true on a disk with a unique file.
	seed := func(tx *libmodel.Tx) error {
		return tx.Insert(&model.VM{
			Base:  model.Base{ID: victimID, Name: "victim"},
			NICs:  []model.NIC{{MAC: oldMAC}},
			Disks: []model.Disk{{File: "[ds] victim/disk.vmdk", Shared: true}},
		})
	}
	if err := db.With(seed); err != nil {
		t.Fatalf("seed db failed: %v", err)
	}

	// Collector-style update of an unrelated column (the NIC MAC).
	update := func(tx *libmodel.Tx) error {
		updated := &model.VM{Base: model.Base{ID: victimID}}
		if err := tx.Get(updated); err != nil {
			return err
		}
		updated.NICs = []model.NIC{{MAC: newMAC}}
		return tx.Update(updated)
	}

	handler := &VMEventHandler{
		DB: &beforeBeginDB{
			DB:          db,
			beforeBegin: func() error { return db.With(update) },
		},
		log: logging.WithName("test"),
	}
	handler.rebuildSharedDiskFlags()

	result := &model.VM{Base: model.Base{ID: victimID}}
	if err := db.Get(result); err != nil {
		t.Fatalf("read back failed: %v", err)
	}
	if len(result.NICs) != 1 || result.NICs[0].MAC != newMAC {
		t.Fatalf(
			"sweep reverted the collector update: NICs=%v, want MAC %s",
			result.NICs, newMAC)
	}
	if len(result.Disks) != 1 || result.Disks[0].Shared {
		t.Fatalf(
			"sweep did not persist the unique disk's Shared=false: Disks=%v",
			result.Disks)
	}
}
