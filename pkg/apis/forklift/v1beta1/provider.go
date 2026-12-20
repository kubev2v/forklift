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
	"fmt"
	"os"
	"strconv"

	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

type ProviderType string

// Provider types.
const (
	Undefined ProviderType = ""
	// OpenShift
	OpenShift ProviderType = "openshift"
	// vSphere
	VSphere ProviderType = "vsphere"
	// oVirt
	OVirt ProviderType = "ovirt"
	// OpenStack
	OpenStack ProviderType = "openstack"
	// OVA
	Ova ProviderType = "ova"
	// EC2
	EC2 ProviderType = "ec2"

	// HyperV
	HyperV ProviderType = "hyperv"
	// Nutanix
	Nutanix ProviderType = "nutanix"
	// Azure
	Azure ProviderType = "azure"
)

var ProviderTypes = []ProviderType{
	OpenShift,
	VSphere,
	OVirt,
	OpenStack,
	Ova,
	EC2,
	HyperV,
	Nutanix,
	Azure,
}

func (t ProviderType) String() string {
	return string(t)
}

// Secret fields.
const (
	Insecure = "insecureSkipVerify"
	Token    = "token"
)

// Provider settings.
const (
	VDDK                   = "vddkInitImage"
	SDK                    = "sdkEndpoint"
	VCenter                = "vcenter"
	ESXI                   = "esxi"
	UseVddkAioOptimization = "useVddkAioOptimization"
	VddkConfig             = "vddkConfig"
	ESXiCloneMethod        = "esxiCloneMethod"
	// vSphere restriction to a single datacenter, by name. Resolved to a
	// managed object reference internally; empty or absent means no
	// restriction.
	Datacenter   = "datacenter"
	TargetAZ     = "target-az"
	TargetRegion = "target-region"
	// Nutanix Prism endpoint settings.
	NutanixPrismType   = "prismType"
	NutanixClusterUUID = "clusterUuid"
	AzureSnapshotSku   = "snapshotSku"
	AzureSnapshotRG    = "snapshotResourceGroup"
	AzureTargetRegion  = "targetRegion"
	AzureSnapshotClass = "volumeSnapshotClassName"
	// Nutanix collector tuning (optional, Go duration strings e.g. "60s", "5m").
	NutanixClientTimeout   = "nutanixClientTimeout"
	NutanixRefreshInterval = "nutanixRefreshInterval"
	// NutanixDiskTransferMethod selects how Nutanix VM disks are copied
	// (see DiskTransferMethod values). "nfs" reads disks over NFS via the
	// volume populator; empty/"default" uses the CDI HTTP import.
	NutanixDiskTransferMethod = "diskTransferMethod"
	CopyApplianceNbdSsl       = "copyApplianceNbdSsl"
	// vSphere managed object IDs for copy appliance placement. The resource pool is optional.
	CopyApplianceDatastore    = "copyApplianceDatastore"
	CopyApplianceFolder       = "copyApplianceFolder"
	CopyApplianceNetwork      = "copyApplianceNetwork"
	CopyApplianceResourcePool = "copyApplianceResourcePool"
)

// Nutanix Prism endpoint types.
const (
	NutanixPrismCentral = "central"
	NutanixPrismElement = "element"
)

// DiskTransferMethod is the value of the NutanixDiskTransferMethod provider
// setting, selecting how VM disks are copied.
type DiskTransferMethod string

const (
	// DiskTransferHTTP copies disks via the CDI HTTP import from the Prism
	// Image Service (the default). An empty value is treated the same.
	DiskTransferHTTP DiskTransferMethod = "http"
	// DiskTransferNFS reads disks directly from the source storage over NFS
	// via a volume populator. Currently supported only for Nutanix.
	DiskTransferNFS DiskTransferMethod = "nfs"
)

// ESXi clone method values.
const (
	ESXiCloneMethodVIB = "vib"
	ESXiCloneMethodSSH = "ssh"
	// ESXiCloneMethodAPI performs the clone with the vSphere
	// VirtualDiskManager.CopyVirtualDisk API instead of vmkfstools, removing the
	// need for the VIB or SSH access. The call must be issued against the ESXi
	// host SDK directly -- going through vCenter copies the data but does not
	// offload to VAAI XCOPY -- so it requires a Host CR with credentials for the
	// host performing the copy.
	ESXiCloneMethodAPI = "api"
)

// Hyper-V management type setting key and values.
const (
	ManagementType   = "managementType"
	HyperVStandalone = "standalone"
	HyperVCluster    = "cluster"
)

const OvaProviderFinalizer = "forklift/ova-provider"
const HyperVProviderFinalizer = "forklift/hyperv-provider"
const VSphereProviderFinalizer = "forklift/vsphere-provider"

// Defines the desired state of Provider.
type ProviderSpec struct {
	// Provider type.
	Type *ProviderType `json:"type"`
	// The provider URL.
	// Empty may be used for the `host` provider.
	URL string `json:"url,omitempty"`
	// References a secret containing credentials and
	// other confidential information.
	Secret core.ObjectReference `json:"secret" ref:"Secret"`
	// Provider settings.
	Settings map[string]string `json:"settings,omitempty"`
}

