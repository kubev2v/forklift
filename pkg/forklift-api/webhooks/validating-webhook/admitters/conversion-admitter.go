package admitters

import (
	"context"
	"encoding/json"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/forklift-api/webhooks/util"
	admissionv1 "k8s.io/api/admission/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ConversionAdmitter validates Conversion creation and update requests.
type ConversionAdmitter struct {
	Client     client.Client
	conversion api.Conversion
}

// Admit enforces that the requesting user is authorized to read every
// secret the Conversion references across namespaces.
//
// The conversion controller creates the conversion pod in
// spec.targetNamespace (defaulting to the Conversion's own namespace)
// running spec.image as spec.podSettings.serviceAccount, and reads the
// secrets referenced by spec.connection.secret and
// spec.diskEncryption.secret — possibly in other namespaces — using its own
// cluster-wide privileges. The pod mounts the connection secret (via
// EnvFrom and /etc/secret) and the disk-encryption secret (/etc/luks) by
// name from its own namespace. Without these authorization checks a user
// could have the controller read and mount secrets from namespaces the
// user has no access to.
func (admitter *ConversionAdmitter) Admit(ar *admissionv1.AdmissionReview) *admissionv1.AdmissionResponse {
	log.Info("Conversion admitter was called")
	raw := ar.Request.Object.Raw

	err := json.Unmarshal(raw, &admitter.conversion)
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	host, err := admitter.destinationIsHost()
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	// The connection secret is read by the controller on this cluster for
	// the snapshot workflow regardless of where the pod runs.
	if secret := admitter.conversion.Spec.Connection.Secret; secret.Name != "" && secret.Namespace != "" {
		err = util.PermitUser(ar.Request, admitter.Client, secretsGroupResource, secret.Name, secret.Namespace, util.Get)
		if err != nil {
			log.Error(err, "Unable to access the connection secret")
			return util.ToAdmissionResponseError(err)
		}
	}

	// The pod and the secrets it mounts by name are only created on this
	// cluster when the destination is the host cluster; a remote
	// destination is governed by its own RBAC which a local
	// SubjectAccessReview cannot evaluate.
	if !host {
		return util.ToAdmissionResponseAllow()
	}

	// The pod mounts secrets by name from the namespace it runs in;
	// require read access to the secrets of that namespace.
	targetNamespace := admitter.conversion.Spec.TargetNamespace
	if targetNamespace == "" {
		targetNamespace = admitter.conversion.Namespace
	}
	err = util.PermitUser(ar.Request, admitter.Client, secretsGroupResource, "", targetNamespace, util.Get)
	if err != nil {
		log.Error(err, "Unable to access secrets in the target namespace")
		return util.ToAdmissionResponseError(err)
	}

	// The disk-encryption secret is referenced with an explicit namespace.
	if encryption := admitter.conversion.Spec.DiskEncryption; encryption != nil &&
		encryption.Type == api.DiskEncryptionTypeLUKS &&
		encryption.Secret.Name != "" && encryption.Secret.Namespace != "" {
		err = util.PermitUser(ar.Request, admitter.Client, secretsGroupResource, encryption.Secret.Name, encryption.Secret.Namespace, util.Get)
		if err != nil {
			log.Error(err, "Unable to access the disk-encryption secret")
			return util.ToAdmissionResponseError(err)
		}
	}

	return util.ToAdmissionResponseAllow()
}

// destinationIsHost reports whether the conversion pod and the secrets it
// mounts are managed on this cluster. A missing destination means the local
// cluster; an explicit destination is resolved to its provider.
func (admitter *ConversionAdmitter) destinationIsHost() (bool, error) {
	destination := admitter.conversion.Spec.Destination
	if destination.Name == "" {
		return true, nil
	}

	provider := &api.Provider{}
	err := admitter.Client.Get(
		context.TODO(),
		client.ObjectKey{
			Namespace: destination.Namespace,
			Name:      destination.Name,
		},
		provider)
	if err != nil {
		log.Error(err, "Failed to get the destination provider, can't determine permissions")
		return false, err
	}

	return provider.IsHost(), nil
}
