package ocp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	planapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	utils "github.com/kubev2v/forklift/pkg/controller/plan/util"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/ocp"
	ocpclient "github.com/kubev2v/forklift/pkg/lib/client/openshift"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libitr "github.com/kubev2v/forklift/pkg/lib/itinerary"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	cnv "kubevirt.io/api/core/v1"
	export "kubevirt.io/api/export/v1beta1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Network types
const (
	Pod     = "pod"
	Multus  = "multus"
	Ignored = "ignored"
)

type Builder struct {
	*plancontext.Context
	sourceClient client.Client
}

// ConfigMap implements base.Builder
func (r *Builder) ConfigMap(vmRef ref.Ref, secret *core.Secret, object *core.ConfigMap) error {
	vmExport := &export.VirtualMachineExport{}
	r.Log.Info("Fetching vmExport", "vmRef", vmRef)

	key := client.ObjectKey{
		Namespace: vmRef.Namespace,
		Name:      vmRef.Name,
	}
	err := r.sourceClient.Get(context.TODO(), key, vmExport)
	if err != nil {
		r.Log.Error(err, "Failed to get VM-export ConfigMap")
		return liberr.Wrap(err)
	}

	// For Skipped exports (e.g., ContainerDisk-only VMs), no cert to provide
	if vmExport.Status != nil && vmExport.Status.Phase == export.Skipped {
		r.Log.Info("VMExport is skipped, no ConfigMap cert needed", "vmRef", vmRef)
		return nil
	}

	links := vmExport.Status.Links
	if links.External != nil {
		object.Data = map[string]string{
			"ca.pem": links.External.Cert,
		}
	} else {
		return liberr.Wrap(fmt.Errorf("failed to get external link from VM-exports"))
	}

	return nil
}

// DataVolumes implements base.Builder
func (r *Builder) DataVolumes(vmRef ref.Ref, secret *core.Secret, configMap *core.ConfigMap, dvTemplate *cdi.DataVolume, vddkConfigMap *core.ConfigMap) (dvs []cdi.DataVolume, err error) {
	vmExport := &export.VirtualMachineExport{}
	key := client.ObjectKey{
		Namespace: vmRef.Namespace,
		Name:      vmRef.Name,
	}

	err = r.sourceClient.Get(context.TODO(), key, vmExport)
	if err != nil {
		r.Log.Error(err, "Failed to get VM-export ConfigMap")
		return nil, liberr.Wrap(err)
	}

	// For Skipped exports (e.g., ContainerDisk-only VMs), no volumes to transfer
	if vmExport.Status != nil && vmExport.Status.Phase == export.Skipped {
		r.Log.Info("VMExport is skipped, no DataVolumes to create", "vmRef", vmRef)
		return []cdi.DataVolume{}, nil
	}

	// Build storage map
	storageMap := map[string]v1beta1.DestinationStorage{}
	for _, storage := range r.Map.Storage.Spec.Map {
		storageMap[storage.Source.Name] = storage.Destination
	}

	certConfigMap := configMap.Name
	if len(vmExport.Status.Links.External.Volumes) > 0 {
		probeURL, _, ok := selectExportFormat(vmExport.Status.Links.External.Volumes[0].Formats)
		if !ok {
			return nil, liberr.Wrap(fmt.Errorf("failed to get export URL, available formats: %v",
				vmExport.Status.Links.External.Volumes[0].Formats))
		}
		caCert, certErr := tlsCertForExport(probeURL, vmExport.Status.Links.External.Cert)
		if certErr != nil {
			return nil, liberr.Wrap(certErr)
		}
		if caCert == "" {
			r.Log.Info("VMExport cert does not verify export endpoint, using system CA certificates")
			certConfigMap = ""
		}
	}

	dataVolumes := []cdi.DataVolume{}
	for diskIndex, volume := range vmExport.Status.Links.External.Volumes {
		// Get PVC
		pvc := &core.PersistentVolumeClaim{}
		err = r.sourceClient.Get(context.TODO(), client.ObjectKey{Namespace: vmRef.Namespace, Name: volume.Name}, pvc)
		if err != nil {
			return nil, liberr.Wrap(err)
		}

		size := RequestSize(pvc, nil)
		dataVolume := dvTemplate.DeepCopy()
		dataVolume.GenerateName = ""

		pvcNameTemplate := planbase.GetPVCNameTemplate(r.Plan, vmRef.ID)
		useGenerateName := planbase.GetPVCNameTemplateUseGenerateName(r.Plan)
		if err = r.setPVCNameFromTemplate(&dataVolume.ObjectMeta, vmRef, pvc, diskIndex, pvcNameTemplate, useGenerateName); err != nil {
			return nil, liberr.Wrap(err, "failed to generate PVC name from template")
		}

		dataVolume.Annotations[planbase.AnnDiskSource] = fmt.Sprintf("%s/%s", pvc.Namespace, pvc.Name)
		dataVolume.Annotations[planbase.AnnDiskIndex] = fmt.Sprintf("%d", diskIndex)

		url, contentType, ok := selectExportFormat(volume.Formats)
		if !ok {
			return nil, liberr.Wrap(fmt.Errorf("failed to get export URL, available formats: %v", volume.Formats))
		}
		destStorage := storageMap[*pvc.Spec.StorageClassName]
		dataVolume.Spec = *createDataVolumeSpec(size, destStorage, url, certConfigMap, secret.Name, contentType, pvc)

		err = r.Destination.Create(context.TODO(), dataVolume, &client.CreateOptions{})
		if err != nil {
			if !errors.IsAlreadyExists(err) {
				r.Log.Error(err, "Failed to create DataVolume")
				return nil, liberr.Wrap(err)
			}
		}

		dataVolumes = append(dataVolumes, *dataVolume)
	}

	return dataVolumes, nil
}

