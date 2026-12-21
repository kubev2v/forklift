package admitters

import (
	"context"

	core "k8s.io/api/core/v1"
	v1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	cnv "kubevirt.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"encoding/json"
	"fmt"

	admissionv1 "k8s.io/api/admission/v1beta1"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/forklift-api/webhooks/util"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libref "github.com/kubev2v/forklift/pkg/lib/ref"
)

// secretsGroupResource is used in SubjectAccessReview checks.
var secretsGroupResource = schema.GroupResource{Resource: "secrets"}

// podsGroupResource is used in SubjectAccessReview checks.
var podsGroupResource = schema.GroupResource{Resource: "pods"}

type PlanAdmitter struct {
	Client              client.Client
	plan                api.Plan
	sourceProvider      api.Provider
	destinationProvider api.Provider
}

func (admitter *PlanAdmitter) validateStorage() error {

	if admitter.plan.IsWarm() {
		log.Info("Warm migration supports all storages, passing")
		return nil
	}

	if admitter.sourceProvider.Type() == api.VSphere {
		log.Info("Provider supports all storages, passing")
		return nil
	}

	if !admitter.destinationProvider.IsHost() {
		log.Info("Migration to a remote provider supports all storages, passing")
		return nil
	}

	storageClasses := v1.StorageClassList{}
	err := admitter.Client.List(context.TODO(), &storageClasses, &client.ListOptions{})
	if err != nil {
		log.Error(err, "Couldn't get the cluster storage classes")
		return err
	}

	storageMap := api.StorageMap{}
	err = admitter.Client.Get(
		context.TODO(),
		client.ObjectKey{
			Namespace: admitter.plan.Spec.Map.Storage.Namespace,
			Name:      admitter.plan.Spec.Map.Storage.Name,
		},
		&storageMap)
	if err != nil {
		log.Error(err, "Couldn't get the storage map")
		return err
	}
	storagePairList := storageMap.Spec.Map
	var badStorageClasses []string
	for _, storagePair := range storagePairList {
		scName := storagePair.Destination.StorageClass
		for _, sc := range storageClasses.Items {
			if scName == sc.Name && sc.Provisioner == "kubernetes.io/no-provisioner" {
				badStorageClasses = append(badStorageClasses, sc.Name)
			}
		}
	}
	if len(badStorageClasses) > 0 {
		err := liberr.New(fmt.Sprintf("Static storage class(es) found: %v", badStorageClasses))
		log.Error(err, "Static storage class(es) found failing", "classes", badStorageClasses)
		return err
	}

	log.Info("Passed storage validation")
	return nil
}

// validateStorageMapAccess requires the requester to hold get on the storage
// map the plan references, and requires a map that configures copy offload to
// name the same providers as the plan.
//
// Running a plan whose map offloads copies the credentials the map names into
// the plan's target namespace, so referencing a map has to be as privileged as
// reading it. The provider pair has to agree because the builder resolves the
// offload secretRef in the namespace of the *plan's* source provider: a plan
// that pairs a map admitted against one provider's namespace with a source
// provider in another would read a Secret nobody was authorized for.
//
// The access review is independent of whether the map exists yet, so a plan
// cannot be admitted ahead of the map it will later use.
func (admitter *PlanAdmitter) validateStorageMapAccess(ar *admissionv1.AdmissionReview) error {
	mapRef := admitter.plan.Spec.Map.Storage
	if !libref.RefSet(&mapRef) {
		// A conversion-only plan has no map, and the plan controller reports
		// any other unset reference as a condition.
		return nil
	}

	storageMapGR, err := api.GetGroupResource(&api.StorageMap{})
	if err != nil {
		return err
	}
	err = util.PermitUser(ar.Request, admitter.Client, storageMapGR, mapRef.Name, mapRef.Namespace, util.Get)
	if err != nil {
		log.Error(err, "Unable to access the storage map")
		return err
	}

	storageMap := api.StorageMap{}
	err = admitter.Client.Get(
		context.TODO(),
		client.ObjectKey{
			Namespace: mapRef.Namespace,
			Name:      mapRef.Name,
		},
		&storageMap)
	if k8serr.IsNotFound(err) {
		// The plan controller reports the dangling reference as a condition.
		return nil
	}
	if err != nil {
		log.Error(err, "Couldn't get the storage map")
		return err
	}
	if !storageMap.IsUsingOffloadPlugin() {
		return nil
	}

	pair := storageMap.Spec.Provider
	if !sameReference(pair.Source, admitter.plan.Spec.Provider.Source) ||
		!sameReference(pair.Destination, admitter.plan.Spec.Provider.Destination) {
		err = liberr.New("the storage map configures copy offload for a different provider pair than the plan")
		log.Error(err, "Storage map and plan disagree on the providers", "storageMap", mapRef.Name)
		return err
	}

	return nil
}

