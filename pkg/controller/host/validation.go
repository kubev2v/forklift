package host

import (
	"context"
	"errors"
	"fmt"
	"strings"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	adapter "github.com/kubev2v/forklift/pkg/controller/plan/adapter/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	"github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/validation"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libref "github.com/kubev2v/forklift/pkg/lib/ref"
	libutil "github.com/kubev2v/forklift/pkg/lib/util"
	core "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Types
const (
	Validated               = "Validated"
	RefNotValid             = "RefNotValid"
	SecretNotValid          = "SecretNotValid"
	TypeNotValid            = "TypeNotValid"
	IpNotValid              = "IpNotValid"
	NamespaceNotValid       = "NamespaceNotValid"
	ConnectionTestSucceeded = "ConnectionTestSucceeded"
	ConnectionTestFailed    = "ConnectionTestFailed"
	InMaintenance           = "InMaintenance"
	NotHealthy              = "NotHealthy"
	HostStatusNotGreen      = "HostStatusNotGreen"
)

// Categories
const (
	Required = libcnd.Required
	Advisory = libcnd.Advisory
	Critical = libcnd.Critical
	Error    = libcnd.Error
	Warn     = libcnd.Warn
)

// Reasons
const (
	NotSet                 = "NotSet"
	NotFound               = "NotFound"
	NotInInventory         = "NotInInventory"
	DataErr                = "DataErr"
	TypeErr                = "TypeErr"
	Ambiguous              = "Ambiguous"
	NotInProviderNamespace = "NotInProviderNamespace"
	Completed              = "Completed"
	Tested                 = "Tested"
	StateEvaluated         = "StateEvaluated"
)

// Statuses
const (
	True  = libcnd.True
	False = libcnd.False
)

// Validate the Host resource.
func (r *Reconciler) validate(host *api.Host) error {
	err := r.validateProvider(host)
	if err != nil {
		return liberr.Wrap(err)
	}
	hostModelValue, found, err := r.validateRef(host)
	if err != nil {
		return liberr.Wrap(err)
	}
	var hostModel *vsphere.Host
	if found {
		hostModel = &hostModelValue
	}
	err = r.validateIp(host)
	if err != nil {
		return liberr.Wrap(err)
	}
	err = r.validateAddress(host, hostModel)
	if err != nil {
		return liberr.Wrap(err)
	}
	err = r.validateSecret(host)
	if err != nil {
		return liberr.Wrap(err)
	}
	host.Status.SetCondition(
		libcnd.Condition{
			Type:     Validated,
			Status:   True,
			Reason:   Completed,
			Category: Advisory,
			Message:  "The host inventory reference, IP address, and credentials have been validated.",
		})
	err = r.testConnection(host, hostModel)
	if err != nil {
		return liberr.Wrap(err)
	}

	return nil
}

// Validate provider field.
func (r *Reconciler) validateProvider(host *api.Host) error {
	pVal := validation.Provider{
		Client: r,
	}
	conditions, err := pVal.Validate(host.Spec.Provider)
	if err != nil {
		return liberr.Wrap(err)
	}
	host.Status.UpdateConditions(conditions)
	if pVal.Referenced == nil {
		return nil
	}
	host.Provider.Source = pVal.Referenced
	if providerNamespace := pVal.Referenced.Namespace; providerNamespace != host.Namespace {
		host.Status.SetCondition(
			libcnd.Condition{
				Type:     NamespaceNotValid,
				Status:   True,
				Reason:   NotInProviderNamespace,
				Category: Critical,
				Message:  fmt.Sprintf("The Host is in namespace %q, but the provider is in namespace %q; the Host must be in the same namespace as the provider", host.Namespace, providerNamespace),
			})
	}
	switch pVal.Referenced.Type() {
	case api.VSphere:
	default:
		host.Status.SetCondition(
			libcnd.Condition{
				Type:     TypeNotValid,
				Status:   True,
				Reason:   TypeErr,
				Category: Critical,
				Message:  "Provider type not supported.",
			})
	}

	return nil
}

// Validate host ref.
// Returns the host as reported by the provider's inventory; used to verify
// that a connection carrying provider credentials targets that host.
func (r *Reconciler) validateRef(host *api.Host) (hostModel vsphere.Host, found bool, err error) {
	ref := host.Spec.Ref
	if ref.NotSet() {
		host.Status.SetCondition(
			libcnd.Condition{
				Type:     RefNotValid,
				Status:   True,
				Reason:   NotSet,
				Category: Critical,
				Message:  "The `id` is not valid.",
			})
		return vsphere.Host{}, false, nil
	}
	provider := host.Provider.Source
	if provider == nil {
		return vsphere.Host{}, false, nil
	}
	inventory, err := web.NewClient(provider)
	if err != nil {
		return vsphere.Host{}, false, liberr.Wrap(err)
	}
	hostModel = vsphere.Host{}
	err = inventory.Find(&hostModel, ref)
	if err != nil {
		if errors.As(err, &web.NotFoundError{}) {
			host.Status.SetCondition(
				libcnd.Condition{
					Type:     RefNotValid,
					Status:   True,
					Reason:   NotFound,
					Category: Critical,
					Message:  "Referenced host not found.",
				})
			return vsphere.Host{}, false, nil
		}
		if errors.As(err, &web.RefNotUniqueError{}) {
			host.Status.SetCondition(
				libcnd.Condition{
					Type:     RefNotValid,
					Status:   True,
					Reason:   Ambiguous,
					Category: Critical,
					Message:  "Host reference is ambiguous.",
				})
			return vsphere.Host{}, false, nil
		}
		return vsphere.Host{}, false, liberr.Wrap(err)
	}

	return hostModel, true, nil
}

// Validate host ID field.
func (r *Reconciler) validateIp(host *api.Host) error {
	if host.Spec.IpAddress == "" {
		host.Status.SetCondition(
			libcnd.Condition{
				Type:     IpNotValid,
				Status:   True,
				Reason:   NotSet,
				Category: Critical,
				Message:  "The `ipAddress` is not valid.",
			})
	}

	return nil
}

// Validate the host connection address.
// The address must be an address of the host as reported by the provider's
// inventory (the management server, or a VNIC). Connections to any other
// endpoint are not allowed: provider credentials must not be delivered to
// an address the provider does not know.
func (r *Reconciler) validateAddress(host *api.Host, hostModel *vsphere.Host) error {
	provider := host.Provider.Source
	if provider == nil || provider.Type() != api.VSphere {
		// Only vSphere providers dial hosts.
		return nil
	}
	if hostModel == nil {
		// The ref validation reported why.
		return nil
	}
	want := libutil.NormalizeEndpointHost(host.Spec.IpAddress)
	if want == "" {
		// validateIp reports an empty address.
		return nil
	}
	addresses := []string{hostModel.ManagementServerIp}
	for _, adapter := range hostModel.NetworkAdapters {
		addresses = append(addresses, adapter.IpAddress)
	}
	normalized := []string{}
	for _, a := range addresses {
		if h := libutil.NormalizeEndpointHost(a); h != "" {
			normalized = append(normalized, h)
		}
	}
	for _, candidate := range normalized {
		if candidate == want {
			return nil
		}
	}
	var message string
	if len(normalized) == 0 {
		message = fmt.Sprintf("The provider inventory does not report an address for host %q; set an address the inventory reports on the Host CR", host.Name)
	} else {
		message = fmt.Sprintf("The `ipAddress` %q is not an address of host %q as reported by the provider inventory (%s); set an address the inventory reports on the Host CR", host.Spec.IpAddress, host.Name, strings.Join(normalized, ", "))
	}
	host.Status.SetCondition(
		libcnd.Condition{
			Type:     IpNotValid,
			Status:   True,
			Reason:   NotInInventory,
			Category: Critical,
			Message:  message,
		})
	return nil
}

// Validate secret (ref).
//  1. The references is complete.
//  2. The secret exists.
//  3. the content of the secret is valid.
func (r *Reconciler) validateSecret(host *api.Host) (err error) {
	ref := host.Spec.Secret
	cnd := libcnd.Condition{
		Type:     SecretNotValid,
		Status:   True,
		Reason:   NotSet,
		Category: Critical,
		Message:  "The `secret` is not set.",
	}
	if !libref.RefSet(&ref) {
		host.Status.SetCondition(cnd)
		return nil
	}
	// NotFound
	secret := &core.Secret{}
	key := client.ObjectKey{
		Namespace: ref.Namespace,
		Name:      ref.Name,
	}
	err = r.Get(context.TODO(), key, secret)
	if k8serr.IsNotFound(err) {
		cnd.Reason = NotFound
		cnd.Message = "The `secret` cannot be found."
		host.Status.SetCondition(cnd)
		return nil
	}
	if err != nil {
		err = liberr.Wrap(err)
		return err
	}
	// The secret must be in the same namespace as the provider.
	provider := host.Provider.Source
	if provider != nil && ref.Namespace != provider.Namespace {
		cnd.Reason = NotInProviderNamespace
		cnd.Type = NamespaceNotValid
		cnd.Message = fmt.Sprintf("The `secret` is in namespace %q, but the provider is in namespace %q; the secret must be in the same namespace as the provider", ref.Namespace, provider.Namespace)
		host.Status.SetCondition(cnd)
		return nil
	}
	// The secret may reference the provider it belongs to; the reference
	// must match the provider referenced by the Host, so credentials are
	// not attributed to a provider the user did not choose.
	if providerName := string(secret.Data["provider"]); providerName != "" {
		providerRef := host.Spec.Provider
		if providerRef.Name != providerName {
			cnd.Reason = DataErr
			cnd.Message = fmt.Sprintf("The `provider` key in the secret references provider %q, but the Host references provider %q", providerName, providerRef.Name)
			host.Status.SetCondition(cnd)
			return nil
		}
	}
	// Validate the credentials the host connection would use: the secret's
	// own values, falling back to the values in the source provider secret
	// for keys that are missing or empty (ESXi endpoint providers only).
	// The secret itself is left unchanged. A provider secret that cannot be
	// read fails reconciliation so it can be retried.
	secret, err = r.effectiveSecret(secret, provider)
	if err != nil {
		return liberr.Wrap(err, "failed to resolve the credentials for the Host")
	}
	// The secret must be in the same namespace as the provider.
	provider := host.Provider.Source
	if provider != nil && ref.Namespace != provider.Namespace {
		cnd.Reason = NotInProviderNamespace
		cnd.Type = NamespaceNotValid
		cnd.Message = fmt.Sprintf("The `secret` is in namespace %q, but the provider is in namespace %q; the secret must be in the same namespace as the provider", ref.Namespace, provider.Namespace)
		host.Status.SetCondition(cnd)
		return nil
	}
	// The secret may reference the provider it belongs to; the reference
	// must match the provider referenced by the Host, so credentials are
	// not attributed to a provider the user did not choose.
	if providerName := string(secret.Data["provider"]); providerName != "" {
		providerRef := host.Spec.Provider
		if providerRef.Name != providerName {
			cnd.Reason = DataErr
			cnd.Message = fmt.Sprintf("The `provider` key in the secret references provider %q, but the Host references provider %q", providerName, providerRef.Name)
			host.Status.SetCondition(cnd)
			return nil
		}
	}
	// Validate the credentials the host connection would use: the secret's
	// own values, falling back to the values in the source provider secret
	// for keys that are missing or empty (ESXi endpoint providers only).
	// The secret itself is left unchanged.
	secret = r.effectiveSecret(secret, provider)
	host.Secret = secret
	// DataErr
	keyList := []string{}
	if provider != nil {
		switch provider.Type() {
		case api.VSphere:
			keyList = []string{
				"user",
				"password",
			}
			// Certificate authentication happens at connection time:
			// testConnection passes the inventory thumbprint to
			// ConnectProvider, which authenticates the endpoint
			// certificate against it (or against the CA/system pool
			// when no thumbprint is available) before any credential
			// is sent, unless insecureSkipVerify is set.
		}
	}
	for _, key := range keyList {
		if _, found := secret.Data[key]; !found {
			cnd.Items = append(cnd.Items, key)
		}
	}
	if len(cnd.Items) > 0 {
		cnd.Reason = DataErr
		cnd.Message = "The `secret` missing required data."
		host.Status.SetCondition(cnd)
	}

	return nil
}

// effectiveSecret returns the credentials a host connection would use: the
// host secret's own values. Only the provider secret of an ESXi endpoint
// provider (sdkEndpoint=esxi) can supply missing keys; for vCenter providers
// the provider secret authenticates to vCenter, not to ESXi, so the host
// secret alone is used and missing credentials fail validation. Only
// vSphere providers back host connections. The secret itself is left
// unchanged. Callers must have verified that secret, host and provider
// share a namespace. A host secret that already carries its own user and
// password is complete: it is used as-is, without reading the provider
// secret. Otherwise the provider secret is required; a read failure is
// returned so that reconciliation retries instead of reporting the host as
// uncredentialed.
func (r *Reconciler) effectiveSecret(secret *core.Secret, provider *api.Provider) (*core.Secret, error) {
	if provider == nil || provider.Type() != api.VSphere || provider.Spec.Settings[api.SDK] != api.ESXI {
		return secret, nil
	}
	if len(secret.Data["user"]) > 0 && len(secret.Data["password"]) > 0 {
		// Complete host credentials; use them without reading the provider secret.
		return secret, nil
	}
	ref := provider.Spec.Secret
	providerSecret := &core.Secret{}
	if err := r.Get(context.TODO(), client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, providerSecret); err != nil {
		return nil, liberr.Wrap(err, "failed to get the provider secret for the Host secret credentials fallback", "secret", ref.Namespace+"/"+ref.Name)
	}
	return libutil.SecretWithFallback(secret, providerSecret, "user", "password", "insecureSkipVerify"), nil
}

// Test connection.
func (r *Reconciler) testConnection(host *api.Host, hostModel *vsphere.Host) (err error) {
	if host.Status.HasBlockerCondition() {
		return
	}
	provider := host.Provider.Source
	if provider == nil {
		return
	}
	secret := host.Secret
	var testErr error
	switch provider.Type() {
	case api.VSphere:
		url := fmt.Sprintf("https://%s/sdk", host.Spec.IpAddress)
		if hostModel == nil {
			hostModel = &vsphere.Host{}
			inventory, iErr := web.NewClient(provider)
			if iErr != nil {
				err = liberr.Wrap(iErr)
				return
			}
			pErr := inventory.Find(hostModel, host.Spec.Ref)
			if pErr != nil {
				err = liberr.Wrap(pErr)
				return
			}
		}
		if hostModel.InMaintenanceMode {
			host.Status.SetCondition(
				libcnd.Condition{
					Type:     InMaintenance,
					Status:   True,
					Reason:   StateEvaluated,
					Category: Critical,
					Message:  "Host is in maintenance mode.",
				},
			)
		}
		setOverallStatusConditions(host, hostModel.Status)
		secret.Data["thumbprint"] = []byte(hostModel.Thumbprint)
		h := adapter.EsxHost{
			Secret: secret,
			URL:    url,
		}
		r.Log.V(1).Info(
			"Testing connection.",
			"url",
			url)
		testErr = h.TestConnection()
		if testErr != nil {
			r.Log.V(1).Info(
				"Connection test, failed",
				"url",
				url,
				"reason",
				testErr.Error())
		}
	default:
		return
	}
	if testErr == nil {
		host.Status.SetCondition(
			libcnd.Condition{
				Type:     ConnectionTestSucceeded,
				Status:   True,
				Reason:   Tested,
				Category: Required,
				Message:  "Connection test, succeeded.",
			})
	} else {
		host.Status.SetCondition(
			libcnd.Condition{
				Type:     ConnectionTestFailed,
				Status:   True,
				Reason:   Tested,
				Category: Critical,
				Message: fmt.Sprintf(
					"Could not connect to the ESXi host, please check credentials. Error: %s",
					testErr.Error()),
			})
	}

	return
}

// setOverallStatusConditions maps vSphere HostSystem.overallStatus onto Host
// conditions. Only red blocks Ready (Critical NotHealthy), any non-green value
// is surfaced as a Warn concern.
func setOverallStatusConditions(host *api.Host, overallStatus string) {
	if overallStatus != "green" {
		host.Status.SetCondition(
			libcnd.Condition{
				Type:     HostStatusNotGreen,
				Status:   True,
				Reason:   StateEvaluated,
				Category: Warn,
				Message:  fmt.Sprintf("Host overallStatus is %q (expected green).", overallStatus),
			},
		)
	}
	if overallStatus == "red" {
		host.Status.SetCondition(
			libcnd.Condition{
				Type:     NotHealthy,
				Status:   True,
				Reason:   StateEvaluated,
				Category: Critical,
				Message:  "Host overallStatus is red.",
			},
		)
	}
}
