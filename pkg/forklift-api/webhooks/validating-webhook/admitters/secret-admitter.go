package admitters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/controller/provider/container"
	webhookutils "github.com/kubev2v/forklift/pkg/forklift-api/webhooks/util"
	libcontainer "github.com/kubev2v/forklift/pkg/lib/inventory/container"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/lib/util"
	"github.com/kubev2v/forklift/pkg/settings"
	admissionv1 "k8s.io/api/admission/v1beta1"
	core "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Application settings.
var Settings = &settings.Settings

var log = logging.WithName("admitter")

func init() {
	err := Settings.Inventory.Load()
	if err != nil {
		panic(err)
	}
}

type SecretAdmitter struct {
	ar     *admissionv1.AdmissionReview
	secret core.Secret
	Client client.Client
}

var resourceTypeToValidateFunc = map[string]func(*SecretAdmitter) *admissionv1.AdmissionResponse{
	"providers": func(admitter *SecretAdmitter) *admissionv1.AdmissionResponse {
		return admitter.validateProviderSecret()
	},
	"hosts": func(admitter *SecretAdmitter) *admissionv1.AdmissionResponse {
		return admitter.validateHostSecret()
	},
}

func (admitter *SecretAdmitter) Admit(ar *admissionv1.AdmissionReview) *admissionv1.AdmissionResponse {
	log.Info("secret admitter was called")
	admitter.ar = ar
	raw := ar.Request.Object.Raw

	err := json.Unmarshal(raw, &admitter.secret)
	if err != nil {
		log.Error(err, "secret webhook error, failed to unmarshel secret")
		return webhookutils.ToAdmissionResponseError(err)
	}

	// The label createdForResourceType must exist due to the configuration of the webhook
	resourceType := admitter.secret.GetLabels()["createdForResourceType"]
	if validate, ok := resourceTypeToValidateFunc[resourceType]; ok {
		return validate(admitter)
	}

	return webhookutils.ToAdmissionResponseAllow()
}

func (admitter *SecretAdmitter) validateProviderSecret() *admissionv1.AdmissionResponse {
	var insecure bool
	if val, ok := admitter.secret.Data["insecure"]; ok {
		var err error
		if insecure, err = strconv.ParseBool(string(val)); err != nil {
			return webhookutils.ToAdmissionResponseError(fmt.Errorf("invalid value for 'insecure' field"))
		}
	}

	if _, hasCACert := util.GetCACert(&admitter.secret); hasCACert && insecure {
		return webhookutils.ToAdmissionResponseError(fmt.Errorf("received a request to add insecure provider with a CA certificate"))
	}

	if createdForProviderType, ok := admitter.secret.GetLabels()["createdForProviderType"]; ok {
		providerType := api.ProviderType(createdForProviderType)

		if admitter.ar.Request.Operation == admissionv1.Update && providerType == api.Ova {
			// there's no need to proceed to provider connection test since the URL
			// does not change and credentials are not specified
			return admitter.validateUpdateOfOVAProviderSecret()
		}

		collector, err := admitter.buildProviderCollector(&providerType)
		if err != nil {
			return webhookutils.ToAdmissionResponseError(err)
		}

		log.Info("Starting provider connection test")
		if status, err := collector.Test(); err != nil {
			if status == http.StatusUnauthorized || status == http.StatusBadRequest {
				log.Info("Connection test failed, failing", "status", status)
				return &admissionv1.AdmissionResponse{
					Allowed: false,
					Result: &metav1.Status{
						Code:    http.StatusForbidden,
						Message: "Invalid credentials",
					},
				}
			} else {
				// Connection errors can embed the secret's credentials.
				log.Info("Connection test failed, yet passing", "status", status, "error", util.RedactSecret(err.Error(), &admitter.secret))
			}
		} else {
			log.Info("Test succeeded, passing")
		}
		return webhookutils.ToAdmissionResponseAllow()
	} else {
		err := errors.New("provider secret is labeled with 'createdForResourceType' but without 'createdForProviderType'")
		return webhookutils.ToAdmissionResponseError(err)
	}
}

func (admitter *SecretAdmitter) buildProviderCollector(providerType *api.ProviderType) (libcontainer.Collector, error) {
	provider := &api.Provider{
		ObjectMeta: metav1.ObjectMeta{
			Name:      admitter.secret.Name,
			Namespace: admitter.secret.Namespace,
		},
		Spec: api.ProviderSpec{
			Type: providerType,
			URL:  string(admitter.secret.Data["url"]),
		},
	}

	if collector := container.Build(nil, provider, &admitter.secret); collector != nil {
		return collector, nil
	} else {
		return nil, fmt.Errorf("incorrect 'createdForProviderType' value. Options %s", api.ProviderTypes)
	}
}

