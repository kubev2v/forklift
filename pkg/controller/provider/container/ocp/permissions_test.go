package ocp

import (
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
)

func TestRequiredRulesIntegrity(t *testing.T) {
	rules := RequiredRules()
	if len(rules) == 0 {
		t.Fatal("no required rules defined")
	}
	seen := map[string]bool{}
	for _, rule := range rules {
		if len(rule.APIGroups) == 0 || len(rule.Resources) == 0 || len(rule.Verbs) == 0 {
			t.Fatalf("rule with empty dimension: %+v", rule)
		}
		for _, group := range rule.APIGroups {
			for _, resource := range rule.Resources {
				key := group + "/" + resource
				if seen[key] {
					t.Fatalf("duplicate required resource: %s", key)
				}
				seen[key] = true
			}
		}
	}
	// The permissions from MTV-7066 must be covered.
	for _, key := range []string{"/pods", "batch/jobs"} {
		if !seen[key] {
			t.Fatalf("required rules missing %s", key)
		}
	}
}

func TestMissingPermissionsNoneGranted(t *testing.T) {
	missing := MissingPermissions(RequiredRules(), nil)
	if len(missing) == 0 {
		t.Fatal("expected all permissions missing with no granted rules")
	}
	found := map[string]bool{}
	for _, m := range missing {
		found[m] = true
	}
	if !found["list core/pods"] {
		t.Fatalf("expected 'list core/pods' to be missing, got %v", missing)
	}
	if !found["list batch/jobs"] {
		t.Fatalf("expected 'list batch/jobs' to be missing, got %v", missing)
	}
}

func TestMissingPermissionsAllGranted(t *testing.T) {
	granted := []authv1.ResourceRule{
		{Verbs: []string{"*"}, APIGroups: []string{"*"}, Resources: []string{"*"}},
	}
	if missing := MissingPermissions(RequiredRules(), granted); len(missing) != 0 {
		t.Fatalf("expected no missing permissions, got %v", missing)
	}
}

// grantedRulesFromPolicy converts ClusterRole-style policy rules into the
// resource-rule shape returned by a SelfSubjectRulesReview.
func grantedRulesFromPolicy(rules []rbacv1.PolicyRule) []authv1.ResourceRule {
	var granted []authv1.ResourceRule
	for _, rule := range rules {
		granted = append(granted, authv1.ResourceRule{
			Verbs:     rule.Verbs,
			APIGroups: rule.APIGroups,
			Resources: rule.Resources,
		})
	}
	return granted
}

func TestMissingPermissionsWithPartialGrant(t *testing.T) {
	// The documented (insufficient) role: everything except pods and jobs.
	granted := grantedRulesFromPolicy([]rbacv1.PolicyRule{
		{
			APIGroups: []string{""},
			Resources: []string{
				"secrets", "namespaces", "configmaps",
				"persistentvolumes", "persistentvolumeclaims",
			},
			Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{"kubevirt.io"},
			Resources: []string{"virtualmachines", "virtualmachines/finalizers"},
			Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
		},
		{
			APIGroups: []string{"storage.k8s.io"},
			Resources: []string{"storageclasses"},
			Verbs:     []string{"get", "list", "watch"},
		},
	})

	missing := MissingPermissions(RequiredRules(), granted)
	for _, m := range missing {
		if m == "list core/pods" || m == "list batch/jobs" {
			continue
		}
		// Other gaps are expected here (the sample grant is partial) but
		// must never produce malformed entries.
		if m == "" {
			t.Fatalf("empty missing entry: %v", missing)
		}
	}
	sawPods, sawJobs := false, false
	for _, m := range missing {
		if m == "list core/pods" {
			sawPods = true
		}
		if m == "list batch/jobs" {
			sawJobs = true
		}
	}
	if !sawPods || !sawJobs {
		t.Fatalf("expected pods and jobs to be reported missing, got %v", missing)
	}
}

func TestAnyRuleGrants(t *testing.T) {
	granted := []authv1.ResourceRule{
		{Verbs: []string{"get", "list"}, APIGroups: []string{""}, Resources: []string{"pods"}},
		{Verbs: []string{"*"}, APIGroups: []string{"batch"}, Resources: []string{"jobs"}},
	}

	cases := []struct {
		group, resource, verb string
		want                  bool
	}{
		{"", "pods", "list", true},
		{"", "pods", "create", false},
		{"", "secrets", "get", false},
		{"batch", "jobs", "delete", true}, // verb wildcard
		{"batch", "jobs", "get", true},    // verb wildcard
		{"apps", "deployments", "get", false},
	}
	for _, c := range cases {
		if got := anyRuleGrants(granted, c.group, c.resource, c.verb); got != c.want {
			t.Errorf("anyRuleGrants(%q, %q, %q) = %v, want %v", c.group, c.resource, c.verb, got, c.want)
		}
	}
}

func TestContainsOrWildcard(t *testing.T) {
	if !containsOrWildcard([]string{"*"}, "anything") {
		t.Fatal("wildcard should match")
	}
	if !containsOrWildcard([]string{"get"}, "get") {
		t.Fatal("exact should match")
	}
	if containsOrWildcard([]string{"get"}, "list") {
		t.Fatal("non-member should not match")
	}
}

func TestFormatMissing(t *testing.T) {
	s := FormatMissing([]string{"list core/pods", "list batch/jobs"})
	for _, want := range []string{"list core/pods", "list batch/jobs"} {
		if !strings.Contains(s, want) {
			t.Fatalf("suggestion %q missing %q", s, want)
		}
	}
}