// selectExportFormat prefers a kubevirt disk image export when available.
// Virtiofs / filesystem PVC volumes only expose ArchiveGz (tar.gz); those must be
// imported with CDI contentType=archive so the destination PVC gets extracted files
// rather than a disk.img.
func selectExportFormat(formats []export.VirtualMachineExportVolumeFormat) (url string, contentType cdi.DataVolumeContentType, ok bool) {
	var archiveURL string
	for _, format := range formats {
		switch format.Format {
		case export.KubeVirtGz:
			return format.Url, cdi.DataVolumeKubeVirt, true
		case export.ArchiveGz:
			archiveURL = format.Url
		}
	}
	if archiveURL != "" {
		return archiveURL, cdi.DataVolumeArchive, true
	}
	return "", "", false
}

// PodEnvironment implements base.Builder
func (*Builder) PodEnvironment(vmRef ref.Ref, sourceSecret *core.Secret) (env []core.EnvVar, err error) {
	return nil, nil
}

// ResolveDataVolumeIdentifier implements base.Builder
func (*Builder) ResolveDataVolumeIdentifier(dv *cdi.DataVolume) string {
	return dv.Annotations[planbase.AnnDiskSource]
}

// ResolvePersistentVolumeClaimIdentifier implements base.Builder
func (*Builder) ResolvePersistentVolumeClaimIdentifier(pvc *core.PersistentVolumeClaim) string {
	return ""
}

// Secret implements base.Builder
func (r *Builder) Secret(vmRef ref.Ref, in *core.Secret, object *core.Secret) error {
	vmExport := &export.VirtualMachineExport{}
	err := r.sourceClient.Get(context.Background(), client.ObjectKey{Namespace: vmRef.Namespace, Name: vmRef.Name}, vmExport)
	if err != nil {
		r.Log.Error(err, "Failed to get VM-export Secret")
		return liberr.Wrap(err)
	}

	// For Skipped exports (e.g., ContainerDisk-only VMs), no token secret
	if vmExport.Status != nil && vmExport.Status.Phase == export.Skipped {
		r.Log.Info("VMExport is skipped, no Secret token needed", "vmRef", vmRef)
		return nil
	}

	// Export pod is ready
	// Create config maps with CA on the destination
	// Read secret token
	if vmExport.Status.TokenSecretRef == nil {
		r.Log.Error(err, "Token secret ref is nil")
		return liberr.Wrap(err, "Token secret ref is nil")
	}
	tokenSecret := &core.Secret{}
	err = r.sourceClient.Get(context.Background(), client.ObjectKey{Namespace: vmRef.Namespace, Name: *vmExport.Status.TokenSecretRef}, tokenSecret)
	if err != nil {
		return liberr.Wrap(err)
	}

	// Create secret token header
	object.StringData = map[string]string{
		"token": fmt.Sprintf("x-kubevirt-export-token:%s", tokenSecret.Data["token"]),
	}

	return nil
}

// Tasks implements base.Builder
func (r *Builder) Tasks(vmRef ref.Ref) (list []*planapi.Task, err error) {
	vm := &cnv.VirtualMachine{}
	key := client.ObjectKey{
		Namespace: vmRef.Namespace,
		Name:      vmRef.Name,
	}

	err = r.sourceClient.Get(context.TODO(), key, vm)
	if err != nil {
		return nil, liberr.Wrap(err)
	}

	for _, vol := range vm.Spec.Template.Spec.Volumes {
		var size resource.Quantity
		var volName, volNamespace string
		switch {
		case vol.PersistentVolumeClaim != nil:
			pvc := &core.PersistentVolumeClaim{}
			err = r.sourceClient.Get(context.TODO(), client.ObjectKey{Namespace: vmRef.Namespace, Name: vol.PersistentVolumeClaim.ClaimName}, pvc)
			if err != nil {
				return nil, liberr.Wrap(err)
			}
			volName = pvc.Name
			volNamespace = pvc.Namespace
			size = RequestSize(pvc, nil)
		case vol.DataVolume != nil:
			pvc := &core.PersistentVolumeClaim{}
			err = r.sourceClient.Get(context.TODO(), client.ObjectKey{Namespace: vmRef.Namespace, Name: vol.DataVolume.Name}, pvc)
			if err != nil {
				return nil, liberr.Wrap(err)
			}
			volName = pvc.Name
			volNamespace = pvc.Namespace
			size = RequestSize(pvc, nil)
		default:
			r.Log.Info("Unsupported volume type", "type", vol.VolumeSource)
			continue
		}

		mB := size.Value() / 1024 / 1024
		list = append(
			list,
			&planapi.Task{
				Name: fmt.Sprintf("%s/%s", volNamespace, volName),
				Progress: libitr.Progress{
					Total: mB,
				},
				Annotations: map[string]string{
					"unit": "MB",
				},
			})
	}

	return
}

