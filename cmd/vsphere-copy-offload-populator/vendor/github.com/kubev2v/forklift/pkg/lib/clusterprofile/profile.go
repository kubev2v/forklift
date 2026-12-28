/*
Copyright 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package clusterprofile resolves the effective TLS security profile for
// Forklift components.
//
// On OpenShift the profile is read from the cluster-wide apiserver CR
// (apiservers.config.openshift.io/cluster), honoring minTLSVersion, ciphers
// and — on OCP 5.0 — groups. On vanilla Kubernetes (where the CR does not
// exist) the profile comes from the FORKLIFT_TLS_PROFILE environment
// variable (intermediate, default; modern). Old is never offered outside an
// explicit OpenShift CR choice. Under FIPS mode the group list is filtered
// to FIPS-approved groups (P-curves only) for named and custom profiles
// alike. Failures never fail fast: a warning is logged and the Intermediate
// profile is returned.
package clusterprofile

import (
	"context"
	"crypto/tls"
	"fmt"
	"os"
	"strings"
	"time"

	configv1 "github.com/openshift/api/config/v1"
	"github.com/openshift/library-go/pkg/crypto"

	"github.com/kubev2v/forklift/pkg/lib/logging"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Environment variable consulted on vanilla Kubernetes and appliances.
const ProfileEnvVar = "FORKLIFT_TLS_PROFILE"

// Source of a resolved profile.
type Source string

const (
	// SourceApiserverCR — resolved from apiservers.config.openshift.io/cluster.
	SourceApiserverCR Source = "apiserver-cr"
	// SourceEnv — resolved from the FORKLIFT_TLS_PROFILE environment variable.
	SourceEnv Source = "env:" + ProfileEnvVar
	// SourceDefault — no configuration anywhere; Intermediate default.
	SourceDefault Source = "default:intermediate"
	// SourceFallback — resolution failed or was rejected; Intermediate fallback.
	SourceFallback Source = "fallback:intermediate"
)

// Profile is the resolved, component-agnostic TLS policy.
type Profile struct {
	// Minimum TLS version (e.g. tls.VersionTLS12).
	MinTLSVersion uint16
	// Cipher suites for TLS <= 1.2. Nil means profile default.
	CipherSuites []uint16
	// Key-exchange groups to offer. Nil means no opinion (Go default set).
	// A non-nil slice is a *filter* on the offered groups; Go applies its
	// own order to the surviving groups.
	CurvePreferences []tls.CurveID
	// Where the profile came from.
	Source Source
	// Human-readable detail (CR type, env value, failure reason).
	Detail string
}

// String renders the profile for logging.
func (p *Profile) String() string {
	return fmt.Sprintf(
		"minTLSVersion=%s ciphers=%d groups=%v source=%s (%s)",
		crypto.TLSVersionToNameOrDie(p.MinTLSVersion),
		len(p.CipherSuites),
		p.CurvePreferences,
		p.Source,
		p.Detail)
}

var log = logging.WithName("clusterprofile")

// isFIPSEnabled is a seam for tests.
var isFIPSEnabled = crypto.IsFIPSEnabled

// resolutionTimeout bounds a policy-read when the caller's context has no
// deadline, so a wedged apiserver read cannot block startup forever.
const resolutionTimeout = 30 * time.Second

// withTimeout applies resolutionTimeout when ctx carries no deadline.
func withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, resolutionTimeout)
}

// ResolveWithClient resolves the profile with the given (non-cached)
// client. It never fails: on any error the profile falls back to the
// environment/default (Intermediate floor), with the error logged.
func ResolveWithClient(ctx context.Context, c client.Client) *Profile {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	return Get(ctx, c)
}

// Resolve resolves the profile with a fresh, non-cached client built from
// cfg. It never fails (see ResolveWithClient). Use it from code that runs
// before the manager's cache has started.
func Resolve(ctx context.Context, cfg *rest.Config) *Profile {
	freshClient, err := FreshClient(cfg)
	if err != nil {
		log.Error(err, "failed to build a client to read the apiserver CR; using the environment/default profile")
		return FromEnv()
	}
	return ResolveWithClient(ctx, freshClient)
}

// OrDefault returns p, or the environment/default profile when p is nil.
func OrDefault(p *Profile) *Profile {
	if p != nil {
		return p
	}
	return FromEnv()
}

// ApplianceValue returns the clamped profile value shipped to appliances
// (they have no route to the apiserver CR): "modern" iff the cluster
// profile is TLS 1.3-only, else "intermediate".
func ApplianceValue(p *Profile) string {
	if p != nil && p.MinTLSVersion >= tls.VersionTLS13 {
		return "modern"
	}
	return "intermediate"
}

// FreshClient builds a non-cached client that can read the
// apiserver CR. Use it instead of a manager's (cached) client: profile
// resolution typically happens before the manager cache has started.
//
// The REST config is copied and given a request timeout: the lazy REST
// mapper client.New sets up calls discovery with a background context, so
// the resolution deadline cannot cover the discovery request — a reachable
// but unresponsive apiserver would otherwise block Resolve forever.
func FreshClient(cfg *rest.Config) (client.Client, error) {
	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	bounded := rest.CopyConfig(cfg)
	if bounded.Timeout == 0 {
		bounded.Timeout = resolutionTimeout
	}
	return client.New(bounded, client.Options{Scheme: scheme})
}

// Get resolves the effective TLS profile for an in-cluster component.
// OpenShift: read once (at startup) from the apiserver CR via the given
// client — pass a fresh, non-cached client. Vanilla Kubernetes: resolve
// from the environment. It never fails: on any error a fallback
// Intermediate profile is returned (with the error logged).
func Get(ctx context.Context, c client.Client) *Profile {
	apiserver := &configv1.APIServer{}
	err := c.Get(ctx, client.ObjectKey{Name: "cluster"}, apiserver)
	if err != nil {
		// Vanilla Kubernetes: the API group does not exist.
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			log.Info("apiserver CR not found; assuming vanilla Kubernetes, resolving from environment")
			return FromEnv()
		}
		log.Error(err, "failed to read apiserver CR; falling back to the Intermediate profile")
		return fallback(fmt.Sprintf("apiserver CR unreadable: %v", err))
	}

	spec := apiserver.Spec.TLSSecurityProfile
	if spec == nil {
		log.Info("apiserver CR has no tlsSecurityProfile; assuming Intermediate")
		return fallback("apiserver CR spec.tlsSecurityProfile is absent")
	}

	switch spec.Type {
	case configv1.TLSProfileCustomType:
		if spec.Custom == nil {
			log.Error(nil, "apiserver CR tlsSecurityProfile type=Custom but custom spec is absent; falling back to Intermediate")
			return fallback("Custom profile without custom spec")
		}
		return fromSpec(&spec.Custom.TLSProfileSpec, SourceApiserverCR, "apiservers.config.openshift.io/cluster type=Custom")
	case configv1.TLSProfileOldType, configv1.TLSProfileIntermediateType, configv1.TLSProfileModernType:
		named, found := configv1.TLSProfiles[spec.Type]
		if !found {
			log.Error(nil, "unknown named TLS profile in apiserver CR; falling back to Intermediate", "type", string(spec.Type))
			return fallback(fmt.Sprintf("unknown named profile %q", spec.Type))
		}
		if spec.Type == configv1.TLSProfileOldType {
			log.Info("apiserver CR selects the Old TLS profile; honoring it verbatim (explicit cluster-admin decision)")
		}
		return fromSpec(named, SourceApiserverCR, fmt.Sprintf("apiservers.config.openshift.io/cluster type=%s", spec.Type))
	default:
		log.Error(nil, "unknown tlsSecurityProfile type in apiserver CR; falling back to Intermediate", "type", string(spec.Type))
		return fallback(fmt.Sprintf("unknown tlsSecurityProfile type %q", spec.Type))
	}
}

// FromEnv resolves the profile from the environment. Used on vanilla
// Kubernetes and on appliances (which have no route to the OCP API).
// Never fails fast: invalid values log an error and yield Intermediate.
func FromEnv() *Profile {
	value := strings.ToLower(strings.TrimSpace(os.Getenv(ProfileEnvVar)))
	switch value {
	case "":
		return fromSpec(configv1.TLSProfiles[configv1.TLSProfileIntermediateType], SourceDefault, "no configuration; defaulting to Intermediate")
	case "intermediate":
		return fromSpec(configv1.TLSProfiles[configv1.TLSProfileIntermediateType], SourceEnv, ProfileEnvVar+"=intermediate")
	case "modern":
		return fromSpec(configv1.TLSProfiles[configv1.TLSProfileModernType], SourceEnv, ProfileEnvVar+"=modern")
	case "old":
		// Old is never offered outside an explicit OpenShift CR choice.
		log.Error(nil, "FORKLIFT_TLS_PROFILE=old is not supported; falling back to Intermediate")
		return fallback(ProfileEnvVar + "=old is not supported")
	default:
		log.Error(nil, "unknown FORKLIFT_TLS_PROFILE value; falling back to Intermediate", "value", value)
		return fallback(fmt.Sprintf("unknown %s value %q", ProfileEnvVar, value))
	}
}

// fallback returns the Intermediate profile tagged as a fallback.
func fallback(detail string) *Profile {
	p := fromSpec(configv1.TLSProfiles[configv1.TLSProfileIntermediateType], SourceFallback, detail)
	return p
}

// fromSpec materializes a Profile from an OpenShift TLSProfileSpec.
// Groups are honored (FIPS-filtered, unrecognized dropped with a warning);
// absent groups mean no opinion (nil CurvePreferences).
func fromSpec(spec *configv1.TLSProfileSpec, source Source, detail string) *Profile {
	p := &Profile{Source: source, Detail: detail}

	// Min TLS version.
	minVersion, err := crypto.TLSVersion(string(spec.MinTLSVersion))
	if err != nil {
		log.Error(err, "unknown minTLSVersion; using TLS 1.2", "value", string(spec.MinTLSVersion))
		minVersion = tls.VersionTLS12
	}
	p.MinTLSVersion = minVersion

	// Ciphers (TLS <= 1.2 only; Go ignores these for TLS 1.3).
	ianaCiphers := crypto.OpenSSLToIANACipherSuites(spec.Ciphers)
	if len(spec.Ciphers) > 0 && len(ianaCiphers) == 0 {
		log.Error(nil, "no recognized ciphers in the TLS profile; using the Intermediate profile ciphers")
		ianaCiphers = crypto.OpenSSLToIANACipherSuites(configv1.TLSProfiles[configv1.TLSProfileIntermediateType].Ciphers)
	}
	p.CipherSuites = crypto.CipherSuitesOrDie(ianaCiphers)

	// Groups (binds every TLS version, including 1.3).
	groups := spec.Groups
	if isFIPSEnabled() {
		approved := crypto.FIPSApprovedTLSGroups(groups)
		if len(groups) > 0 && len(approved) != len(groups) {
			log.Info("FIPS mode: dropped non-FIPS-approved TLS groups", "dropped", droppedGroups(groups, approved))
		}
		groups = approved
	}
	if len(groups) == 0 {
		if len(spec.Groups) > 0 {
			// Everything was dropped (FIPS or unrecognized); never offer zero groups.
			log.Error(nil, "no usable TLS groups remain after filtering; falling back to the Intermediate profile groups")
			groups = configv1.TLSProfiles[configv1.TLSProfileIntermediateType].Groups
			if isFIPSEnabled() {
				groups = crypto.FIPSApprovedTLSGroups(groups)
			}
		} else {
			// Absent groups. Outside FIPS: no opinion (Go default group
			// set). Under FIPS: Go may negotiate non-approved hybrids
			// from its defaults, so pin the approved (P-curve) set from
			// the Intermediate profile instead.
			if isFIPSEnabled() {
				curves, _ := crypto.TLSGroupsToCurveIDs(crypto.FIPSApprovedTLSGroups(configv1.TLSProfiles[configv1.TLSProfileIntermediateType].Groups))
				log.Info("FIPS mode with no groups in the TLS profile; pinning the FIPS-approved Intermediate group set")
				p.CurvePreferences = curves
				return p
			}
			p.CurvePreferences = nil
			return p
		}
	}
	curves, unrecognized := crypto.TLSGroupsToCurveIDs(groups)
	if len(unrecognized) > 0 {
		log.Error(nil, "dropping unrecognized TLS groups", "groups", unrecognized)
	}
	if len(curves) == 0 {
		log.Error(nil, "no usable TLS groups after dropping unrecognized ones; falling back to the Intermediate profile groups")
		curves, _ = crypto.TLSGroupsToCurveIDs(configv1.TLSProfiles[configv1.TLSProfileIntermediateType].Groups)
	}
	p.CurvePreferences = curves
	return p
}

// droppedGroups returns the groups present in all but absent from approved.
func droppedGroups(all, approved []configv1.TLSGroup) []configv1.TLSGroup {
	kept := make(map[configv1.TLSGroup]bool, len(approved))
	for _, g := range approved {
		kept[g] = true
	}
	dropped := []configv1.TLSGroup{}
	for _, g := range all {
		if !kept[g] {
			dropped = append(dropped, g)
		}
	}
	return dropped
}
