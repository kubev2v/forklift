package copyappliance

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	vspheremodel "github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	"github.com/kubev2v/forklift/pkg/settings"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// The bounds the builder's GenerateName prefixes have to stay inside: vCenter
// rejects a VM name over 80 characters, and the API server appends its own
// suffix to a GenerateName.
const (
	maxVMNameLength           = 80
	generatedNameSuffixLength = 5
)

// fakeInventory serves only the source VM.
type fakeInventory struct {
	web.Client
	vm model.VM
}

func (r *fakeInventory) Find(resource interface{}, vmRef ref.Ref) error {
	out, ok := resource.(*model.VM)
	if !ok {
		return fmt.Errorf("unexpected Find for %T", resource)
	}
	if vmRef.ID != r.vm.ID {
		return fmt.Errorf("vm %q not found", vmRef.ID)
	}
	*out = r.vm
	return nil
}

var testRef = ref.Ref{ID: "vm-101", Name: "web-01"}

const testMigrationUID = types.UID("6f1e2a3b-4c5d-6e7f-8091-a2b3c4d5e6f7")

func testInventory() *fakeInventory {
	return &fakeInventory{
		vm: model.VM{
			VM1: model.VM1{
				VM0:  model.Resource{ID: testRef.ID, Path: "/DC0/vm/apps/web-01"},
				Host: "host-1",
				Disks: []vspheremodel.Disk{
					{
						Key:       2000,
						File:      "[datastore1] web-01/disk-0.vmdk",
						Serial:    "6000C297-7d53-fad7-e8b4-5194193802f7",
						Capacity:  16 << 30,
						Datastore: vspheremodel.Ref{Kind: vspheremodel.DsKind, ID: "ds-1"},
					},
				},
			},
			// The source VM's own NIC. Nothing reads it; it is here so that
			// a build taking its network from the source VM would be caught.
			NICs: []vspheremodel.NIC{
				{Network: vspheremodel.Ref{Kind: vspheremodel.NetKind, ID: "net-1"}, Index: 0},
			},
		},
	}
}

// vmParent sets the source VM's parent.
func (r *fakeInventory) vmParent(kind, id string) *fakeInventory {
	r.vm.Parent = vspheremodel.Ref{Kind: kind, ID: id}
	return r
}

func TestPlacementCopiesResourcePoolOverride(t *testing.T) {
	const pool = "resgroup-75"
	template := testCopyApplianceTemplate()
	template.Spec.ResourcePool = &ref.Ref{ID: pool, Name: "another-pool"}
	appliance, err := (&Builder{Provider: testProvider()}).Check(template)
	if err != nil {
		t.Fatalf("placement: %v", err)
	}
	if appliance.Spec.ResourcePoolID() != pool {
		t.Errorf("ResourcePool.ID = %q, want %q", appliance.Spec.ResourcePoolID(), pool)
	}
}

func TestBuildRejectsAnUnscopedProvider(t *testing.T) {
	provider := testProvider()
	delete(provider.Spec.Settings, api.Datacenter)
	_, err := (&Builder{Provider: provider}).Appliance(testCopyApplianceTemplate(), testRef, testMigrationUID)
	if err == nil || !strings.Contains(err.Error(), "spec.settings.datacenter") {
		t.Fatalf("build error = %v, want missing provider datacenter", err)
	}
}

// The appliance takes nothing but disks from the VM it serves, so a source VM
// with no host and no folder of its own still places.
func TestAttachDisksIsAllTheSourceVMContributes(t *testing.T) {
	withSettings(t, testSettings())
	inventory := testInventory().vmParent("VirtualApp", "vapp-1")
	inventory.vm.Host = ""

	appliance, err := (&Builder{Provider: testProvider(), Inventory: inventory}).Appliance(testCopyApplianceTemplate(), testRef, testMigrationUID)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if appliance.Spec.Folder.ID != "group-v20" {
		t.Errorf("Folder.ID = %q, want the template's", appliance.Spec.Folder.ID)
	}
	if len(appliance.Spec.AttachDisks) != 1 {
		t.Fatalf("AttachDisks = %+v, want the source VM's one disk", appliance.Spec.AttachDisks)
	}
	if appliance.Spec.AttachDisks[0].VMDKPath != "[datastore1] web-01/disk-0.vmdk" {
		t.Errorf("AttachDisks[0].VMDKPath = %q, want the source VM's",
			appliance.Spec.AttachDisks[0].VMDKPath)
	}
}

func TestBuildRejectsAnUnknownSourceVM(t *testing.T) {
	withSettings(t, testSettings())
	inventory := testInventory()

	_, err := (&Builder{Provider: testProvider(), Inventory: inventory}).Appliance(testCopyApplianceTemplate(), ref.Ref{ID: "vm-404"}, testMigrationUID)
	if err == nil {
		t.Fatal("build succeeded for a VM that is not in the inventory")
	}
	if !strings.Contains(err.Error(), "vm-404") {
		t.Errorf("error = %q, want it to name the missing VM", err)
	}
}

