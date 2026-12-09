package vsphere

import (
	"context"
	"testing"

	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25"
)

func TestTemplatePlacementByID(t *testing.T) {
	simulator.Test(func(ctx context.Context, vc *vim25.Client) {
		c, err := NewClient(&govmomi.Client{Client: vc})
		if err != nil {
			t.Fatal(err)
		}
		folder, err := c.Finder.DefaultFolder(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ds, err := c.Finder.DefaultDatastore(ctx)
		if err != nil {
			t.Fatal(err)
		}
		net, err := c.Finder.Network(ctx, "DC0_DVPG0")
		if err != nil {
			t.Fatal(err)
		}
		folderID := folder.Reference().Value
		err = c.ValidateInventory(ctx, InventoryPreflight{Folder: folderID, Datastore: ds.Reference().Value, Network: net.Reference().Value})
		if err != nil {
			t.Fatalf("preflight with managed object IDs: %v", err)
		}
		other, err := folder.CreateFolder(ctx, "other")
		if err != nil {
			t.Fatal(err)
		}
		const name = "DC0_H0_VM0"
		if err = c.DestroyIfExists(ctx, other.Reference().Value, name); err != nil {
			t.Fatal(err)
		}
		if _, err = c.FindVM(ctx, folderID, name, false); err != nil {
			t.Fatalf("cleanup in a different folder must leave the VM intact: %v", err)
		}
	})
}
