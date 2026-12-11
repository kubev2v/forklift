package ocp

import (
	"context"
	"fmt"
	"sort"
	"strings"

	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	authv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// Permissions required on an OpenShift cluster used as an MTV provider,
// mirroring the shipped forklift-migrator-role
// (operator/config/rbac/forklift-controller_migrator_role.yml) - the
// ClusterRole the documentation tells users to bind the provider service
// account to. The check is advisory: a provider whose service account is
// missing permissions is still validated, but migrations are likely to fail
// part-way (for example at 0% initialization, where the plan controller
// lists leftover pods and jobs in the target namespace) with RBAC Forbidden
// errors (MTV-7066).
func RequiredRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		{
			APIGroups: []string{""},
			Resources: []string{"events"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"config.openshift.io"},
			Resources: []string{"networks"},
			Verbs:     []string{"get"},
		},
		{
			APIGroups: []string{"batch"},
			Resources: []string{"jobs"},
			Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{""},
			Resources: []string{
				"pods", "pods/log", "secrets", "configmaps", "services",
				"namespaces", "persistentvolumes", "persistentvolumeclaims",
			},
			Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{"k8s.cni.cncf.io"},
			Resources: []string{"network-attachment-definitions"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"storage.k8s.io"},
			Resources: []string{"storageclasses"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"snapshot.storage.k8s.io"},
			Resources: []string{"volumesnapshots", "volumesnapshotcontents"},
			Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{"kubevirt.io"},
			Resources: []string{
				"virtualmachines", "virtualmachines/finalizers", "virtualmachineinstancemigrations",
			},
			Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{"kubevirt.io"},
			Resources: []string{"kubevirts", "virtualmachineinstances"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"subresources.kubevirt.io"},
			Resources: []string{"virtualmachineinstances/console"},
			Verbs:     []string{"get"},
		},
		{
			APIGroups: []string{"cdi.kubevirt.io"},
			Resources: []string{"datavolumes", "datavolumes/finalizers"},
			Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{"export.kubevirt.io"},
			Resources: []string{"virtualmachineexports"},
			Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{"instancetype.kubevirt.io"},
			Resources: []string{"virtualmachineclusterpreferences", "virtualmachineclusterinstancetypes"},
			Verbs:     []string{"get", "list", "watch"},
		},
		{
			APIGroups: []string{"instancetype.kubevirt.io"},
			Resources: []string{"virtualmachinepreferences", "virtualmachineinstancetypes"},
			Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{"multicluster.x-k8s.io"},
			Resources: []string{"serviceexports"},
			Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		},
	}
}

// CheckPermissions asks the remote cluster - with the provider's own
// credentials - for the effective rules of the service account (one
// SelfSubjectRulesReview; self-service, needs no permissions of its own)
// and reports which of the required permissions are missing. checked is
// false when the authorization layer could not evaluate the rules.
func CheckPermissions(cfg *rest.Config) (missing []string, checked bool, err error) {
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, false, liberr.Wrap(err)
	}
	review, err := clientset.AuthorizationV1().SelfSubjectRulesReviews().Create(
		context.TODO(),
		&authv1.SelfSubjectRulesReview{
			Spec: authv1.SelfSubjectRulesReviewSpec{Namespace: "default"},
		},
		meta.CreateOptions{})
	if err != nil {
		return nil, false, liberr.Wrap(err)
	}
	if review.Status.EvaluationError != "" {
		return nil, false, nil
	}
	return MissingPermissions(RequiredRules(), review.Status.ResourceRules), true, nil
}

// MissingPermissions returns the required (apiGroup, resource, verb)
// combinations not covered by the granted rules, formatted as
// "verb group/resource" strings (the core apiGroup is shown as "core").
func MissingPermissions(required []rbacv1.PolicyRule, granted []authv1.ResourceRule) []string {
	var missing []string
	for _, rule := range required {
		for _, group := range rule.APIGroups {
			for _, resource := range rule.Resources {
				for _, verb := range rule.Verbs {
					if !anyRuleGrants(granted, group, resource, verb) {
						missing = append(missing, fmt.Sprintf("%s %s/%s", verb, groupLabel(group), resource))
					}
				}
			}
		}
	}
	sort.Strings(missing)
	return missing
}

// FormatMissing builds the suggestion attached to the warning condition.
func FormatMissing(missing []string) string {
	return "Grant the missing permissions to the provider service account " +
		"(for example by binding it to a ClusterRole matching the documented " +
		"MTV provider role, which includes pods and jobs). Missing: " +
		strings.Join(missing, ", ")
}

// anyRuleGrants reports whether any granted rule authorizes the
// (apiGroup, resource, verb) combination. A wildcard in a granted rule
// matches anything in that dimension.
func anyRuleGrants(granted []authv1.ResourceRule, group, resource, verb string) bool {
	for _, rule := range granted {
		if containsOrWildcard(rule.Verbs, verb) &&
			containsOrWildcard(rule.APIGroups, group) &&
			containsOrWildcard(rule.Resources, resource) {
			return true
		}
	}
	return false
}

// containsOrWildcard reports whether the list contains the value or "*".
func containsOrWildcard(list []string, value string) bool {
	for _, item := range list {
		if item == "*" || item == value {
			return true
		}
	}
	return false
}

// groupLabel renders the core (empty) apiGroup as "core" for readability.
func groupLabel(group string) string {
	if group == "" {
		return "core"
	}
	return group
}