func (r *Builder) PreferenceName(vmRef ref.Ref, configMap *core.ConfigMap) (name string, err error) {
	// The VM is built from configuration, we don't need the preference
	err = liberr.New("preferences are not used by this provider")
	return
}

// TemplateLabels implements base.Builder
func (r *Builder) TemplateLabels(vmRef ref.Ref) (labels map[string]string, err error) {
	// The VM is build from configuration, we don't need the label
	err = liberr.New("templates are not used by this provider")
	return
}

// VirtualMachine implements base.Builder
func (r *Builder) VirtualMachine(vmRef ref.Ref, object *cnv.VirtualMachineSpec, persistentVolumeClaims []*core.PersistentVolumeClaim, usesInstanceType bool, sortVolumesByLibvirt bool) error {
	sourceVm, err := r.getSourceVmFromDefinition(vmRef)
	if err != nil {
		return liberr.Wrap(err)
	}

	targetVmSpec := sourceVm.Spec.DeepCopy()
	object.Template = targetVmSpec.Template
	// Preserve DataVolumeTemplates from source VM to maintain user workflows
	// that may expect the VM's DataVolume to be present
	object.DataVolumeTemplates = targetVmSpec.DataVolumeTemplates

	// Sanitize DataVolumeTemplates to prevent conflicts with Forklift-created DataVolumes:
	// 1. Match template names to the destination PVC names (Forklift creates DataVolumes with Name = pvc.Name)
	// 2. Mark templates externally populated so KubeVirt accepts them and CDI does not
	//    re-import from source-cluster HTTP/registry/PVC references
	// 3. Ensure namespace is set correctly (will be set by KubeVirt to match VM namespace)
	// 4. Update volume references to match renamed DataVolumeTemplates
	r.sanitizeDataVolumeTemplates(sourceVm, object.DataVolumeTemplates, object, persistentVolumeClaims)

	r.mapNetworks(sourceVm, targetVmSpec)
	r.mapVolumes(sourceVm, targetVmSpec, persistentVolumeClaims)
	if usesInstanceType {
		planbase.ClearInstanceTypeConflicts(object)
	}

	return nil
}

// sanitizeDataVolumeTemplates ensures DataVolumeTemplates are compatible with Forklift-created DataVolumes.
// Forklift creates DataVolumes with Name = pvc.Name, so templates must match these names.
// Templates are marked externally populated (source cleared, PVC dataSource set to the
// destination PVC) so KubeVirt accepts them and CDI does not re-import from the source cluster.
// Volume references are updated to match any renamed DataVolumeTemplates.
func (r *Builder) sanitizeDataVolumeTemplates(sourceVm *cnv.VirtualMachine, templates []cnv.DataVolumeTemplateSpec, object *cnv.VirtualMachineSpec, persistentVolumeClaims []*core.PersistentVolumeClaim) {
	// Destination PVC name keyed by AnnDiskSource (source namespace/name).
	destPVCBySourceID := make(map[string]string)
	for _, pvc := range persistentVolumeClaims {
		if source, ok := pvc.Annotations[planbase.AnnDiskSource]; ok {
			destPVCBySourceID[source] = pvc.Name
		}
	}

	// DataVolumeTemplates are referenced by vol.DataVolume.Name, so key the PVC
	// lookup by that name instead of scanning volumes again for each template.
	dataVolumeToPVCName := make(map[string]string)
	for _, vol := range sourceVm.Spec.Template.Spec.Volumes {
		if vol.DataVolume == nil {
			continue
		}
		sourcePVCName := r.sourcePVCNameForDataVolume(sourceVm, vol.DataVolume.Name)
		targetPVCName := sourcePVCName
		if destName, ok := destPVCBySourceID[fmt.Sprintf("%s/%s", sourceVm.Namespace, sourcePVCName)]; ok {
			targetPVCName = destName
		}
		dataVolumeToPVCName[vol.DataVolume.Name] = targetPVCName
	}

	// Track template name changes so we can update volume references
	templateNameMap := make(map[string]string) // old name -> new name

	// Sanitize each template
	for i := range templates {
		template := &templates[i]
		oldName := template.Name
		targetPVCName := dataVolumeToPVCName[template.Name]

		// Forklift creates DataVolumes with Name = pvc.Name, so the template must match.
		if targetPVCName != "" && template.Name != targetPVCName {
			template.Name = targetPVCName
			templateNameMap[oldName] = targetPVCName
			r.Log.V(1).Info("Updated DataVolumeTemplate name to match Forklift-created DataVolume",
				"oldName", oldName, "newName", template.Name, "pvcName", targetPVCName)
		} else if targetPVCName == "" && template.GenerateName != "" {
			r.Log.Info("DataVolumeTemplate has GenerateName but no matching volume found, "+
				"template may not match Forklift-created DataVolume",
				"generateName", template.GenerateName, "templateName", template.Name)
		}
		if template.GenerateName != "" {
			template.GenerateName = ""
		}

		// KubeVirt requires Source, SourceRef, or an external population (PVC/Storage dataSource).
		// Point the dataSource at the destination PVC Forklift already populated and drop the
		// source-cluster import spec so CDI does not import it again.
		populatedName := targetPVCName
		if populatedName == "" {
			populatedName = template.Name
		}
		markDataVolumeExternallyPopulated(&template.Spec, populatedName)

		// Ensure namespace is empty - KubeVirt will set it to match the VM namespace
		template.Namespace = ""
	}

	// Update volume references to match renamed DataVolumeTemplates
	// Volumes that reference DataVolumes by name need to be updated if the template name changed
	if len(templateNameMap) > 0 && object.Template != nil {
		for i := range object.Template.Spec.Volumes {
			vol := &object.Template.Spec.Volumes[i]
			if vol.DataVolume != nil {
				if newName, renamed := templateNameMap[vol.DataVolume.Name]; renamed {
					oldDVName := vol.DataVolume.Name
					vol.DataVolume.Name = newName
					r.Log.V(1).Info("Updated volume DataVolume reference to match renamed template",
						"volumeName", vol.Name, "oldDVName", oldDVName, "newDVName", newName)
				}
			}
		}
	}
}