// sameReference is true when both references name the same object.
func sameReference(a, b core.ObjectReference) bool {
	return a.Namespace == b.Namespace && a.Name == b.Name
}

func (admitter *PlanAdmitter) validateWarmMigrations() error {
	providerType := admitter.sourceProvider.Type()
	if providerType == api.OpenStack && admitter.plan.IsWarm() {
		err := liberr.New("warm migration is not supported by the provider")
		log.Error(err, "provider", providerType)
		return err
	}
	return nil
}

func (admitter *PlanAdmitter) validateLUKS() error {
	hasLUKS := false
	for _, vm := range admitter.plan.Spec.VMs {
		if vm.LUKS.Name != "" {
			hasLUKS = true
			break
		}
	}
	if !hasLUKS {
		return nil
	}

	providerType := admitter.sourceProvider.Type()
	if providerType != api.VSphere && providerType != api.Ova {
		err := liberr.New(fmt.Sprintf("migration of encrypted disks from source provider of type %s is not supported", providerType))
		log.Error(err, "Provider type (non-VSphere & non-OVA) does not support LUKS")
		return err
	}

	return nil
}

// podOverridesChanged reports whether the request introduces or changes
// the plan-level pod overrides. Unchanged overrides are not re-validated.
func (admitter *PlanAdmitter) podOverridesChanged(request *admissionv1.AdmissionRequest) bool {
	current := admitter.plan.Spec
	if request.Operation == admissionv1.Create {
		return current.VirtV2vImage != "" || current.ServiceAccount != ""
	}
	if request.Operation != admissionv1.Update {
		return false
	}
	previous := api.Plan{}
	if err := json.Unmarshal(request.OldObject.Raw, &previous); err != nil {
		return true // fail closed
	}
	return previous.Spec.VirtV2vImage != current.VirtV2vImage ||
		previous.Spec.ServiceAccount != current.ServiceAccount
}

// validatePodOverrides gates the plan-level pod overrides:
// spec.virtV2vImage is rejected — pods always run the cluster-configured
// image — and spec.serviceAccount requires the requesting user to be able
// to create pods in the plan's and target namespaces.
func (admitter *PlanAdmitter) validatePodOverrides(request *admissionv1.AdmissionRequest) error {
	spec := admitter.plan.Spec
	if spec.VirtV2vImage != "" {
		return liberr.New(
			"spec.virtV2vImage is no longer supported: migration pods run the cluster-configured " +
				"virt-v2v image. An administrator can configure it with virt_v2v_image_fqin " +
				"on the ForkliftController CR. Remove spec.virtV2vImage from the plan.")
	}
	if spec.ServiceAccount != "" {
		for _, namespace := range []string{spec.TargetNamespace, admitter.plan.Namespace} {
			err := util.PermitUser(request, admitter.Client, podsGroupResource, "", namespace, util.Create)
			if err != nil {
				return liberr.Wrap(err, "spec.serviceAccount requires the requesting user to be able to create pods in the plan's and target namespaces")
			}
		}
	}
	return nil
}

// validatePlanSecretAccess enforces that the requesting user can read
// every secret the migration uses on their behalf: the credentials of
// the source provider and of a remote destination provider, the per-VM
// LUKS secrets, and — when the destination is this cluster — the secrets
// of the target namespace where the controller copies them.
func validatePlanSecretAccess(
	request *admissionv1.AdmissionRequest,
	cl client.Client,
	plan *api.Plan,
	sourceProvider, destinationProvider *api.Provider,
) error {
	// Secret copies land in the target namespace of this cluster only when
	// the destination is the host cluster; a remote destination is governed
	// by its own RBAC which a local SubjectAccessReview cannot evaluate.
	if destinationProvider.IsHost() {
		err := util.PermitUser(
			request,
			cl,
			secretsGroupResource,
			"",
			plan.Spec.TargetNamespace,
			util.Get)
		if err != nil {
			return err
		}
	}

	if err := validateProviderSecretAccess(request, cl, sourceProvider); err != nil {
		return err
	}

	// A remote destination's credentials are also read by the controller,
	// to drive the destination cluster; a host destination references no
	// secret and is skipped.
	if err := validateProviderSecretAccess(request, cl, destinationProvider); err != nil {
		return err
	}

	for _, vm := range plan.Spec.VMs {
		if vm.LUKS.Name == "" {
			continue
		}
		// The controller resolves a LUKS reference without a namespace to
		// the plan's namespace; mirror that resolution here.
		namespace := vm.LUKS.Namespace
		if namespace == "" {
			namespace = plan.Namespace
		}
		err := util.PermitUser(
			request,
			cl,
			secretsGroupResource,
			vm.LUKS.Name,
			namespace,
			util.Get)
		if err != nil {
			return err
		}
	}

	return nil
}

