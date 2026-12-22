package vsphere

import (
	"fmt"
	"strings"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	libutil "github.com/kubev2v/forklift/pkg/lib/util"

	core "k8s.io/api/core/v1"
)

// ReportedAddresses returns the normalized address candidates the inventory
// reports for the host: the management server IP and the IPs of its network
// adapters. Empty candidates are dropped.
func (r *Host) ReportedAddresses() []string {
	if r == nil {
		return nil
	}
	addresses := []string{r.ManagementServerIp}
	for _, adapter := range r.NetworkAdapters {
		addresses = append(addresses, adapter.IpAddress)
	}
	out := []string{}
	for _, a := range addresses {
		if h := libutil.NormalizeEndpointHost(a); h != "" {
			out = append(out, h)
		}
	}
	return out
}

// AddressReported reports whether address (as used in a Host's spec.ipAddress)
// is an address the inventory reports for this host.
func AddressReported(address string, r *Host) bool {
	want := libutil.NormalizeEndpointHost(address)
	if want == "" {
		return false
	}
	for _, candidate := range r.ReportedAddresses() {
		if candidate == want {
			return true
		}
	}
	return false
}

// CheckHostBinding verifies that a Ready Host CR's binding is still valid
// before its credentials are used, so that credentials cannot be used to
// reach an endpoint the Host checks would reject.
//
// Ready can be stale (a cached status), so it is used only as a candidate
// filter and the binding is re-verified against the current state:
//   - the Host is Ready (credentials are never used for a host that is not
//     Ready), and the Host status reflects its current generation,
//   - the referenced secret is in the provider's namespace,
//   - the `provider` key of the secret, when set, names the provider
//     referenced by the Host,
//   - the Host address is an address the inventory reports for the referenced
//     host (skipped when inventoryHost is nil; the inventory lookup failure is
//     reported by the caller).
//
// secret must be the stored secret (not an effective/merged one).
func CheckHostBinding(host *api.Host, provider *api.Provider, secret *core.Secret, inventoryHost *Host) error {
	if host == nil {
		return &HostBindingError{Reason: "the Host is missing"}
	}
	if !host.Status.HasCondition(libcnd.Ready) {
		return &HostBindingError{Reason: fmt.Sprintf("Host %q is not Ready", host.Name)}
	}
	if host.Status.ObservedGeneration != host.Generation {
		return &HostBindingError{Reason: fmt.Sprintf(
			"the status of Host %q does not reflect its current generation (generation %d, observed %d); wait for the Host to be re-reconciled",
			host.Name, host.Generation, host.Status.ObservedGeneration)}
	}
	if provider == nil {
		return &HostBindingError{Reason: fmt.Sprintf("Host %q has no source provider", host.Name)}
	}
	ref := host.Spec.Secret
	if ref.Namespace != provider.Namespace {
		return &HostBindingError{Reason: fmt.Sprintf(
			"secret %q of Host %q is in namespace %q, but the provider is in namespace %q; the secret must be in the provider's namespace",
			ref.Name, host.Name, ref.Namespace, provider.Namespace)}
	}
	if name := string(secret.Data["provider"]); name != "" && name != host.Spec.Provider.Name {
		return &HostBindingError{Reason: fmt.Sprintf(
			"the `provider` key of secret %q of Host %q references provider %q, but the Host references provider %q",
			ref.Name, host.Name, name, host.Spec.Provider.Name)}
	}
	if inventoryHost != nil {
		if strings.TrimSpace(host.Spec.IpAddress) == "" {
			return &HostBindingError{Reason: fmt.Sprintf("Host %q has an empty spec.ipAddress", host.Name)}
		}
		if !AddressReported(host.Spec.IpAddress, inventoryHost) {
			return &HostBindingError{Reason: fmt.Sprintf(
				"spec.ipAddress %q of Host %q is not an address of the host as reported by the provider inventory (%s)",
				host.Spec.IpAddress, host.Name, strings.Join(inventoryHost.ReportedAddresses(), ", "))}
		}
	}
	return nil
}

// HostBindingError reports why a Ready Host CR cannot be used as a credential
// source right now.
type HostBindingError struct {
	Reason string
}

func (e *HostBindingError) Error() string {
	return e.Reason
}