// sourcePVCNameForDataVolume returns the PVC created by the source DataVolume.
// DataVolume name is used when the source object or its claim name is unavailable.
func (r *Builder) sourcePVCNameForDataVolume(sourceVm *cnv.VirtualMachine, dataVolumeName string) string {
	dv := &cdi.DataVolume{}
	err := r.sourceClient.Get(context.TODO(), client.ObjectKey{
		Namespace: sourceVm.Namespace,
		Name:      dataVolumeName,
	}, dv)
	if err != nil {
		r.Log.V(1).Info("Could not find source DataVolume, using DataVolume name as PVC name",
			"dataVolume", dataVolumeName, "error", err)
		return dataVolumeName
	}
	if dv.Status.ClaimName != "" {
		return dv.Status.ClaimName
	}
	return dataVolumeName
}

// markDataVolumeExternallyPopulated drops source-cluster import specs and points the
// template at the PVC Forklift already populated. KubeVirt treats a PVC or Storage
// dataSource as external population and rejects a template that has neither that nor a source.
func markDataVolumeExternallyPopulated(spec *cdi.DataVolumeSpec, pvcName string) {
	spec.Source = nil
	spec.SourceRef = nil
	if pvcName == "" {
		return
	}
	apiGroup := ""
	dataSource := &core.TypedLocalObjectReference{
		APIGroup: &apiGroup,
		Kind:     "PersistentVolumeClaim",
		Name:     pvcName,
	}
	switch {
	case spec.PVC != nil:
		spec.PVC.DataSource = dataSource
		spec.PVC.DataSourceRef = nil
	case spec.Storage != nil:
		spec.Storage.DataSource = dataSource
		spec.Storage.DataSourceRef = nil
	}
}

// ConfigMaps builds CRs for each of the ConfigMaps that the source VM depends upon.
// Migration labels are set to track when they were first created, but since these may be
// used by more than one VM they are not labeled with the VM id.
func (r *Builder) ConfigMaps(vmRef ref.Ref) (list []core.ConfigMap, err error) {
	virtualMachine := &model.VM{}
	err = r.Source.Inventory.Find(virtualMachine, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}
	sources := []types.NamespacedName{}
	for _, vol := range virtualMachine.Object.Spec.Template.Spec.Volumes {
		switch {
		case vol.ConfigMap != nil:
			key := types.NamespacedName{Namespace: virtualMachine.Namespace, Name: vol.ConfigMap.Name}
			sources = append(sources, key)
		case vol.Sysprep != nil:
			if vol.Sysprep.ConfigMap != nil {
				key := types.NamespacedName{Namespace: virtualMachine.Namespace, Name: vol.Sysprep.ConfigMap.Name}
				sources = append(sources, key)
			}
		default:
			continue
		}
	}
	for _, key := range sources {
		source := &core.ConfigMap{}
		err = r.sourceClient.Get(context.Background(), key, source)
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
		target := core.ConfigMap{}
		target.Name = source.Name
		target.Namespace = r.Plan.Spec.TargetNamespace
		target.Data = source.Data
		target.BinaryData = source.BinaryData
		target.Immutable = source.Immutable
		target.SetLabels(source.GetLabels())
		r.Labeler.SetLabels(&target, r.Labeler.MigrationLabels())
		target.SetAnnotations(source.GetAnnotations())
		r.Labeler.SetAnnotation(&target, planbase.AnnSource, key.String())
		list = append(list, target)
	}
	return
}

