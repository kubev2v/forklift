package ovirt

import (
	"errors"
	"path/filepath"
	"testing"

	model "github.com/kubev2v/forklift/pkg/controller/provider/model/ovirt"
	libmodel "github.com/kubev2v/forklift/pkg/lib/inventory/model"
)

func openTestDB(t *testing.T) libmodel.DB {
	t.Helper()
	db := libmodel.New(filepath.Join(t.TempDir(), "test.db"), model.All()...)
	if err := db.Open(true); err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(true) })
	return db
}

func TestXDiskExpandStorageDomainRef(t *testing.T) {
	db := openTestDB(t)
	sd := &model.StorageDomain{
		Base:      model.Base{ID: "sd-1", Name: "active"},
		Available: 107374182400,
		Used:      53687091200,
	}
	if err := db.Insert(sd); err != nil {
		t.Fatalf("insert storage domain: %v", err)
	}

	disk := XDisk{}
	disk.ID = "disk-1"
	disk.StorageDomain = "sd-1"
	disk.StorageType = "image"
	disk.Status = "ok"

	if err := disk.Expand(db); err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if disk.StorageDomain != "sd-1" {
		t.Fatalf("raw StorageDomain ID = %q, want sd-1", disk.StorageDomain)
	}
	if disk.StorageDomainRef.ID != "sd-1" {
		t.Fatalf("StorageDomainRef.ID = %q, want sd-1", disk.StorageDomainRef.ID)
	}
	if disk.StorageDomainRef.Capacity != 107374182400 {
		t.Fatalf("Capacity = %d, want 107374182400", disk.StorageDomainRef.Capacity)
	}
	if disk.StorageDomainRef.Free != 53687091200 {
		t.Fatalf("Free = %d, want 53687091200", disk.StorageDomainRef.Free)
	}
}

func TestXDiskExpandMissingStorageDomain(t *testing.T) {
	db := openTestDB(t)

	disk := XDisk{}
	disk.ID = "disk-1"
	disk.StorageDomain = "sd-missing"
	disk.StorageType = "image"

	if err := disk.Expand(db); err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if disk.StorageDomain != "sd-missing" {
		t.Fatalf("raw StorageDomain ID = %q, want sd-missing", disk.StorageDomain)
	}
	if disk.StorageDomainRef.ID != "" {
		t.Fatalf("StorageDomainRef.ID = %q, want empty", disk.StorageDomainRef.ID)
	}
}

func TestXDiskExpandEmptyStorageDomainLUN(t *testing.T) {
	db := openTestDB(t)

	disk := XDisk{}
	disk.ID = "disk-lun"
	disk.StorageDomain = ""
	disk.StorageType = "lun"

	if err := disk.Expand(db); err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if disk.StorageDomainRef.ID != "" {
		t.Fatalf("StorageDomainRef.ID = %q, want empty for LUN", disk.StorageDomainRef.ID)
	}
}

func TestXDiskExpandProfileMissingFails(t *testing.T) {
	db := openTestDB(t)

	disk := XDisk{}
	disk.ID = "disk-1"
	disk.Disk.Profile = "profile-missing"
	disk.StorageDomain = "sd-1"

	err := disk.Expand(db)
	if err == nil {
		t.Fatal("Expand expected error for missing profile")
	}
	if disk.StorageDomainRef.ID != "" {
		t.Fatalf("StorageDomainRef should stay empty when profile lookup fails, got %q", disk.StorageDomainRef.ID)
	}
}

func TestXDiskExpandStorageDomainLookupError(t *testing.T) {
	db := libmodel.New(filepath.Join(t.TempDir(), "test.db"), model.All()...)
	if err := db.Open(true); err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Close(false); err != nil {
		t.Fatalf("close db: %v", err)
	}

	disk := XDisk{}
	disk.ID = "disk-1"
	disk.StorageDomain = "sd-1"
	disk.StorageType = "image"

	err := disk.Expand(db)
	if err == nil {
		t.Fatal("Expand expected non-NotFound error after DB close")
	}
	if errors.Is(err, model.NotFound) {
		t.Fatalf("Expand error should not be NotFound, got %v", err)
	}
	if disk.StorageDomain != "sd-1" {
		t.Fatalf("raw StorageDomain ID = %q, want sd-1", disk.StorageDomain)
	}
	if disk.StorageDomainRef.ID != "" {
		t.Fatalf("StorageDomainRef.ID = %q, want empty on lookup error", disk.StorageDomainRef.ID)
	}
}
