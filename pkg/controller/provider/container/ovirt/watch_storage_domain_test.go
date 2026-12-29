package ovirt

import (
	"path/filepath"
	"testing"

	model "github.com/kubev2v/forklift/pkg/controller/provider/model/ovirt"
	libmodel "github.com/kubev2v/forklift/pkg/lib/inventory/model"
	"github.com/kubev2v/forklift/pkg/lib/logging"
)

func TestStorageDomainHandlerInvalidatesReferencingVMs(t *testing.T) {
	db := libmodel.New(filepath.Join(t.TempDir(), "test.db"), model.All()...)
	if err := db.Open(true); err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = db.Close(true) }()

	sd := &model.StorageDomain{Base: model.Base{ID: "sd-1"}}
	diskOnSD := &model.Disk{Base: model.Base{ID: "disk-1"}, StorageDomain: "sd-1"}
	diskOther := &model.Disk{Base: model.Base{ID: "disk-2"}, StorageDomain: "sd-other"}
	vmAffected := &model.VM{
		Base:              model.Base{ID: "vm-1"},
		RevisionValidated: 7,
		DiskAttachments:   []model.DiskAttachment{{Disk: "disk-1"}},
	}
	vmUnaffected := &model.VM{
		Base:              model.Base{ID: "vm-2"},
		RevisionValidated: 9,
		DiskAttachments:   []model.DiskAttachment{{Disk: "disk-2"}},
	}
	for _, m := range []libmodel.Model{sd, diskOnSD, diskOther, vmAffected, vmUnaffected} {
		if err := db.Insert(m); err != nil {
			t.Fatalf("insert %T: %v", m, err)
		}
	}

	handler := &StorageDomainHandler{DB: db, log: logging.WithName("test")}
	handler.validate(sd)

	gotAffected := &model.VM{Base: model.Base{ID: "vm-1"}}
	if err := db.Get(gotAffected); err != nil {
		t.Fatalf("get affected vm: %v", err)
	}
	if gotAffected.RevisionValidated != 0 {
		t.Fatalf("affected RevisionValidated = %d, want 0", gotAffected.RevisionValidated)
	}

	gotUnaffected := &model.VM{Base: model.Base{ID: "vm-2"}}
	if err := db.Get(gotUnaffected); err != nil {
		t.Fatalf("get unaffected vm: %v", err)
	}
	if gotUnaffected.RevisionValidated != 9 {
		t.Fatalf("unaffected RevisionValidated = %d, want 9", gotUnaffected.RevisionValidated)
	}
}

func TestStorageDomainHandlerInvalidatesOnceForMultiDiskVM(t *testing.T) {
	db := libmodel.New(filepath.Join(t.TempDir(), "test.db"), model.All()...)
	if err := db.Open(true); err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = db.Close(true) }()

	sd := &model.StorageDomain{Base: model.Base{ID: "sd-1"}}
	d1 := &model.Disk{Base: model.Base{ID: "disk-1"}, StorageDomain: "sd-1"}
	d2 := &model.Disk{Base: model.Base{ID: "disk-2"}, StorageDomain: "sd-1"}
	vm := &model.VM{
		Base:              model.Base{ID: "vm-1"},
		RevisionValidated: 7,
		DiskAttachments:   []model.DiskAttachment{{Disk: "disk-1"}, {Disk: "disk-2"}},
	}
	for _, m := range []libmodel.Model{sd, d1, d2, vm} {
		if err := db.Insert(m); err != nil {
			t.Fatalf("insert %T: %v", m, err)
		}
	}

	handler := &StorageDomainHandler{DB: db, log: logging.WithName("test")}
	handler.validate(sd)

	got := &model.VM{Base: model.Base{ID: "vm-1"}}
	if err := db.Get(got); err != nil {
		t.Fatalf("get vm: %v", err)
	}
	if got.RevisionValidated != 0 {
		t.Fatalf("RevisionValidated = %d, want 0", got.RevisionValidated)
	}
}
