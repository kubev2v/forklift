package mutators

import (
	"context"
	"encoding/json"
	"net/http"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/forklift-api/webhooks/util"
	libref "github.com/kubev2v/forklift/pkg/lib/ref"
	admissionv1 "k8s.io/api/admission/v1beta1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// MigrationMutator stamps the storage map version a migration will be
// authorized against for copy offload. The validating webhook then requires
// that stamp to match the live map before admitting the migration.
type MigrationMutator struct {
	Client client.Client
}

func (mutator *MigrationMutator) Mutate(ar *admissionv1.AdmissionReview) *admissionv1.AdmissionResponse {
	log.Info("migration mutator was called")
	migration := api.Migration{}
	if err := json.Unmarshal(ar.Request.Object.Raw, &migration); err != nil {
		return util.ToAdmissionResponseError(err)
	}

	plan := api.Plan{}
	if err := mutator.Client.Get(context.TODO(), client.ObjectKey{
		Namespace: migration.Spec.Plan.Namespace,
		Name:      migration.Spec.Plan.Name,
	}, &plan); err != nil {
		return util.ToAdmissionResponseError(err)
	}

	mapRef := plan.Spec.Map.Storage
	if !libref.RefSet(&mapRef) {
		return util.ToAdmissionResponseAllow()
	}

	storageMap := api.StorageMap{}
	err := mutator.Client.Get(context.TODO(), client.ObjectKey{
		Namespace: mapRef.Namespace,
		Name:      mapRef.Name,
	}, &storageMap)
	if k8serr.IsNotFound(err) {
		return util.ToAdmissionResponseAllow()
	}
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}
	if !storageMap.IsUsingOffloadPlugin() {
		return util.ToAdmissionResponseAllow()
	}

	version := api.AuthorizedStorageMapVersion(&storageMap)
	if migration.Annotations != nil && migration.Annotations[api.AnnAuthorizedStorageMapVersion] == version {
		return util.ToAdmissionResponseAllow()
	}

	annotations := map[string]string{}
	for k, v := range migration.Annotations {
		annotations[k] = v
	}
	annotations[api.AnnAuthorizedStorageMapVersion] = version

	patchBytes, err := util.GeneratePatchPayload(util.PatchOperation{
		Op:    "add",
		Path:  "/metadata/annotations",
		Value: annotations,
	})
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	jsonPatchType := admissionv1.PatchTypeJSONPatch
	return &admissionv1.AdmissionResponse{
		Allowed:   true,
		Patch:     patchBytes,
		PatchType: &jsonPatchType,
		Result: &metav1.Status{
			Message: "stamped authorized storage map version",
			Code:    http.StatusOK,
		},
	}
}
