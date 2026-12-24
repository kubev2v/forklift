/*
Copyright 2019 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1beta1

import (
	"context"
	"fmt"
	"slices"

	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/provider"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	core "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Mapped network destination.
type DestinationNetwork struct {
	// Type of network to use for the destination.
	// Valid values:
	// - pod: Use the Kubernetes pod network
	// - multus: Use a Multus additional network
	// - ignored: Network is excluded from mapping
	// +kubebuilder:validation:Enum=pod;multus;ignored
	Type string `json:"type"`
	// The namespace (multus only).
	Namespace string `json:"namespace,omitempty"`
	// The name.
	Name string `json:"name,omitempty"`
}

// NetworkSourceRef extends Ref with an optional VLAN qualifier for network disambiguation.
type NetworkSourceRef struct {
	ref.Ref `json:",inline"`
	// VLAN identifier (numeric string, valid range 1-4094) for network disambiguation.
	// +optional
	// +kubebuilder:validation:Pattern=`^([1-9]|[1-9][0-9]{1,2}|[1-3][0-9]{3}|40[0-8][0-9]|409[0-4])$`
	Vlan string `json:"vlan,omitempty"`
}

// NetworkIPMode defines the guest OS network configuration behavior
// for interfaces mapped through this network pair.
// +kubebuilder:validation:Enum=preserve;dhcp;none
type NetworkIPMode string

const (
	// NetworkIPModePreserve migrates static IP configuration from the source VM.
	NetworkIPModePreserve NetworkIPMode = "preserve"
	// NetworkIPModeDHCP signals the NIC should use DHCP on the target.
	NetworkIPModeDHCP NetworkIPMode = "dhcp"
	// NetworkIPModeNone leaves the NIC untouched — no IP configuration is applied.
	NetworkIPModeNone NetworkIPMode = "none"
)

// Mapped network.
type NetworkPair struct {
	// Source network.
	Source NetworkSourceRef `json:"source"`
	// Destination network.
	Destination DestinationNetwork `json:"destination"`
	// Network IP mode for this network, overrides plan-level preserveStaticIPs.
	// +optional
	NetworkIPMode NetworkIPMode `json:"networkIPMode,omitempty"`
}

// OffloadPlugin is a storage plugin that acts on the storage allocation and copying
// phase of the migration. There can be more than one available but currently only
// one will be supported
type OffloadPlugin struct {
	VSphereXcopyPluginConfig   *VSphereXcopyPluginConfig   `json:"vsphereXcopyConfig,omitempty"`
	VSphereNfsCopyPluginConfig *VSphereNfsCopyPluginConfig `json:"vsphereNfsCopyConfig,omitempty"`
	CsiVolumeImport            *CsiVolumeImport            `json:"csiVolumeImport,omitempty"`
}

// CsiVolumeImport uses the CSI driver's native import capability to migrate VVol/RDM disks.
// The controller creates a PVC with import annotations; the CSI driver clones the source array
// volume directly — no populator pod, no CR, no service account is launched.
type CsiVolumeImport struct {
	// SecretRef is the name of the secret with storage credentials, in the source provider's namespace.
	SecretRef string `json:"secretRef"`
	// StorageVendorProduct identifies the storage array vendor.
	// +kubebuilder:validation:Enum=primera3par;ontap;powerstore;powermax
	StorageVendorProduct StorageVendorProduct `json:"storageVendorProduct"`
}

// StorageVendorProduct is an identifier of the product used for XCOPY.
// NOTE - Update the kubebuilder:validation line for every change to this enum
type StorageVendorProduct string

const (
	StorageVendorProductFlashSystem    StorageVendorProduct = "flashsystem"
	StorageVendorProductVantara        StorageVendorProduct = "vantara"
	StorageVendorProductOntap          StorageVendorProduct = "ontap"
	StorageVendorProductPrimera3Par    StorageVendorProduct = "primera3par"
	StorageVendorProductPureFlashArray StorageVendorProduct = "pureFlashArray"
	StorageVendorProductPowerFlex      StorageVendorProduct = "powerflex"
	StorageVendorProductPowerMax       StorageVendorProduct = "powermax"
	StorageVendorProductPowerStore     StorageVendorProduct = "powerstore"
	StorageVendorProductInfinibox      StorageVendorProduct = "infinibox"
)

func StorageVendorProducts() []StorageVendorProduct {
	return []StorageVendorProduct{
		StorageVendorProductFlashSystem,
		StorageVendorProductVantara,
		StorageVendorProductOntap,
		StorageVendorProductPrimera3Par,
		StorageVendorProductPureFlashArray,
		StorageVendorProductPowerFlex,
		StorageVendorProductPowerMax,
		StorageVendorProductPowerStore,
		StorageVendorProductInfinibox,
	}
}

// VSphereXcopyPluginConfig works with the Vsphere Xcopy Volume Populator
// to offload the copy to Vsphere and the storage array.
type VSphereXcopyPluginConfig struct {
	// SecretRef is the name of the secret with the storage credentials for the plugin.
	// The secret should reside in the same namespace where the source provider is.
	SecretRef string `json:"secretRef"`
	// StorageVendorProduct the string identifier of the storage vendor product
	// +kubebuilder:validation:Enum=flashsystem;vantara;ontap;primera3par;pureFlashArray;powerflex;powermax;powerstore;infinibox
	StorageVendorProduct StorageVendorProduct `json:"storageVendorProduct"`
	// DedicatedMigrationHosts is a list of ESXi host IDs to use for
	// XCOPY migrations instead of the VM's registered host.
	// +optional
	DedicatedMigrationHosts []string `json:"dedicatedMigrationHosts,omitempty"`
}

// VSphereNfsCopyPluginConfig offloads the copy of a disk on a vSphere NFS datastore
// to the storage array, which copies the disk file into the destination NFS export.
// The source datastore and the destination StorageClass must be served by the same array.
type VSphereNfsCopyPluginConfig struct {
	// SecretRef is the name of the secret with the storage credentials for the plugin.
	// The secret should reside in the same namespace where the source provider is.
	SecretRef string `json:"secretRef"`
	// StorageVendorProduct the string identifier of the storage vendor product
	// +kubebuilder:validation:Enum=pureFlashArray
	StorageVendorProduct StorageVendorProduct `json:"storageVendorProduct"`
}

// Mapped storage.
type StoragePair struct {
	// Source storage.
	Source ref.Ref `json:"source"`
	// Destination storage.
	Destination DestinationStorage `json:"destination"`
	// Offload Plugin
	OffloadPlugin *OffloadPlugin `json:"offloadPlugin,omitempty"`
}

// Mapped storage destination.
type DestinationStorage struct {
	// A storage class.
	StorageClass string `json:"storageClass"`
	// Volume mode.
	// +kubebuilder:validation:Enum=Filesystem;Block
	VolumeMode core.PersistentVolumeMode `json:"volumeMode,omitempty"`
	// Access mode.
	// +kubebuilder:validation:Enum=ReadWriteOnce;ReadWriteMany;ReadOnlyMany
	AccessMode core.PersistentVolumeAccessMode `json:"accessMode,omitempty"`
}

const (
	AnnotationNetAppShiftStorageClassType = "shift.netapp.io/storage-class-type"
	ValueNetAppShiftStorageClassType      = "shift"
)

func (d *DestinationStorage) IsNetAppShiftStorageClass(client k8sclient.Client) (bool, error) {
	if client == nil || d == nil || d.StorageClass == "" {
		return false, nil
	}
	sc := &storagev1.StorageClass{}
	err := client.Get(context.TODO(), k8sclient.ObjectKey{Name: d.StorageClass}, sc)
	if k8serr.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sc.Annotations[AnnotationNetAppShiftStorageClassType] == ValueNetAppShiftStorageClassType, nil
}

// Network map spec.
type NetworkMapSpec struct {
	// Provider
	Provider provider.Pair `json:"provider"`
	// Map.
	Map []NetworkPair `json:"map"`
}

// Storage map spec.
type StorageMapSpec struct {
	// Provider
	Provider provider.Pair `json:"provider"`
	// Map.
	Map []StoragePair `json:"map"`
}

// MapStatus defines the observed state of Maps.
type MapStatus struct {
	// Conditions.
	libcnd.Conditions `json:",inline"`
	// References.
	ref.Refs `json:",inline"`
	// The most recent generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:openapi-gen=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="READY",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
type NetworkMap struct {
	meta.TypeMeta   `json:",inline"`
	meta.ObjectMeta `json:"metadata,omitempty"`
	Spec            NetworkMapSpec `json:"spec,omitempty"`
	Status          MapStatus      `json:"status,omitempty"`
	// Referenced resources populated
	// during validation.
	Referenced `json:"-"`
}

// Find network map for source ID.
func (r *NetworkMap) FindNetwork(networkID string) (pair NetworkPair, found bool) {
	for _, pair = range r.Spec.Map {
		if pair.Source.ID == networkID {
			found = true
			break
		}
	}

	return
}

// Find network map for source type.
func (r *NetworkMap) FindNetworkByType(networkType string) (pair NetworkPair, found bool) {
	for _, pair = range r.Spec.Map {
		if pair.Source.Type == networkType {
			found = true
			break
		}
	}

	return
}

// Find network map for source name and namespace.
func (r *NetworkMap) FindNetworkByNameAndNamespace(namespace, name string) (pair NetworkPair, found bool) {
	for _, pair = range r.Spec.Map {
		if pair.Source.Namespace != "" {
			if pair.Source.Namespace == namespace && pair.Source.Name == name {
				found = true
				break
			}
		} else if pair.Source.Name == fmt.Sprintf("%s/%s", namespace, name) {
			found = true
			break
		}
	}

	return
}

// FindAllNetworks returns all network map entries matching the given source ID.
func (r *NetworkMap) FindAllNetworks(networkID string) []NetworkPair {
	var pairs []NetworkPair
	for _, pair := range r.Spec.Map {
		if pair.Source.ID == networkID {
			pairs = append(pairs, pair)
		}
	}
	return pairs
}

// FindAllNetworksByType returns all network map entries matching the given source type.
func (r *NetworkMap) FindAllNetworksByType(networkType string) []NetworkPair {
	var pairs []NetworkPair
	for _, pair := range r.Spec.Map {
		if pair.Source.Type == networkType {
			pairs = append(pairs, pair)
		}
	}
	return pairs
}

// FindAllNetworksByNameAndNamespace returns all network map entries matching the given source namespace and name.
func (r *NetworkMap) FindAllNetworksByNameAndNamespace(namespace, name string) []NetworkPair {
	var pairs []NetworkPair
	for _, pair := range r.Spec.Map {
		if pair.Source.Namespace != "" {
			if pair.Source.Namespace == namespace && pair.Source.Name == name {
				pairs = append(pairs, pair)
			}
		} else if pair.Source.Name == fmt.Sprintf("%s/%s", namespace, name) {
			pairs = append(pairs, pair)
		}
	}
	return pairs
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type NetworkMapList struct {
	meta.TypeMeta `json:",inline"`
	meta.ListMeta `json:"metadata,omitempty"`
	Items         []NetworkMap `json:"items"`
}

// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:openapi-gen=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="READY",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
type StorageMap struct {
	meta.TypeMeta   `json:",inline"`
	meta.ObjectMeta `json:"metadata,omitempty"`
	Spec            StorageMapSpec `json:"spec,omitempty"`
	Status          MapStatus      `json:"status,omitempty"`
	// Referenced resources populated
	// during validation.
	Referenced `json:"-"`
}

// Find storage map for source ID.
func (r *StorageMap) FindStorage(storageID string) (pair StoragePair, found bool) {
	for _, pair = range r.Spec.Map {
		if pair.Source.ID == storageID {
			found = true
			break
		}
	}

	return
}

// Find storage map for source Name.
func (r *StorageMap) FindStorageByName(storageName string) (pair StoragePair, found bool) {
	for _, pair = range r.Spec.Map {
		if pair.Source.Name == storageName {
			found = true
			break
		}
	}

	return
}

// AnnAuthorizedStorageMapVersion records the storage map identity and
// resourceVersion a Migration was authorized against for copy offload. The
// migration mutator stamps it. The controller refuses to copy credentials
// when the live map no longer matches.
const AnnAuthorizedStorageMapVersion = "forklift.konveyor.io/authorized-storage-map-version"

// AuthorizedStorageMapVersion is the annotation value for the map version
// that was authorized for offload credential delivery.
func AuthorizedStorageMapVersion(m *StorageMap) string {
	return m.Namespace + "/" + m.Name + ":" + m.ResourceVersion
}

// IsUsingOffloadPlugin is true when any entry of the map configures storage
// copy offload.
func (r *StorageMap) IsUsingOffloadPlugin() bool {
	for i := range r.Spec.Map {
		plugin := r.Spec.Map[i].OffloadPlugin
		if plugin == nil {
			continue
		}
		if plugin.VSphereXcopyPluginConfig != nil ||
			plugin.VSphereNfsCopyPluginConfig != nil ||
			plugin.CsiVolumeImport != nil {
			return true
		}
	}

	return false
}

// OffloadSecretRefs returns the distinct names of the Secrets that the offload
// plugin configuration of the map refers to. The migration controller resolves
// these names in the namespace of the map's source provider and copies the
// content of the Secrets it finds into the namespace a plan targets, so every
// name here has to be authorized against the requester.
func (r *StorageMap) OffloadSecretRefs() (names []string) {
	add := func(name string) {
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for i := range r.Spec.Map {
		plugin := r.Spec.Map[i].OffloadPlugin
		if plugin == nil {
			continue
		}
		if c := plugin.VSphereXcopyPluginConfig; c != nil {
			add(c.SecretRef)
		}
		if c := plugin.VSphereNfsCopyPluginConfig; c != nil {
			add(c.SecretRef)
		}
		if c := plugin.CsiVolumeImport; c != nil {
			add(c.SecretRef)
		}
	}

	return
}

// HasNetAppShiftDestination is true if any map entry's destination StorageClass, resolved
// against the destination cluster, is a NetApp Shift/Trident class. Unique class names are
// queried at most once. When c is nil or the map is nil, returns (false, nil).
func (r *StorageMap) HasNetAppShiftDestination(c k8sclient.Client) (bool, error) {
	if c == nil || r == nil {
		return false, nil
	}
	for _, pair := range r.Spec.Map {
		name := pair.Destination.StorageClass
		if name == "" {
			continue
		}
		shift, err := pair.Destination.IsNetAppShiftStorageClass(c)
		if err != nil {
			return false, err
		}
		if shift {
			return true, nil
		}
	}
	return false, nil
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type StorageMapList struct {
	meta.TypeMeta `json:",inline"`
	meta.ListMeta `json:"metadata,omitempty"`
	Items         []StorageMap `json:"items"`
}

func init() {
	SchemeBuilder.Register(
		&NetworkMap{},
		&NetworkMapList{},
		&StorageMap{},
		&StorageMapList{})
}
