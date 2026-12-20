package admitters

import (
	"encoding/json"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/forklift-api/webhooks/util"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	admissionv1 "k8s.io/api/admission/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type ProviderAdmitter struct {
	Client   client.Client
	provider api.Provider
}

func (admitter *ProviderAdmitter) validateSdkEndpointType() error {
	endpoint, ok := admitter.provider.Spec.Settings[api.SDK]
	if ok && admitter.provider.Type() == api.VSphere && endpoint != api.VCenter && endpoint != api.ESXI {
		return liberr.New("vSphere provider is set with an invalid SDK endpoint type", "endpoint", endpoint)
	}
	return nil
}

// validateDatacenter rejects a vSphere provider that sets the datacenter
// setting while its SDK endpoint is esxi.
func (admitter *ProviderAdmitter) validateDatacenter() error {
	datacenter, ok := admitter.provider.Spec.Settings[api.Datacenter]
	if ok && datacenter != "" && admitter.provider.Type() == api.VSphere && admitter.provider.Spec.Settings[api.SDK] == api.ESXI {
		return liberr.New(
			"vSphere provider with an ESXi SDK endpoint cannot restrict the inventory to a datacenter; "+
				"the datacenter setting requires a vCenter SDK endpoint",
			"datacenter", datacenter,
			"endpoint", api.ESXI)
	}
	return nil
}

// validateSecretAccess enforces that a provider only references a secret
// in its own namespace, and that the requesting user is authorized to read
// that secret.
//
// The provider controller resolves the provider secret with its own
// cluster-wide privileges — always in the provider's namespace
// (Provider.SecretKey) — to validate the connection, and the plan
// controller copies its contents verbatim into a Secret in the plan's
// tenant-chosen target namespace, where the requesting user can read it.
// Requiring read access to the referenced secret at admission time ensures
// the controller never reads and re-materializes credentials the
// requesting user could not have read anyway. A cross-namespace reference
// is rejected outright: it is already unusable at validation time
// (SecretNamespaceError), and reporting it at admission keeps the
// configuration from being persisted at all.
func (admitter *ProviderAdmitter) validateSecretAccess(request *admissionv1.AdmissionRequest) error {
	if admitter.provider.IsHost() {
		return nil
	}
	ref := admitter.provider.Spec.Secret
	if ref.Name == "" {
		return nil
	}
	if ref.Namespace == "" {
		ref.Namespace = admitter.provider.Namespace
	}
	if ref.Namespace != admitter.provider.Namespace {
		return &api.SecretNamespaceError{
			Name:              ref.Name,
			ProviderNamespace: admitter.provider.Namespace,
			SecretNamespace:   ref.Namespace,
		}
	}
	return util.PermitUser(
		request,
		admitter.Client,
		secretsGroupResource,
		ref.Name,
		ref.Namespace,
		util.Get)
}

func (admitter *ProviderAdmitter) Admit(ar *admissionv1.AdmissionReview) *admissionv1.AdmissionResponse {
	log.Info("Provider admitter was called")
	raw := ar.Request.Object.Raw

	if err := json.Unmarshal(raw, &admitter.provider); err != nil {
		return util.ToAdmissionResponseError(err)
	}

	if err := admitter.validateSdkEndpointType(); err != nil {
		return util.ToAdmissionResponseError(err)
	}

	if err := admitter.validateDatacenter(); err != nil {
		return util.ToAdmissionResponseError(err)
	}

	if err := admitter.validateSecretAccess(ar.Request); err != nil {
		return util.ToAdmissionResponseError(err)
	}

	return util.ToAdmissionResponseAllow()
}