// Secrets builds CRs for each of the Secrets that the source VM depends upon.
// Migration labels are set to track when they were first created, but since these may be
// used by more than one VM they are not labeled with the VM id.
func (r *Builder) Secrets(vmRef ref.Ref) (list []core.Secret, err error) {
	virtualMachine := &model.VM{}
	err = r.Source.Inventory.Find(virtualMachine, vmRef)
	if err != nil {
		err = liberr.Wrap(err, "vm", vmRef.String())
		return
	}
	sources := []types.NamespacedName{}
	for _, cred := range virtualMachine.Object.Spec.Template.Spec.AccessCredentials {
		switch {
		case cred.SSHPublicKey != nil:
			if cred.SSHPublicKey.Source.Secret != nil {
				key := types.NamespacedName{Namespace: virtualMachine.Namespace, Name: cred.SSHPublicKey.Source.Secret.SecretName}
				sources = append(sources, key)
			}
		case cred.UserPassword != nil:
			if cred.UserPassword.Source.Secret != nil {
				key := types.NamespacedName{Namespace: virtualMachine.Namespace, Name: cred.UserPassword.Source.Secret.SecretName}
				sources = append(sources, key)
			}
		}
	}
	for _, vol := range virtualMachine.Object.Spec.Template.Spec.Volumes {
		switch {
		case vol.Secret != nil:
			key := types.NamespacedName{Namespace: virtualMachine.Namespace, Name: vol.Secret.SecretName}
			sources = append(sources, key)
		case vol.CloudInitNoCloud != nil:
			if vol.CloudInitNoCloud.UserDataSecretRef != nil {
				key := types.NamespacedName{Namespace: virtualMachine.Namespace, Name: vol.CloudInitNoCloud.UserDataSecretRef.Name}
				sources = append(sources, key)
			}
			if vol.CloudInitNoCloud.NetworkDataSecretRef != nil {
				key := types.NamespacedName{Namespace: virtualMachine.Namespace, Name: vol.CloudInitNoCloud.NetworkDataSecretRef.Name}
				sources = append(sources, key)
			}
		case vol.CloudInitConfigDrive != nil:
			if vol.CloudInitConfigDrive.UserDataSecretRef != nil {
				key := types.NamespacedName{Namespace: virtualMachine.Namespace, Name: vol.CloudInitConfigDrive.UserDataSecretRef.Name}
				sources = append(sources, key)
			}
			if vol.CloudInitConfigDrive.NetworkDataSecretRef != nil {
				key := types.NamespacedName{Namespace: virtualMachine.Namespace, Name: vol.CloudInitConfigDrive.NetworkDataSecretRef.Name}
				sources = append(sources, key)
			}
		case vol.Sysprep != nil:
			if vol.Sysprep.Secret != nil {
				key := types.NamespacedName{Namespace: virtualMachine.Namespace, Name: vol.Sysprep.Secret.Name}
				sources = append(sources, key)
			}
		case vol.ContainerDisk != nil:
			if vol.ContainerDisk.ImagePullSecret != "" {
				key := types.NamespacedName{Namespace: virtualMachine.Namespace, Name: vol.ContainerDisk.ImagePullSecret}
				sources = append(sources, key)
			}
		default:
			continue
		}
	}
	for _, key := range sources {
		source := &core.Secret{}
		err = r.sourceClient.Get(context.Background(), key, source)
		if err != nil {
			err = liberr.Wrap(err)
			return
		}
		target := core.Secret{}
		target.Name = source.Name
		target.Namespace = r.Plan.Spec.TargetNamespace
		target.Data = source.Data
		target.Immutable = source.Immutable
		target.SetLabels(source.GetLabels())
		r.Labeler.SetLabels(&target, r.Labeler.MigrationLabels())
		target.SetAnnotations(source.GetAnnotations())
		r.Labeler.SetAnnotation(&target, planbase.AnnSource, key.String())
		list = append(list, target)
	}
	return
}

func (r *Builder) mapNetworks(sourceVm *cnv.VirtualMachine, targetVmSpec *cnv.VirtualMachineSpec) {
	var networks []cnv.Network
	var interfaces []cnv.Interface

	// Map networks to NICs
	interfacesMap := make(map[string]*cnv.Interface)
	for _, ifc := range sourceVm.Spec.Template.Spec.Domain.Devices.Interfaces {
		currentInterface := ifc
		networkName := ifc.Name
		interfacesMap[networkName] = &currentInterface
	}

	var kInterface *cnv.Interface

	for _, network := range sourceVm.Spec.Template.Spec.Networks {
		targetNetwork := cnv.Network{Name: network.Name}

		kInterface = interfacesMap[network.Name]
		kInterface.Name = network.Name

		switch {
		case network.Multus != nil:
			name, namespace := ocpclient.GetNetworkNameAndNamespace(network.Multus.NetworkName, &ref.Ref{Name: sourceVm.Name, Namespace: sourceVm.Namespace})
			pair, found := r.Map.Network.FindNetworkByNameAndNamespace(namespace, name)
			if !found {
				r.Log.Info("Network not found", "namespace", namespace, "name", name)
				continue
			}

			// Check if the network should be ignored
			if pair.Destination.Type == Ignored {
				r.Log.Info("Network is ignored", "namespace", namespace, "name", name)
				continue
			}

			// Check if the network is mapped to the pod network
			if pair.Destination.Type == Pod {
				targetNetwork.Pod = &cnv.PodNetwork{}
				continue
			}

			targetNetwork.Multus = &cnv.MultusNetwork{
				NetworkName: fmt.Sprintf("%s/%s", pair.Destination.Namespace, pair.Destination.Name),
			}

		case network.Pod != nil:
			pair, found := r.Map.Network.FindNetworkByType(Pod)
			if !found {
				r.Log.Info("Network not found", "type", Pod)
				continue
			}

			// Check if the network should be ignored
			if pair.Destination.Type == Ignored {
				r.Log.Info("Network is ignored", "type", Pod)
				continue
			}

			// Check if the network is mapped to a multus network
			if pair.Destination.Type == Multus {
				targetNetwork.Multus = &cnv.MultusNetwork{
					NetworkName: fmt.Sprintf("%s/%s", pair.Destination.Namespace, pair.Destination.Name),
				}
				continue
			}

			targetNetwork.Pod = &cnv.PodNetwork{}
		default:
			r.Log.Error(nil, "Unknown network type")
			continue
		}

		networks = append(networks, targetNetwork)
		interfaces = append(interfaces, *kInterface)
	}

	targetVmSpec.Template.Spec.Networks = networks
	targetVmSpec.Template.Spec.Domain.Devices.Interfaces = interfaces
}

