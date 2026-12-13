package plan

import (
	"context"
	"errors"
	"fmt"
	"sort"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	adapter "github.com/kubev2v/forklift/pkg/controller/plan/adapter/vsphere"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	"github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libref "github.com/kubev2v/forklift/pkg/lib/ref"
	libutil "github.com/kubev2v/forklift/pkg/lib/util"
	core "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Condition type reported when the api clone method lacks host credentials.
const HostCredentialsNotReady = "HostCredentialsNotReady"

// validateHostCredentials checks that every ESXi host that could perform a
// copy-offload clone has a Ready Host CR carrying SDK credentials.
//
// This only applies to the "api" clone method. Unlike the VIB and SSH methods,
// it issues CopyVirtualDisk against the ESXi host itself -- the same call made
// through vCenter copies the data but does not offload to VAAI XCOPY -- so the
// populator must be able to log in to that host directly.
func (r *Reconciler) validateHostCredentials(ctx *plancontext.Context) error {
	plan := ctx.Plan

	sourceProvider := plan.Provider.Source
	if sourceProvider == nil || sourceProvider.Type() != api.VSphere {
		plan.Status.DeleteCondition(HostCredentialsNotReady)
		return nil
	}
	if !r.planUsesVSphereXcopyPopulator(plan) {
		plan.Status.DeleteCondition(HostCredentialsNotReady)
		return nil
	}
	if sourceProvider.Spec.Settings[api.ESXiCloneMethod] != api.ESXiCloneMethodAPI {
		plan.Status.DeleteCondition(HostCredentialsNotReady)
		return nil
	}

	hostIDs, err := r.hostsRequiringCredentials(ctx)
	if err != nil {
		return err
	}

	readyHosts, err := r.readyHostCRs(ctx)
	if err != nil {
		return err
	}

	var problems []string
	for _, hostID := range hostIDs {
		if hostID == "" {
			problems = append(problems, "the ESXi host for a selected disk could not be determined")
			continue
		}
		hostDef, found := readyHosts[hostID]
		if !found {
			problems = append(problems, fmt.Sprintf(
				"id:%s no Ready Host CR with credentials", hostID))
			continue
		}
		if hostDef.Spec.IpAddress == "" {
			problems = append(problems, fmt.Sprintf(
				"id:%s Host CR %q has an empty spec.ipAddress", hostID, hostDef.Name))
			continue
		}
		secret := &core.Secret{}
		if ctx.Get(context.TODO(), client.ObjectKey{
			Namespace: hostDef.Spec.Secret.Namespace,
			Name:      hostDef.Spec.Secret.Name,
		}, secret) != nil {
			problems = append(problems, fmt.Sprintf(
				"id:%s secret %q of Host CR %q cannot be read", hostID, hostDef.Spec.Secret.Name, hostDef.Name))
			continue
		}
		// The host secret carries the credentials a host connection would
		// use. Only the source provider secret of an ESXi endpoint provider
		// (sdkEndpoint=esxi) can supply missing keys; for vCenter providers
		// the provider secret authenticates to vCenter, not to ESXi, so the
		// host secret alone is used and missing credentials fail here.
		esxiEndpoint := ctx.Source.Provider.Spec.Settings[api.SDK] == api.ESXI
		var effective *core.Secret
		if esxiEndpoint {
			effective = libutil.SecretWithFallback(secret, ctx.Source.Secret, "user", "password")
		} else {
			effective = secret
		}
		if len(effective.Data["user"]) == 0 || len(effective.Data["password"]) == 0 {
			problem := fmt.Sprintf(
				"id:%s secret %q of Host CR %q is missing 'user' or 'password'", hostID, hostDef.Spec.Secret.Name, hostDef.Name)
			if esxiEndpoint {
				problem += " (and the source provider secret does not carry credentials to fall back to)"
			}
			problems = append(problems, problem)
		}
	}

	if len(problems) == 0 {
		plan.Status.DeleteCondition(HostCredentialsNotReady)
		return nil
	}

	sort.Strings(problems)
	plan.Status.SetCondition(libcnd.Condition{
		Type:     HostCredentialsNotReady,
		Status:   True,
		Reason:   NotValid,
		Category: api.CategoryCritical,
		Message: fmt.Sprintf(
			"The 'esxiCloneMethod' setting on provider '%s' is '%s', which performs the copy through the ESXi host's own API and therefore needs credentials for each host that may run a copy. See the Items field for the hosts that are not ready.",
			sourceProvider.Name, api.ESXiCloneMethodAPI),
		Suggestion: hostCredentialsSuggestion(sourceProvider),
		Items:      problems,
	})

	return nil
}

// hostCredentialsSuggestion builds the recovery guidance for the
// HostCredentialsNotReady condition. Creating a Host CR with an explicit
// Host secret works for both endpoint types; only an ESXi endpoint provider
// (sdkEndpoint=esxi) can additionally source credentials from the provider
// secret, so that option is mentioned only then.
func hostCredentialsSuggestion(sourceProvider *api.Provider) string {
	suggestion := fmt.Sprintf(
		"Create a Host CR in namespace '%s' for each listed ESXi host, with spec.ipAddress set to an address serving the host SDK and spec.secret referencing a secret with 'user' and 'password' keys",
		sourceProvider.Namespace)
	if sourceProvider.Spec.Settings[api.SDK] == api.ESXI {
		suggestion += ", or a source provider whose secret carries credentials"
	}
	return suggestion + "."
}

// hostsRequiringCredentials returns the IDs of every ESXi host that could be
// asked to perform a clone for this plan.
//
// Each selected disk uses its mapping's dedicated migration hosts, when set,
// or the VM's current host. Unused mappings do not require credentials.
func (r *Reconciler) hostsRequiringCredentials(ctx *plancontext.Context) ([]string, error) {
	plan := ctx.Plan
	ids := map[string]bool{}

	for i := range plan.Spec.VMs {
		ref := &plan.Spec.VMs[i].Ref
		if ref.NotSet() {
			continue
		}
		v, pErr := ctx.Source.Inventory.VM(ref)
		if pErr != nil {
			// VM validation reports missing and ambiguous refs.
			if errors.As(pErr, &web.NotFoundError{}) || errors.As(pErr, &web.RefNotUniqueError{}) {
				continue
			}
			return nil, liberr.Wrap(pErr)
		}
		if vm, ok := v.(*vsphere.VM); ok {
			builder := &adapter.Builder{Context: ctx}
			hosts, err := builder.HostIDsForCopy(vm)
			if err != nil {
				return nil, liberr.Wrap(err)
			}
			for _, host := range hosts {
				ids[host] = true
			}
		}
	}

	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

// readyHostCRs returns the Ready Host CRs of the plan's source provider, keyed
// by inventory host ID.
func (r *Reconciler) readyHostCRs(ctx *plancontext.Context) (map[string]*api.Host, error) {
	list := &api.HostList{}
	err := r.List(
		context.TODO(),
		list,
		&client.ListOptions{Namespace: ctx.Plan.Provider.Source.Namespace},
	)
	if err != nil {
		return nil, liberr.Wrap(err)
	}

	hosts := map[string]*api.Host{}
	for i := range list.Items {
		host := &list.Items[i]
		if !libref.Equals(&host.Spec.Provider, &ctx.Plan.Spec.Provider.Source) {
			continue
		}
		if !host.Status.HasCondition(libcnd.Ready) {
			continue
		}
		ref := host.Spec.Ref
		m := &vsphere.Host{}
		if pErr := ctx.Source.Inventory.Find(m, ref); pErr != nil {
			if errors.As(pErr, &web.NotFoundError{}) {
				continue
			}
			return nil, liberr.Wrap(pErr)
		}
		// Ready can be stale (a cached status), so the binding is
		// re-verified against the current state before declaring credentials usable.
		secret := &core.Secret{}
		if ctx.Get(context.TODO(), client.ObjectKey{
			Namespace: host.Spec.Secret.Namespace,
			Name:      host.Spec.Secret.Name,
		}, secret) != nil {
			continue
		}
		if vsphere.CheckHostBinding(host, ctx.Source.Provider, secret, m) != nil {
			continue
		}
		hosts[m.ID] = host
	}

	return hosts, nil
}