func testCopyApplianceTemplate() *api.CopyApplianceTemplate {
	return &api.CopyApplianceTemplate{
		ObjectMeta: meta.ObjectMeta{Namespace: "forklift", Name: "vcenter-copy-appliance-template"},
		Spec: api.CopyApplianceTemplateSpec{
			TemplateName: "vcenter-copy-appliance-template",
			Folder:       ref.Ref{ID: "group-v20", Name: "/DC0/vm/templates"},
			Datastore:    ref.Ref{ID: "datastore-41", Name: "templates"},
		},
		Status: api.CopyApplianceTemplateStatus{
			Phase:    api.CopyApplianceTemplatePhaseSucceeded,
			Template: api.TemplateStatus{Moref: "vm-900"},
		},
	}
}

func testProvider() *api.Provider {
	vsphere := api.VSphere
	return &api.Provider{
		ObjectMeta: meta.ObjectMeta{
			Name:      "vcenter",
			Namespace: "forklift",
			UID:       types.UID("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"),
		},
		Spec: api.ProviderSpec{Type: &vsphere, Settings: map[string]string{api.Datacenter: "DC0"}},
		Status: api.ProviderStatus{
			CopyApplianceSSHPrivateSecret: "copy-appliance-ssh-keys-vcenter-private",
			CopyApplianceSSHPublicSecret:  "copy-appliance-ssh-keys-vcenter-public",
		},
	}
}

// withSettings installs appliance settings for the duration of a test.
func withSettings(t testing.TB, applied settings.CopyAppliance) {
	t.Helper()
	previous := Settings.CopyAppliance
	Settings.CopyAppliance = applied
	t.Cleanup(func() { Settings.CopyAppliance = previous })
}

func testSettings() settings.CopyAppliance {
	return settings.CopyAppliance{
		SSHUser: "root",
	}
}

func TestBuild(t *testing.T) {
	withSettings(t, testSettings())
	inventory := testInventory()
	provider := testProvider()

	appliance, err := (&Builder{Provider: provider, Inventory: inventory}).Appliance(testCopyApplianceTemplate(), testRef, testMigrationUID)
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	if appliance.Namespace != "forklift" {
		t.Errorf("Namespace = %q, want the provider's", appliance.Namespace)
	}
	// The API server names it; the appliance VM is cloned under that name.
	if appliance.Name != "" {
		t.Errorf("Name = %q, want it left for the API server", appliance.Name)
	}
	if appliance.GenerateName == "" {
		t.Error("GenerateName is empty, want a prefix for the API server")
	}
	if len(appliance.GenerateName)+generatedNameSuffixLength > maxVMNameLength {
		t.Errorf("GenerateName %q generates a name vCenter would refuse", appliance.GenerateName)
	}

	// The labels are the appliance's identity: this is the set every lookup
	// selects on, so it has to be exactly what the Labeler produces.
	labeler := Labeler{}
	wantLabels := labeler.ApplianceLabels(provider, testMigrationUID, testRef.ID)
	if !reflect.DeepEqual(appliance.Labels, wantLabels) {
		t.Errorf("Labels = %v, want %v", appliance.Labels, wantLabels)
	}

	spec := appliance.Spec
	if spec.CopyApplianceTemplate.Namespace != "forklift" || spec.CopyApplianceTemplate.Name != "vcenter-copy-appliance-template" {
		t.Errorf("CopyApplianceTemplate = %v, want forklift/vcenter-copy-appliance-template", spec.CopyApplianceTemplate)
	}
	// The copy appliance template build injects the matching public key; the private
	// half and the certificates live with the provider.
	if spec.Secret.Namespace != "forklift" || spec.Secret.Name != "copy-appliance-ssh-keys-vcenter-private" {
		t.Errorf("Secret = %v, want the copyApplianceTemplate private secret in the provider namespace", spec.Secret)
	}
	if len(spec.AttachDisks) != 1 {
		t.Fatalf("AttachDisks = %+v, want one disk from inventory", spec.AttachDisks)
	}
	if spec.AttachDisks[0].VMDKPath != "[datastore1] web-01/disk-0.vmdk" {
		t.Errorf("AttachDisks[0].VMDKPath = %q", spec.AttachDisks[0].VMDKPath)
	}
	if spec.AttachDisks[0].Serial != "6000C297-7d53-fad7-e8b4-5194193802f7" {
		t.Errorf("AttachDisks[0].Serial = %q", spec.AttachDisks[0].Serial)
	}
	// Placement is the template's; only the disks above are the source VM's.
	if spec.Folder.ID != "group-v20" || spec.Datastore.ID != "datastore-41" {
		t.Errorf("placement = (%q, %q), want the template's", spec.Folder.ID, spec.Datastore.ID)
	}
}

func TestBuildRejectsANonVSphereProvider(t *testing.T) {
	withSettings(t, testSettings())
	inventory := testInventory()
	provider := testProvider()
	ovirt := api.OVirt
	provider.Spec.Type = &ovirt

	_, err := (&Builder{Provider: provider, Inventory: inventory}).Appliance(testCopyApplianceTemplate(), testRef, testMigrationUID)
	if err == nil {
		t.Fatal("build succeeded for an oVirt provider")
	}
	if !strings.Contains(err.Error(), "only supported for vSphere") {
		t.Errorf("error = %q, want it to say vSphere only", err)
	}
}