// mapVolumes updates volume references from source PVC names to target (templated) PVC names.
// It uses the AnnDiskSource annotation on target PVCs to map source PVC identifiers to target PVC names.
func (r *Builder) mapVolumes(sourceVm *cnv.VirtualMachine, targetVmSpec *cnv.VirtualMachineSpec, persistentVolumeClaims []*core.PersistentVolumeClaim) {
	// Build a map from source PVC identifier (namespace/name) to target PVC name
	// using the AnnDiskSource annotation
	pvcMap := make(map[string]string) // sourcePVCIdentifier -> targetPVCName
	for _, pvc := range persistentVolumeClaims {
		if source, ok := pvc.Annotations[planbase.AnnDiskSource]; ok {
			pvcMap[source] = pvc.Name
			r.Log.V(1).Info("Mapped source PVC to target PVC", "source", source, "target", pvc.Name)
		}
	}

	// Update volume references in the target VM spec
	for i, vol := range targetVmSpec.Template.Spec.Volumes {
		var sourceIdentifier string
		switch {
		case vol.PersistentVolumeClaim != nil:
			sourceIdentifier = fmt.Sprintf("%s/%s", sourceVm.Namespace, vol.PersistentVolumeClaim.ClaimName)
			if targetPVCName, found := pvcMap[sourceIdentifier]; found {
				r.Log.Info("Updating PVC volume reference", "source", sourceIdentifier, "target", targetPVCName)
				targetVmSpec.Template.Spec.Volumes[i].PersistentVolumeClaim.ClaimName = targetPVCName
			}
		case vol.DataVolume != nil:
			sourceIdentifier = fmt.Sprintf("%s/%s", sourceVm.Namespace, vol.DataVolume.Name)
			if targetPVCName, found := pvcMap[sourceIdentifier]; found {
				r.Log.Info("Updating DataVolume volume reference", "source", sourceIdentifier, "target", targetPVCName)
				targetVmSpec.Template.Spec.Volumes[i].DataVolume.Name = targetPVCName
			}
		}
	}
}

func (r *Builder) getSourceVmFromDefinition(vmRef ref.Ref) (*cnv.VirtualMachine, error) {
	vme := &export.VirtualMachineExport{}
	if err := r.sourceClient.Get(context.Background(), client.ObjectKey{Namespace: vmRef.Namespace, Name: vmRef.Name}, vme); err != nil {
		return nil, liberr.Wrap(err)
	}

	// For Skipped exports (e.g., ContainerDisk-only VMs), read VM directly from source
	if vme.Status != nil && vme.Status.Phase == export.Skipped {
		sourceVm := &cnv.VirtualMachine{}
		if err := r.sourceClient.Get(context.Background(), client.ObjectKey{Namespace: vmRef.Namespace, Name: vmRef.Name}, sourceVm); err != nil {
			return nil, liberr.Wrap(err, "failed to get source VM for skipped export")
		}
		r.Log.Info("Retrieved VM directly from source for skipped export", "vm", sourceVm.Name)
		return sourceVm, nil
	}

	// Fetch VM manifest from export server
	var vmManifestUrl string
	for _, manifest := range vme.Status.Links.External.Manifests {
		if manifest.Type == export.AllManifests {
			vmManifestUrl = manifest.Url
			break
		}
	}

	caCert, err := tlsCertForExport(vmManifestUrl, vme.Status.Links.External.Cert)
	if err != nil {
		return nil, liberr.Wrap(err)
	}
	var transport *http.Transport
	if caCert != "" {
		caCertPool := x509.NewCertPool()
		if !caCertPool.AppendCertsFromPEM([]byte(caCert)) {
			return nil, liberr.New("failed to parse CA certificate")
		}
		transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: caCertPool}}
	} else {
		r.Log.Info("Certificate from VM export is empty, using system CA certificates")
		transport = &http.Transport{}
	}

	httpClient := &http.Client{Transport: transport}
	req, err := http.NewRequest("GET", vmManifestUrl, nil)
	if err != nil {
		return nil, liberr.Wrap(err, "failed to create http request")
	}

	req.Header.Set("Accept", "application/json")

	// Read token from secret
	token := &core.Secret{}
	key := client.ObjectKey{Namespace: vme.Namespace, Name: *vme.Status.TokenSecretRef}
	err = r.sourceClient.Get(context.Background(), key, token)
	if err != nil {
		return nil, liberr.Wrap(err, "failed to get token secret")
	}

	req.Header.Set("x-kubevirt-export-token", string(token.Data["token"]))

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, liberr.Wrap(err, "failed to get vm manifest")
	}

	if resp.StatusCode != http.StatusOK {
		return nil, liberr.New("failed to get vm manifest", "status", resp.StatusCode)
	}

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, liberr.Wrap(err, "failed to read vm manifest body")
	}

	decode := serializer.NewCodecFactory(scheme.Scheme).UniversalDeserializer().Decode
	obj, _, err := decode(body, nil, nil)
	if err != nil {
		return nil, liberr.Wrap(err, "failed to decode vm manifest")
	}

	switch t := obj.(type) {
	case *core.List:
		for _, item := range t.Items {
			decoded, _, err := decode(item.Raw, nil, nil)
			if err != nil {
				return nil, liberr.Wrap(err, "failed to decode vm manifest")
			}

			switch vm := decoded.(type) {
			case *cnv.VirtualMachine:
				r.Log.Info("Found vm in manifest", "vm", vm)
				return vm, nil
			default:
				continue
			}
		}
	}

	return nil, liberr.New("failed to find vm in manifest")
}

