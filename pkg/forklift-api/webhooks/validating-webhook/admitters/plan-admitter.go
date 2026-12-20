package admitters

import (
	"context"
	"encoding/json"
	"fmt"

	admissionv1 "k8s.io/api/admission/v1beta1"
	v1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	cnv "kubevirt.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/forklift-api/webhooks/util"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libref "github.com/kubev2v/forklift/pkg/lib/ref"
)

// secretsGroupResource is the GroupResource for core Kubernetes Secrets,
// used in SubjectAccessReview authorization checks.
var secretsGroupResource = schema.GroupResource{Resource: "secrets"}

// podsGroupResource is the GroupResource for core Kubernetes Pods, used
// in SubjectAccessReview authorization checks.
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
// name the same providers as the plan and grant get on its offload secrets.
//
// A plan can still be admitted when the map is missing or does not yet
// offload. Migration admission re-checks the live map so a later offload
// enablement cannot deliver secrets the migration author cannot read.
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

	_, _, err = authorizePlanOffloadCredentials(ar.Request, admitter.Client, &admitter.plan)
	if err != nil {
		log.Error(err, "Plan author cannot use the storage map for copy offload", "storageMap", mapRef.Name)
		return err
	}

	return nil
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

// validateSecretAccess enforces that the requesting user is authorized to
// read every secret the plan's execution reads with the controller's own
// privileges and copies into the tenant-chosen target namespace.
func (admitter *PlanAdmitter) validateSecretAccess(request *admissionv1.AdmissionRequest) error {
	return validatePlanSecretAccess(request, admitter.Client, &admitter.plan, &admitter.sourceProvider, &admitter.destinationProvider)
}

// podOverridesChanged reports whether the request introduces or changes
// the plan-level pod overrides (spec.virtV2vImage, spec.serviceAccount).
// An update that leaves both fields untouched does not alter what the
// migration pods run, so it is admitted without re-authorization: the
// overrides were authorized by the user who set them.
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
		// Unreadable previous state cannot be shown unchanged; enforce.
		return true
	}
	return previous.Spec.VirtV2vImage != current.VirtV2vImage ||
		previous.Spec.ServiceAccount != current.ServiceAccount
}

// validatePodOverrides enforces the authorization the plan-level pod
// overrides require. The plan controller runs migration pods — VDDK
// validation, conversion, population — in the plan's target namespace,
// and hook pods in the plan's own namespace, using the container image
// and service account recorded on the plan. Left to operator settings
// (VIRT_V2V_IMAGE, controller_migration_service_account) both reflect an
// administrator's choice; recorded on a plan they hand the choice to
// whoever can create one, and the controller runs the resulting pods
// with its own privileges — a restricted tenant would gain capabilities
// (an arbitrary container image, any service account's identity) they do
// not otherwise have in those namespaces. Both fields are therefore held
// to the requesting user's own ability to create pods where the pods
// will run: a user who could create the pods anyway gains nothing, while
// a restricted tenant is denied instead of escalating.
func (admitter *PlanAdmitter) validatePodOverrides(request *admissionv1.AdmissionRequest) error {
	spec := admitter.plan.Spec
	if spec.VirtV2vImage != "" {
		err := util.PermitUser(request, admitter.Client, podsGroupResource, "", spec.TargetNamespace, util.Create)
		if err != nil {
			return liberr.Wrap(err, "spec.virtV2vImage requires the requesting user to be able to create pods in the plan's target namespace")
		}
	}
	if spec.ServiceAccount != "" {
		// Migration pods run in the target namespace; hook pods run in
		// the plan's namespace and resolve to the same service account.
		for _, namespace := range []string{spec.TargetNamespace, admitter.plan.Namespace} {
			err := util.PermitUser(request, admitter.Client, podsGroupResource, "", namespace, util.Create)
			if err != nil {
				return liberr.Wrap(err, "spec.serviceAccount requires the requesting user to be able to create pods in the plan's and target namespaces")
			}
		}
	}
	return nil
}

// validatePlanSecretAccess enforces the secret authorization a plan's
// execution requires: the plan's migration controller reads the source
// provider's credentials and the LUKS decryption secrets referenced by the
// plan's VMs, using its own cluster-wide privileges, and copies them into
// a Secret in the plan's tenant-chosen target namespace, where the
// requesting user can read them. Migration pods, which may run a
// plan-specified image, mount these copies. Requiring read access to
// every secret the flow copies ensures the controller never
// re-materializes a secret the requesting user could not have read anyway
// — whether it lives in the same namespace as the plan, the provider, or
// anywhere else — which would allow a user to exfiltrate credentials from
// namespaces they have no access to. The plan and migration admitters
// share this validation: creating either is what sets the controller's
// copies in motion.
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

	// The controller copies the source provider's credentials verbatim
	// into the plan's target namespace (populator and CDI imports) and
	// builds a connection secret from them in the plan's namespace
	// (conversion and deep inspection pods). The requesting user must be
	// able to read the provider's secret directly.
	if err := validateProviderSecretAccess(request, cl, sourceProvider); err != nil {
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

	admitter.plan.Provider.Source = &admitter.sourceProvider
	admitter.plan.Provider.Destination = &admitter.destinationProvider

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

	err = admitter.validateStorageMapAccess(ar)
	if err != nil {
		return util.ToAdmissionResponseError(err)
	}

	// Check whether the user has permission to read the secrets referenced
	// by the plan and the secrets of the target namespace the plan copies
	// them to.
	err = admitter.validateSecretAccess(ar.Request)
	if err != nil {
		log.Error(err, "Unable to access secrets")
		return util.ToAdmissionResponseError(err)
	}

	// Check whether the user may set the pod image and service account
	// overrides carried on the plan.
	if admitter.podOverridesChanged(ar.Request) {
		err = admitter.validatePodOverrides(ar.Request)
		if err != nil {
			log.Error(err, "Unable to override the pod image or service account")
			return util.ToAdmissionResponseError(err)
		}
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
