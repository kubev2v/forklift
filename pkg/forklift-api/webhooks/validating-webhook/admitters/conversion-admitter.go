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

// Admit enforces that the requesting user can read every secret the
// Conversion references: the controller reads them with its own
// privileges, and the conversion pod mounts them in the target namespace.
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

	// The connection secret is read on this cluster only when the
	// destination is the host, or for non-Hyper-V deep inspection.
	needsLocalConnectionSecret := host ||
		(admitter.conversion.Spec.Type == api.DeepInspection && !admitter.conversion.Spec.IsHyperV())
	if needsLocalConnectionSecret {
		if secret := admitter.conversion.Spec.Connection.Secret; secret.Name != "" && secret.Namespace != "" {
			err = util.PermitUser(ar.Request, admitter.Client, secretsGroupResource, secret.Name, secret.Namespace, util.Get)
			if err != nil {
				log.Error(err, "Unable to access the connection secret")
				return util.ToAdmissionResponseError(err)
			}
		}
	}

	// The pod and the secrets it mounts exist only on this cluster when
	// the destination is the host; a remote cluster has its own RBAC.
	if !host {
		return util.ToAdmissionResponseAllow()
	}

	// The pod mounts secrets by name from the namespace it runs in.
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

// destinationIsHost reports whether the conversion runs on this cluster;
// a missing destination means the local cluster.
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
