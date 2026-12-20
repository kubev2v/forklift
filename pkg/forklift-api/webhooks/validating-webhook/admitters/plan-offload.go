package admitters

import (
	"context"

	admissionv1 "k8s.io/api/admission/v1beta1"
	core "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libref "github.com/kubev2v/forklift/pkg/lib/ref"
)

// loadPlanStorageMap returns the storage map the plan references.
// found is false when the plan has no map reference or the map does not exist yet.
func loadPlanStorageMap(c client.Client, plan *api.Plan) (storageMap *api.StorageMap, found bool, err error) {
	mapRef := plan.Spec.Map.Storage
	if !libref.RefSet(&mapRef) {
		return nil, false, nil
	}
	storageMap = &api.StorageMap{}
	err = c.Get(context.TODO(), client.ObjectKey{
		Namespace: mapRef.Namespace,
		Name:      mapRef.Name,
	}, storageMap)
	if k8serr.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return storageMap, true, nil
}

// authorizePlanOffloadCredentials requires the requester to hold get on every
// offload Secret named by the plan's storage map when that map configures
// copy offload. The map's provider pair must match the plan.
// authorized is false when there is nothing to authorize.
func authorizePlanOffloadCredentials(request *admissionv1.AdmissionRequest, c client.Client, plan *api.Plan) (storageMap *api.StorageMap, authorized bool, err error) {
	storageMap, found, err := loadPlanStorageMap(c, plan)
	if err != nil {
		return nil, false, err
	}
	if !found || !storageMap.IsUsingOffloadPlugin() {
		return nil, false, nil
	}

	pair := storageMap.Spec.Provider
	if !sameReference(pair.Source, plan.Spec.Provider.Source) ||
		!sameReference(pair.Destination, plan.Spec.Provider.Destination) {
		return nil, false, liberr.New("the storage map configures copy offload for a different provider pair than the plan")
	}

	if err = authorizeOffloadCredentials(request, c, storageMap); err != nil {
		return nil, false, err
	}
	return storageMap, true, nil
}

// sameReference is true when both references name the same object.
func sameReference(a, b core.ObjectReference) bool {
	return a.Namespace == b.Namespace && a.Name == b.Name
}

// requireAuthorizedStorageMapVersion rejects a migration whose stamped map
// version does not match the live offload map that was just authorized.
func requireAuthorizedStorageMapVersion(migration *api.Migration, storageMap *api.StorageMap) error {
	if storageMap == nil {
		return nil
	}
	want := api.AuthorizedStorageMapVersion(storageMap)
	got := ""
	if migration.Annotations != nil {
		got = migration.Annotations[api.AnnAuthorizedStorageMapVersion]
	}
	if got != want {
		return liberr.New("migration is not bound to the current storage map version. the map may have changed since authorization")
	}
	return nil
}