func createDataVolumeSpec(
	size resource.Quantity,
	destStorage v1beta1.DestinationStorage,
	url, certConfigMap, secret string,
	contentType cdi.DataVolumeContentType,
	sourcePVC *core.PersistentVolumeClaim,
) *cdi.DataVolumeSpec {
	storageClassName := destStorage.StorageClass
	httpSource := &cdi.DataVolumeSourceHTTP{
		URL:                url,
		SecretExtraHeaders: []string{secret},
	}
	if certConfigMap != "" {
		httpSource.CertConfigMap = certConfigMap
	}
	spec := &cdi.DataVolumeSpec{
		Source: &cdi.DataVolumeSource{
			HTTP: httpSource,
		},
		Storage: &cdi.StorageSpec{
			Resources: core.VolumeResourceRequirements{
				Requests: core.ResourceList{
					core.ResourceStorage: size,
				},
			},
			StorageClassName: &storageClassName,
		},
	}

	if contentType == cdi.DataVolumeArchive {
		// Archive imports expand a tar.gz into a Filesystem PVC (virtiofs / shared FS volumes).
		spec.ContentType = cdi.DataVolumeArchive
		fsMode := core.PersistentVolumeFilesystem
		spec.Storage.VolumeMode = &fsMode
	} else if destStorage.VolumeMode != "" {
		volumeMode := destStorage.VolumeMode
		spec.Storage.VolumeMode = &volumeMode
	} else if sourcePVC != nil && sourcePVC.Spec.VolumeMode != nil {
		volumeMode := *sourcePVC.Spec.VolumeMode
		spec.Storage.VolumeMode = &volumeMode
	}

	if destStorage.AccessMode != "" {
		spec.Storage.AccessModes = []core.PersistentVolumeAccessMode{destStorage.AccessMode}
	} else if sourcePVC != nil && len(sourcePVC.Spec.AccessModes) > 0 {
		spec.Storage.AccessModes = append([]core.PersistentVolumeAccessMode(nil), sourcePVC.Spec.AccessModes...)
	}

	return spec
}

func (r *Builder) SupportsVolumePopulators() bool {
	return false
}

func (r *Builder) PopulatorVolumes(vmRef ref.Ref, annotations map[string]string, secretName string) (pvcs []*core.PersistentVolumeClaim, err error) {
	err = planbase.VolumePopulatorNotSupportedError
	return
}

func (r *Builder) PopulatorTransferredBytes(persistentVolumeClaim *core.PersistentVolumeClaim) (transferredBytes int64, err error) {
	err = planbase.VolumePopulatorNotSupportedError
	return
}

func (r *Builder) PopulatorOffloadInfo(_ *core.PersistentVolumeClaim) (map[string]string, error) {
	return map[string]string{}, nil
}

func (r *Builder) SetPopulatorDataSourceLabels(vmRef ref.Ref, pvcs []*core.PersistentVolumeClaim) (err error) {
	err = planbase.VolumePopulatorNotSupportedError
	return
}

func (r *Builder) GetPopulatorTaskName(pvc *core.PersistentVolumeClaim) (taskName string, err error) {
	err = planbase.VolumePopulatorNotSupportedError
	return
}

// Build LUN PVs.
func (r *Builder) LunPersistentVolumes(vmRef ref.Ref) (pvs []core.PersistentVolume, err error) {
	// do nothing
	return
}