// ProviderStatus defines the observed state of Provider
type ProviderStatus struct {
	// Current life cycle phase of the provider.
	// +optional
	Phase string `json:"phase,omitempty"`
	// Conditions.
	libcnd.Conditions `json:",inline"`
	// The most recent generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Fingerprint.
	// +optional
	Fingerprint string `json:"fingerprint,omitempty"`
	// Provider service reference
	// +optional
	Service *core.ObjectReference `json:"service,omitempty"`
	// The ResourceVersion of the secret referenced by this provider.
	// Used to detect when credentials have been rotated.
	// +optional
	SecretResourceVersion string `json:"secretResourceVersion,omitempty"`
	// Name of the secret with the copyApplianceTemplate SSH private key and TLS material.
	// +optional
	CopyApplianceSSHPrivateSecret string `json:"copyApplianceSSHPrivateSecret,omitempty"`
	// Name of the secret with the copyApplianceTemplate SSH public key.
	// +optional
	CopyApplianceSSHPublicSecret string `json:"copyApplianceSSHPublicSecret,omitempty"`
}

// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:openapi-gen=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="TYPE",type="string",JSONPath=".spec.type"
// +kubebuilder:printcolumn:name="STATUS",type="string",JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="READY",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="CONNECTED",type=string,JSONPath=".status.conditions[?(@.type=='ConnectionTestSucceeded')].status"
// +kubebuilder:printcolumn:name="INVENTORY",type=string,JSONPath=".status.conditions[?(@.type=='InventoryCreated')].status"
// +kubebuilder:printcolumn:name="URL",type="string",JSONPath=".spec.url"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
type Provider struct {
	meta.TypeMeta   `json:",inline"`
	meta.ObjectMeta `json:"metadata,omitempty"`
	Spec            ProviderSpec   `json:"spec,omitempty"`
	Status          ProviderStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ProviderList struct {
	meta.TypeMeta `json:",inline"`
	meta.ListMeta `json:"metadata,omitempty"`
	Items         []Provider `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Provider{}, &ProviderList{})
}

// The provider type.
func (p *Provider) Type() ProviderType {
	if p.Spec.Type != nil {
		return *p.Spec.Type
	}
	return Undefined
}

func (p *Provider) SupportsPreserveStaticIps() bool {
	return p.Type() == VSphere || p.Type() == HyperV || p.Type() == Nutanix || p.Type() == OVirt
}

// This provider is the `host` cluster.
func (p *Provider) IsHost() bool {
	return p.Type() == OpenShift && p.Spec.URL == ""
}

// SecretNamespaceError is returned when the provider secret reference is
// outside the provider namespace.
type SecretNamespaceError struct {
	Name              string
	ProviderNamespace string
	SecretNamespace   string
}

func (e *SecretNamespaceError) Error() string {
	return fmt.Sprintf(
		"provider secret %q must be in the provider namespace %q (spec.secret.namespace is %q)",
		e.Name, e.ProviderNamespace, e.SecretNamespace)
}

// SecretKey returns the namespaced key of the provider secret.
// The secret is always looked up in the provider's own namespace. An empty
// namespace on the reference means the provider's namespace, matching the
// usual Kubernetes object-reference convention. A reference to a different
// namespace is rejected with SecretNamespaceError.
func (p *Provider) SecretKey() (types.NamespacedName, error) {
	if p.Spec.Secret.Namespace != "" && p.Spec.Secret.Namespace != p.Namespace {
		return types.NamespacedName{}, &SecretNamespaceError{
			Name:              p.Spec.Secret.Name,
			ProviderNamespace: p.Namespace,
			SecretNamespace:   p.Spec.Secret.Namespace,
		}
	}
	return types.NamespacedName{
		Namespace: p.Namespace,
		Name:      p.Spec.Secret.Name,
	}, nil
}

// This provider is a `host` provider but it is not within the main forklift
// namespace (e.g. generally 'konveyor-forklift' or 'openshift-mtv'). All other
// 'host' providers are namespace-scoped and should use limited credentials
func (p *Provider) IsRestrictedHost() bool {
	return p.IsHost() && p.GetNamespace() != os.Getenv("POD_NAMESPACE")
}

// Current generation has been reconciled.
func (p *Provider) HasReconciled() bool {
	return p.Generation == p.Status.ObservedGeneration
}

// This provider requires VM guest conversion.
func (p *Provider) RequiresConversion() bool {
	return p.Type() == VSphere || p.Type() == Ova || p.Type() == HyperV || p.Type() == EC2 || p.Type() == Azure || p.Type() == Nutanix
}

// This provider support the vddk aio parameters.
func (p *Provider) UseVddkAioOptimization() bool {
	useVddkAioOptimization := p.Spec.Settings[UseVddkAioOptimization]
	if useVddkAioOptimization == "" {
		return false
	}
	parseBool, err := strconv.ParseBool(useVddkAioOptimization)
	if err != nil {
		return false
	}
	return parseBool
}

// Whether this Hyper-V provider is configured for Failover Cluster mode.
func (p *Provider) IsHyperVCluster() bool {
	return p.Type() == HyperV && p.Spec.Settings[ManagementType] == HyperVCluster
}

// Setting returns a provider settings value, or empty if unset.
func (p *Provider) Setting(key string) string {
	if p == nil || p.Spec.Settings == nil {
		return ""
	}
	return p.Spec.Settings[key]
}

// CopyApplianceNbdSsl reports whether mutual TLS is required for copy-appliance NBD exports.
// Enabled by default; set provider setting copyApplianceNbdSsl to "false" to disable.
func (p *Provider) CopyApplianceNbdSsl() bool {
	return p.Setting(CopyApplianceNbdSsl) != "false"
}

// CopyApplianceTemplateName is the name of this provider's copy appliance template. The
// provider controller, the appliance check, the plan and the console create all
// have to agree on it.
func (p *Provider) CopyApplianceTemplateName() string {
	return p.Name + "-copy-appliance-template"
}
