package copyappliance

import (
	"fmt"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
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
	if _, err := GetDatacenter(provider); err != nil {
		return nil, err
	}
	if provider.Status.CopyApplianceSSHPrivateSecret == "" {
		return nil, liberr.New(
			"provider has no copyApplianceTemplate SSH private secret yet",
			"provider", provider.Name)
	}
	if copyApplianceTemplate.Status.Template.Moref == "" {
		return nil, liberr.New("copy appliance template has no moref", "template", copyApplianceTemplate.Name)
	}

	spec := api.CopyApplianceSpec{
		CopyApplianceTemplate: core.ObjectReference{
			Namespace: copyApplianceTemplate.Namespace,
			Name:      copyApplianceTemplate.Name,
			UID:       copyApplianceTemplate.UID,
		},
		Secret: core.ObjectReference{
			Namespace: provider.Namespace,
			Name:      provider.Status.CopyApplianceSSHPrivateSecret,
		},
		Folder:       copyApplianceTemplate.Spec.Folder,
		Datastore:    copyApplianceTemplate.Spec.Datastore,
		ResourcePool: copyApplianceTemplate.Spec.ResourcePool.DeepCopy(),
	}
	return &api.CopyAppliance{
		ObjectMeta: meta.ObjectMeta{Namespace: provider.Namespace},
		Spec:       spec,
	}, nil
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