// Build LUN PVCs.
func (r *Builder) LunPersistentVolumeClaims(vmRef ref.Ref) (pvcs []core.PersistentVolumeClaim, err error) {
	// do nothing
	return
}

// ConversionPodConfig returns provider-specific configuration for the virt-v2v conversion pod.
// OCP provider does not require any special configuration.
func (r *Builder) ConversionPodConfig(_ ref.Ref) (*planbase.ConversionPodConfigResult, error) {
	return &planbase.ConversionPodConfigResult{}, nil
}

func (r *Builder) NetAppShiftPVCs(vmRef ref.Ref, labels map[string]string) ([]core.PersistentVolumeClaim, error) {
	return nil, nil
}

func (r *Builder) CsiImportPVCs(_ ref.Ref, _ map[string]string) ([]core.PersistentVolumeClaim, error) {
	return nil, nil
}

func (r *Builder) AdoptDownloadCookieSecretOwner(_ *cdi.DataVolume) error {
	return nil
}

func (r *Builder) RefreshImportCredentials(_ *cdi.DataVolume) (bool, error) {
	return false, nil
}

func (r *Builder) RefreshPopulatorCredentials(_ *core.PersistentVolumeClaim) (bool, error) {
	return false, nil
}

// setPVCNameFromTemplate generates a PVC name using the configured template
// and sets it on the provided ObjectMeta, including DNS1123 validation.
func (r *Builder) setPVCNameFromTemplate(objectMeta *metav1.ObjectMeta, vmRef ref.Ref, sourcePVC *core.PersistentVolumeClaim, diskIndex int, pvcNameTemplate string, useGenerateName bool) error {
	targetVmName := planbase.ResolveTargetVmName(r.Plan, vmRef.ID, vmRef.Name)

	templateData := &v1beta1.PVCNameTemplateData{
		VmName:             vmRef.Name,
		TargetVmName:       targetVmName,
		PlanName:           r.Plan.Name,
		DiskIndex:          diskIndex,
		VmId:               vmRef.ID,
		SourcePVCName:      sourcePVC.Name,
		SourcePVCNamespace: sourcePVC.Namespace,
	}

	return planbase.SetPVCNameOnObject(objectMeta, pvcNameTemplate, useGenerateName, templateData)
}

// RequestSize returns the target volume size for a source PVC.
// Base size: block source capacity (else request). BLOCK_OVERHEAD only
// when dest (or source if destMode is nil) is block.
func RequestSize(pvc *core.PersistentVolumeClaim, destMode *core.PersistentVolumeMode) resource.Quantity {
	size := pvc.Spec.Resources.Requests[core.ResourceStorage]
	if pvc.Spec.VolumeMode != nil &&
		*pvc.Spec.VolumeMode == core.PersistentVolumeBlock {
		if capacity, found := pvc.Status.Capacity[core.ResourceStorage]; found {
			size = capacity
		}
	}

	mode := destMode
	if mode == nil {
		mode = pvc.Spec.VolumeMode
	}
	if mode != nil && *mode == core.PersistentVolumeBlock {
		sizeBytes := utils.CalculateSpaceWithOverhead(size.Value(), mode)
		return *resource.NewQuantity(sizeBytes, resource.BinarySI)
	}
	return size
}

// NO-OP
func (r *Builder) SourceVMLabelsAndAnnotations(vmRef ref.Ref, tagMapping *v1beta1.TagMapping) (labels map[string]string, annotations map[string]string, sanitizationReport map[string]string, err error) {
	return
}

const exportTLSTimeout = 10 * time.Second

var builderLog = logging.WithName("ocp|builder")

// tlsCertForExport returns providedCert if it verifies exportURL, "" if system CA works instead, or an error if neither works.
func tlsCertForExport(exportURL, providedCert string) (string, error) {
	if providedCert == "" {
		return "", nil
	}
	if exportURL == "" {
		return "", fmt.Errorf("export URL is required to verify VMExport certificate")
	}
	if err := verifyExportTLS(exportURL, providedCert); err == nil {
		return providedCert, nil
	}
	if err := verifyExportTLS(exportURL, ""); err == nil {
		return "", nil
	}
	return "", fmt.Errorf("export endpoint TLS verification failed with VMExport cert and system CA")
}

func verifyExportTLS(exportURL, caPEM string) error {
	u, err := url.Parse(exportURL)
	if err != nil {
		return err
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	addr := net.JoinHostPort(u.Hostname(), port)
	var roots *x509.CertPool
	if caPEM != "" {
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(caPEM)) {
			return fmt.Errorf("failed to parse CA certificate")
		}
	} else {
		roots, err = x509.SystemCertPool()
		if err != nil {
			roots = x509.NewCertPool()
		}
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: exportTLSTimeout}, "tcp", addr, &tls.Config{
		ServerName: u.Hostname(),
		RootCAs:    roots,
	})
	if conn != nil {
		if closeErr := conn.Close(); closeErr != nil {
			builderLog.Info("Failed to close TLS probe connection", "error", closeErr)
		}
	}
	return err
}

func (r *Builder) DomainXML(vmRef ref.Ref, pvcs []*core.PersistentVolumeClaim) (string, error) {
	return "", nil
}