func (admitter *SecretAdmitter) validateUpdateOfOVAProviderSecret() *admissionv1.AdmissionResponse {
	urlChanged, err := admitter.isOvaUrlChanged()
	if err != nil {
		return webhookutils.ToAdmissionResponseError(err)
	}

	if urlChanged {
		log.Info("reject changing the URL of an existing OVA provider")
		return &admissionv1.AdmissionResponse{
			Allowed: false,
			Result: &metav1.Status{
				Code:    http.StatusBadRequest,
				Message: "Updating the URL field of an existing OVA provider is forbidden.",
			},
		}
	}

	return webhookutils.ToAdmissionResponseAllow()
}

func (admitter *SecretAdmitter) isOvaUrlChanged() (bool, error) {
	oldSecret := core.Secret{}
	err := admitter.Client.Get(context.TODO(), client.ObjectKey{Namespace: admitter.secret.Namespace, Name: admitter.secret.Name}, &oldSecret)
	if err != nil {
		log.Error(err, "Couldn't get the target provider secret")
		return false, err
	}

	url := oldSecret.Data["url"]
	newURL := admitter.secret.Data["url"]
	return !bytes.Equal(url, newURL), nil
}

// validateHostSecret validates a host secret against the provider it belongs
// to. A secret that carries its own credentials does not need to reference a
// provider and is admitted: there is nothing to classify, and no
// credentials ever leave the provider. The provider secret of an ESXi
// endpoint provider (sdkEndpoint=esxi) can authenticate to the host, so a
// host secret without user/password is admitted when the referenced provider
// is an ESXi endpoint (the provider secret is resolved at use time by the
// host controller). For a vCenter endpoint provider the provider secret
// authenticates to vCenter, not to ESXi, so the host secret must carry its
// own user and password. The endpoint type is only knowable from the
// provider, so a credential-less secret must reference one.
func (admitter *SecretAdmitter) validateHostSecret() *admissionv1.AdmissionResponse {
	// A secret that carries its own credentials and does not reference a
	// provider is admitted: the secret authenticates with its own
	// credentials, and there is nothing to classify. The CLI builds host
	// secrets this way. When a provider is referenced it is validated
	// below and by the host controller.
	hasCredentials := len(admitter.secret.Data["user"]) != 0 && len(admitter.secret.Data["password"]) != 0
	if hasCredentials && len(admitter.secret.Data["provider"]) == 0 {
		return webhookutils.ToAdmissionResponseAllow()
	}
	provider, err := admitter.hostProvider()
	if err != nil {
		return webhookutils.ToAdmissionResponseError(err)
	}
	if provider.Spec.Settings[api.SDK] == api.ESXI {
		return webhookutils.ToAdmissionResponseAllow()
	}
	if len(admitter.secret.Data["user"]) == 0 || len(admitter.secret.Data["password"]) == 0 {
		return webhookutils.ToAdmissionResponseError(fmt.Errorf("host secret references provider %q (vCenter endpoint) and must carry a non-empty user and password", provider.GetName()))
	}
	return webhookutils.ToAdmissionResponseAllow()
}

// hostProvider returns the vSphere provider referenced by a host secret,
// rejecting anything else (missing, unreadable, non-vSphere) because the
// endpoint type and credential model depend on it.
func (admitter *SecretAdmitter) hostProvider() (*api.Provider, error) {
	providerName := string(admitter.secret.Data["provider"])
	if providerName == "" {
		return nil, fmt.Errorf("host secret does not reference a provider; set the `provider` key to the name of the vSphere provider")
	}
	provider := &api.Provider{}
	err := admitter.Client.Get(context.TODO(), client.ObjectKey{Namespace: admitter.secret.Namespace, Name: providerName}, provider)
	if err != nil {
		if k8serr.IsNotFound(err) {
			// The provider may exist in another namespace; the host secret
			// must be in the provider's namespace.
			providerList := &api.ProviderList{}
			if lErr := admitter.Client.List(context.TODO(), providerList, &client.ListOptions{}); lErr == nil {
				for i := range providerList.Items {
					item := &providerList.Items[i]
					if item.GetName() == providerName {
						return nil, fmt.Errorf("host secret references provider %q, which is in namespace %q; the secret must be in the provider's namespace", providerName, item.GetNamespace())
					}
				}
			}
			return nil, fmt.Errorf("host secret references provider %q, which was not found in namespace %q", providerName, admitter.secret.Namespace)
		}
		log.Error(err, "failed to get the provider for host secret validation", "provider", providerName)
		return nil, fmt.Errorf("failed to read provider %q referenced by the host secret: %v", providerName, err)
	}
	if provider.Type() != api.VSphere {
		return nil, fmt.Errorf("host secret references provider %q of type %q; only vSphere providers can back hosts", providerName, provider.Type())
	}
	return provider, nil
}
