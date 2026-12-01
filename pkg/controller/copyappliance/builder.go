package copyappliance

import (
	"fmt"
	"path"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	vspheremodel "github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// Builder builds an uncreated CopyAppliance from aPowerOn:  !encrypted copy appliance template.
type Builder struct {
	Provider  *api.Provider
	Inventory web.Client
	Labeler   Labeler
}

func NewBuilder(provider *api.Provider) (*Builder, error) {
	inventory, err := web.NewClient(provider)
	if err != nil {
		return nil, liberr.Wrap(err)
	}
	return &Builder{Provider: provider, Inventory: inventory}, nil
}

// Appliance builds a CopyAppliance that attaches the source VM's disks.
func (r *Builder) Appliance(copyApplianceTemplate *api.CopyApplianceTemplate, vmRef ref.Ref, migrationUID types.UID) (*api.CopyAppliance, error) {
	appliance, err := r.build(copyApplianceTemplate)
	if err != nil {
		return nil, err
	}
	if err = r.attachDisks(vmRef, &appliance.Spec); err != nil {
		return nil, err
	}
	appliance.GenerateName = appliancePrefix + vmRef.ID + "-"
	appliance.Labels = r.Labeler.ApplianceLabels(r.Provider, migrationUID, vmRef.ID)
	return appliance, nil
}

// Check builds a CopyAppliance with no attached disks (provider readiness probe).
func (r *Builder) Check(copyApplianceTemplate *api.CopyApplianceTemplate) (*api.CopyAppliance, error) {
	appliance, err := r.build(copyApplianceTemplate)
	if err != nil {
		return nil, err
	}
	appliance.GenerateName = checkPrefix
	appliance.Labels = r.Labeler.CheckLabels(r.Provider)
	return appliance, nil
}

func (r *Builder) build(copyApplianceTemplate *api.CopyApplianceTemplate) (*api.CopyAppliance, error) {
	provider := r.Provider
	if provider.Type() != api.VSphere {
		return nil, liberr.New(fmt.Sprintf(
			"copy appliances are only supported for vSphere providers; %s is %s",
			provider.Name, provider.Type()))
	}
	if provider.Status.CopyApplianceSSHPrivateSecret == "" {
		return nil, liberr.New(
			"provider has no copyApplianceTemplate SSH private secret yet",
			"provider", provider.Name)
	}

	spec := api.CopyApplianceSpec{
		Provider: core.ObjectReference{
			Namespace: provider.Namespace,
			Name:      provider.Name,
		},
		Secret: core.ObjectReference{
			Namespace: provider.Namespace,
			Name:      provider.Status.CopyApplianceSSHPrivateSecret,
		},
	}
	if err := r.placement(copyApplianceTemplate, &spec); err != nil {
		return nil, err
	}
	return &api.CopyAppliance{
		ObjectMeta: meta.ObjectMeta{Namespace: provider.Namespace},
		Spec:       spec,
	}, nil
}

// placement copies the template placement and provider pool override, and resolves the template's datacenter.
func (r *Builder) placement(copyApplianceTemplate *api.CopyApplianceTemplate, spec *api.CopyApplianceSpec) error {
	spec.Folder = copyApplianceTemplate.Spec.Folder
	spec.Datastore = copyApplianceTemplate.Spec.Datastore
	spec.Template = path.Join(copyApplianceTemplate.Spec.Folder, copyApplianceTemplate.Spec.TemplateName)
	spec.ResourcePool = r.Provider.Setting(api.CopyApplianceResourcePool)

	moRef := copyApplianceTemplate.Status.Template.Moref
	if moRef == "" {
		return liberr.New(fmt.Sprintf(
			"copy appliance template %s has no moref to place the appliance from",
			copyApplianceTemplate.Name))
	}
	vm := &model.VM{}
	if err := r.Inventory.Find(vm, ref.Ref{ID: moRef}); err != nil {
		return liberr.Wrap(err, "template", moRef)
	}
	if vm.Parent.Kind != vspheremodel.FolderKind {
		return liberr.New(fmt.Sprintf(
			"VM %s is not in an inventory folder; its parent is a %s",
			vm.ID, vm.Parent.Kind))
	}

	folder := &model.Folder{}
	if err := r.Inventory.Get(folder, vm.Parent.ID); err != nil {
		return err
	}
	if folder.Datacenter == "" {
		return liberr.New(fmt.Sprintf("folder %s is not under a datacenter", folder.ID))
	}
	datacenter := &model.Datacenter{}
	if err := r.Inventory.Get(datacenter, folder.Datacenter); err != nil {
		return err
	}
	spec.Datacenter = datacenter.Path
	return nil
}

func (r *Builder) attachDisks(vmRef ref.Ref, spec *api.CopyApplianceSpec) error {
	vm := &model.VM{}
	if err := r.Inventory.Find(vm, vmRef); err != nil {
		return liberr.Wrap(err, "vm", vmRef.String())
	}
	for _, disk := range vm.Disks {
		if disk.Shared || disk.RDM || disk.File == "" {
			continue
		}
		spec.AttachDisks = append(spec.AttachDisks, api.AttachedDisk{
			VMDKPath: disk.File,
			DiskKey:  disk.Key,
			Serial:   disk.Serial,
			Capacity: disk.Capacity,
		})
	}
	return nil
}