func (admitter *PlanAdmitter) Admit(ar *admissionv1.AdmissionReview) *admissionv1.AdmissionResponse {
	log.Info("Plan admitter was called")
	raw := ar.Request.Object.Raw

	err := json.Unmarshal(raw, &admitter.plan)
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	err = admitter.Client.Get(
		context.TODO(),
		client.ObjectKey{
			Namespace: admitter.plan.Spec.Provider.Source.Namespace,
			Name:      admitter.plan.Spec.Provider.Source.Name,
		},
		&admitter.sourceProvider)

	if err != nil {
		if admitter.plan.Spec.Archived {
			log.Info("Plan is archived, skipping validation")
			return util.ToAdmissionResponseAllow()
		} else {
			log.Error(err, "Failed to get source provider, can't determine permissions")
			return util.ToAdmissionResponseError(err)
		}
	}

	providerGR, err := api.GetGroupResource(&api.Provider{})
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	// Check whether the user has permission to access the source provider
	err = util.PermitUser(ar.Request, admitter.Client, providerGR, admitter.sourceProvider.Name, admitter.sourceProvider.Namespace, util.Get)
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	err = admitter.Client.Get(
		context.TODO(),
		client.ObjectKey{
			Namespace: admitter.plan.Spec.Provider.Destination.Namespace,
			Name:      admitter.plan.Spec.Provider.Destination.Name,
		},
		&admitter.destinationProvider)
	if err != nil {
		log.Error(err, "Failed to get destination provider, can't determine permissions")
		return util.ToAdmissionResponseError(err)
	}

	// Check whether the user has permission to access the destination provider
	err = util.PermitUser(ar.Request, admitter.Client, providerGR, admitter.destinationProvider.Name, admitter.destinationProvider.Namespace, util.Get)
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	admitter.plan.Referenced.Provider.Source = &admitter.sourceProvider
	admitter.plan.Referenced.Provider.Destination = &admitter.destinationProvider

	if admitter.destinationProvider.IsHost() {
		// Check whether the user has permission to create VMs in the target namespace
		err = util.PermitUser(ar.Request, admitter.Client, cnv.Resource("virtualmachines"), "", admitter.plan.Spec.TargetNamespace, util.Create)
		if err != nil {
			log.Error(err, "Unable to migrate to namespace")
			return util.ToAdmissionResponseError(err)
		}
	}

	// Check whether user has permission to access the VMs from the plan
	if admitter.sourceProvider.IsHost() {
		for _, planvm := range admitter.plan.Spec.VMs {
			err = util.PermitUser(ar.Request, admitter.Client, cnv.Resource("virtualmachines"), planvm.Name, planvm.Namespace, util.Get)
			if err != nil {
				log.Error(err, "Unable to access VM")
				return util.ToAdmissionResponseError(err)
			}
		}
	}

	// Check whether the user has permission to read the secrets referenced
	// by the plan and the secrets of the target namespace the plan copies
	// them to.
	err = validatePlanSecretAccess(ar.Request, admitter.Client, &admitter.plan, &admitter.sourceProvider, &admitter.destinationProvider)
	if err != nil {
		log.Error(err, "Unable to access secrets")
		return util.ToAdmissionResponseError(err)
	}

	// Validate the plan-level pod overrides.
	if admitter.podOverridesChanged(ar.Request) {
		err = admitter.validatePodOverrides(ar.Request)
		if err != nil {
			log.Error(err, "Invalid plan pod overrides")
			return util.ToAdmissionResponseError(err)
		}
	}

	err = admitter.validateStorageMapAccess(ar)
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	err = admitter.validateStorage()
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	err = admitter.validateWarmMigrations()
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	err = admitter.validateLUKS()
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	return util.ToAdmissionResponseAllow()
}
