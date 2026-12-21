package admitters

import (
	"encoding/json"

	admissionv1 "k8s.io/api/admission/v1beta1"
	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/forklift-api/webhooks/util"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
)

// StorageMapAdmitter validates storage maps.
type StorageMapAdmitter struct {
	Client     client.Client
	storageMap api.StorageMap
}

// Admit rejects a storage map whose offload plugin configuration names
// credentials the requester is not allowed to read. A map that configures no
// offload plugin is admitted unchanged.
func (r *StorageMapAdmitter) Admit(ar *admissionv1.AdmissionReview) *admissionv1.AdmissionResponse {
	log.Info("Storage map admitter was called")

	err := json.Unmarshal(ar.Request.Object.Raw, &r.storageMap)
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	if !r.storageMap.IsUsingOffloadPlugin() {
		return util.ToAdmissionResponseAllow()
	}

	err = authorizeOffloadCredentials(ar.Request, r.Client, &r.storageMap)
	if err != nil {
		log.Error(err, "Rejected a storage map that offloads with credentials the requester cannot read")
		return util.ToAdmissionResponseError(err)
	}

	return util.ToAdmissionResponseAllow()
}

// authorizeOffloadCredentials requires the requester to hold get on both
// providers of the map and on every Secret its offload plugins name.
//
// The migration controller reads those Secrets with its own credentials and
// copies their content into the namespace the plan targets, where the
// requester can read it. Without this check, naming a Secret in the source
// provider's namespace is enough to have its content delivered, which covers
// every array credential and the controller's own ServiceAccount token.
//
// Plan and migration admission call the same helper when a plan's map
// configures offload, so map read access alone is not enough to start a
// migration that copies those secrets into the target namespace.
func authorizeOffloadCredentials(request *admissionv1.AdmissionRequest, c client.Client, storageMap *api.StorageMap) (err error) {
	pair := storageMap.Spec.Provider
	if pair.Source.Name == "" || pair.Source.Namespace == "" {
		err = liberr.New("the storage map configures an offload plugin but does not name a source provider")
		return
	}

	providerGR, err := api.GetGroupResource(&api.Provider{})
	if err != nil {
		return
	}
	err = util.PermitUser(request, c, providerGR, pair.Source.Name, pair.Source.Namespace, util.Get)
	if err != nil {
		return
	}
	err = util.PermitUser(request, c, providerGR, pair.Destination.Name, pair.Destination.Namespace, util.Get)
	if err != nil {
		return
	}

	// The builder resolves every offload secretRef in the namespace of the
	// map's source provider, so the access review has to name that namespace.
	for _, name := range storageMap.OffloadSecretRefs() {
		err = util.PermitUser(request, c, core.Resource("secrets"), name, pair.Source.Namespace, util.Get)
		if err != nil {
			return
		}
	}

	return
}
