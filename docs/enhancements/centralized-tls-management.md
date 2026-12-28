---
title: centralized-tls-management
authors:
  - "@yaacov"
reviewers:
  - TBD
approvers:
  - TBD
creation-date: 2026-12-23
last-updated: 2026-12-23
status: implemented
see-also:
  - "/enhancements/vsphere-copy-offload-populator.md"
---

# Centralized TLS management

## Release Signoff Checklist

- [x] Enhancement is `implementable`
- [x] Design details are appropriately documented from clear requirements
- [x] Test plan is defined
- [x] User-facing documentation is created

## Summary

Forklift serves HTTPS from a single TLS policy source and a single
certificate-acquisition path. On OpenShift the policy is the cluster-wide
apiserver CR (`apiservers.config.openshift.io/cluster`,
`spec.tlsSecurityProfile`), including the OCP 5.0 `groups` field. On vanilla
Kubernetes and on copy appliances the policy comes from the
`FORKLIFT_TLS_PROFILE` environment variable (`intermediate` by default,
`modern` as an opt-in; there is no profile below Intermediate). Every
Forklift-owned HTTPS server builds its `*tls.Config` through one package
(`pkg/lib/tlsconfig`) driven by one resolver (`pkg/lib/clusterprofile`),
serves from the shared serving-cert convention with hot-reload, and the
controller metrics endpoint becomes HTTPS on `:8445`.

This is a deliberate hardening with breaking changes — see
[Upgrade / Downgrade Strategy](#upgrade--downgrade-strategy) and
[docs/tls.md](../tls.md) for the user-facing reference.

Related Jira: VIRTSTRAT-1001 (the requirement), MTV-7939 (RFE) / MTV-7941
(this story), VIRTSTRAT-584 / MTV-4484 (secure-migration umbrella),
OCPSTRAT-3842 (OCP 5 golang-native FIPS crypto), NE-2334 (the OCP 5.0
`groups` field).

## Motivation

Forklift served HTTPS in ≥6 ad-hoc ways: no `tls.Config` at all (stdlib
`ListenAndServeTLS`, Gin `RunTLS`), hardcoded `tls.VersionTLS12` (NBD
announce, vsphere-copy-offload-populator), self-signed runtime certs
(populator metrics), hand-rolled mTLS (NBD announce), and nginx defaults (UI
plugin). None read the apiserver CR's `spec.tlsSecurityProfile`, so a cluster
admin who configured it — including a strictly configured OCP 5.0 cluster
with a `groups` restriction — had no effect anywhere inside MTV. MTV became
the weak link in an otherwise hardened cluster.

### Goals

* **One TLS policy source of truth** for every Forklift HTTPS server:
  OCP — the apiserver CR `spec.tlsSecurityProfile` (`Old` / `Intermediate` /
  `Modern`, or `Custom` with `minTLSVersion` + `cipherSuites` + `groups`);
  vanilla Kubernetes — the same named profiles with an Intermediate floor
  and a `modern` opt-in; `Old` is never offered outside an explicit CR choice.
* **Honor the OCP 5.0 `groups` field** as a filter on offered key-exchange
  groups, including FIPS filtering.
* **One shared library** (`pkg/lib/tlsconfig`) used by every Forklift HTTPS
  server: builds the `*tls.Config`, loads certs with hot-reload, constructs
  the `http.Server` with hardened timeouts.
* **Uniform certificate acquisition**: explicit env/flag override → shared
  `/var/run/secrets/serving-cert/{tls.crt,tls.key}` convention → startup
  error (never a silent self-signed fallback in production).
* **Vanilla Kubernetes parity**: same engine, same floor, cert-manager stays
  the issuer.

### Non-Goals

* Certificate **issuance** does not change: OCP keeps service-ca, vanilla
  Kubernetes keeps cert-manager.
* Router/edge-termination certs (OCP router owns those).
* **OPA (validation)** — no code changes; its TLS floor follows the pinned
  OPA release. Accepted, documented gap.
* Plain-HTTP in-pod servers (virt-v2v, deep-inspection, provider-sidecar
  servers, virt-v2v-monitor) — cluster-internal/localhost only; unchanged.
* NGINX config generators (UI plugin, CLI download).
* An MTV-side TLS CRD for vanilla Kubernetes (v1 is env-only).

## Proposal

### Implementation Details

**Policy engine — `pkg/lib/clusterprofile`.** Resolves the effective
profile once at startup with a fresh, non-cached client (the manager's cache
is unusable before start). On OCP the profile comes from the apiserver CR
(typed `config/v1` client, named profiles resolved via the vendored
`configv1.TLSProfiles` map — no duplicated profile definitions). `Custom`
reads `minTLSVersion`/`ciphers`/`groups` directly. On vanilla Kubernetes and
on appliances it comes from `FORKLIFT_TLS_PROFILE` (`intermediate` default,
`modern` opt-in; `old`/unknown values are rejected to Intermediate with an
error log). Absent `groups` means *no opinion* (Go defaults, which include
post-quantum hybrids on Go ≥ 1.24). Under FIPS mode the group list is
filtered to the library-go `FIPSApprovedTLSGroups` allowlist (P-curves only;
X25519 and the ML-KEM hybrids are dropped — deliberately stricter than
Go-native FIPS). A custom profile that omits `groups` under FIPS pins the
approved P-curve set rather than Go defaults. Resolution never fails fast:
an unreadable CR logs a warning and yields Intermediate.

**Serving engine — `pkg/lib/tlsconfig`.** `Server()` builds the
`*tls.Config` from the profile (`MinVersion`, `CipherSuites` for TLS ≤ 1.2
only, `CurvePreferences` for all TLS versions), validates the cert at
startup (parse, validity window, key match), and hot-reloads rotated certs
via `GetCertificate` with an mtime-cached loader (service-ca rotation needs
no pod restart). `NewServer()` bakes in timeouts (`ReadHeaderTimeout` 10s,
reads/writes 60s, idle 120s). Cert resolution order is identical everywhere:
explicit env/flag → serving-cert convention → startup error
(`FORKLIFT_DEV_SELF_SIGNED=true` enables a loudly-logged throwaway
self-signed cert for dev/e2e only).

**Per component:** forklift-api webhooks (:8443) and services (:8444),
inventory (:8443, in the `ROLE=inventory` container), OVA proxy (:8443), and
the controller-runtime manager metrics (:8445, controller container only)
are served through `tlsconfig`. NBD announce (copy appliances) serves mTLS
with the profile clamped in-cluster to `modern` iff the cluster profile is
TLS 1.3-only else `intermediate`, shipped to the appliance in
`/etc/pki/nbd/current/orchestrator.env` as `FORKLIFT_TLS_PROFILE` — the
appliance has no route to the OCP API. Populator `/metrics` endpoints are
HTTPS on PodIP `:8443` with a throwaway self-signed certificate, scraped
by the volume-populator machinery with `InsecureSkipVerify` (progress and
completion metrics). OPA is unchanged.

**Metrics endpoint.** The plain-HTTP `:2112` endpoint (present in both
controller and inventory containers) is removed. The controller container
serves HTTPS on `:8445` via the controller-runtime metrics server with the
cluster profile and the serving-cert convention; the inventory container
serves no metrics endpoint. On OpenShift the operator renders a
ServiceMonitor targeting the `metrics` port with `scheme: https`, pinning
`serverName` to the metrics Service FQDN and trusting the service-ca bundle
injected into an annotated ConfigMap.

### Security, Risks, and Mitigations

* **forklift-api fails fast** on a missing/invalid serving certificate
  (crashloop with clear logs) instead of silently not serving webhooks.
  Accepted: deliberate fail-fast over silent no-webhooks.
* **Groups are a filter, not an ordering.** Go applies its own group order;
  a strictly `groups: [secp256r1]` cluster *removes* Go defaults, including
  post-quantum hybrids. A hard floor by design — like `minTLSVersion` —
  documented for VIPs using X25519-only clients.
* **FIPS divergence.** library-go's allowlist is stricter than Go-native
  FIPS; Forklift follows library-go and logs on divergence.
* **`groups` false confidence.** It constrains key-exchange groups only —
  not TLS ≤ 1.2 bulk ciphers (the cipher list's job), and not OCP 4.x
  (field absent / feature-gated `TLSGroupPreferences`).
* **Metrics consumers:** the HTTPS move breaks scrapers unless the
  ServiceMonitor/CA ship in the same release — the manifests, RBAC, and
  docs land together with the code.
* **RBAC:** only `get`/`list`/`watch` on `apiservers.config.openshift.io`
  for forklift-controller and forklift-api. No other privilege changes.

## Design Details

### Test Plan

* Unit tests for the resolver (named/custom profiles, absent/present/FIPS
  `groups` filtering, unrecognized names, env fallbacks) —
  `pkg/lib/clusterprofile/profile_test.go` — and for the serving engine
  (startup validation, hot-reload, dev-self-signed gating, mTLS) —
  `pkg/lib/tlsconfig/tlsconfig_test.go`.
* Copy-appliance activation tests drive a real SSH server standing in for
  the appliance: profile changes re-trigger (re)configuration via the
  byte-wise `orchestrator.env` comparison, `-tls-profile` propagation is
  asserted for `modern`, and an appliance whose `nbd-orchestrator` predates
  the flag fails with a clear error without attempting reconfiguration.
* Manual/e2e verification: `apiserver` CR set to `Modern` → endpoints serve
  TLS 1.3; CR `groups: [secp256r1]` (feature-gated) →
  `openssl s_client -groups X25519` fails, `-groups secp256r1` succeeds, on
  forklift-api/inventory/metrics; vanilla Kubernetes `curl -v` with unset
  and `modern` `FORKLIFT_TLS_PROFILE`; serving-cert re-mint → no pod
  restart.

### Upgrade / Downgrade Strategy

This is a hardening with **breaking changes** — read before upgrading.

* **Metrics are HTTPS on `:8445`** (controller-runtime metrics server),
  serving-cert mounted, profile-derived TLS config. The plain-HTTP `:2112`
  endpoint is removed from both controller and inventory containers, and the
  `METRICS_PORT` environment variable is retired.
* **The metrics Service and ServiceMonitor target port `8445` with
  `scheme: https`**, trusting the serving certificate via `tlsConfig.ca`.
  Plan a Prometheus maintenance window: existing scrape targets change. The
  ServiceMonitor is rendered on OpenShift only; on vanilla Kubernetes,
  configure scraping yourself.
* **Vanilla Kubernetes TLS floor is Intermediate** (TLS 1.2+, AEAD suites).
  There is no profile below Intermediate — insecure Kubernetes is not
  supported. `FORKLIFT_TLS_PROFILE=modern` opts into TLS 1.3-only.
* **forklift-api fails fast** on an invalid/missing serving certificate
  (crashloop with clear logs) instead of silently not serving webhooks.
* **The metrics certificate is required**: provisioned automatically
  (cert-manager `Certificate` on vanilla Kubernetes; the service-ca
  serving cert for the metrics Service on OpenShift). The controller does
  not start while the metrics endpoint cannot serve a valid certificate
  (dev exception: `FORKLIFT_DEV_SELF_SIGNED=true`).
* **OpenShift clusters now govern Forklift's TLS**: the apiserver CR
  `spec.tlsSecurityProfile` is honored (Old/Intermediate/Modern, Custom
  `minTLSVersion`/`ciphers`/`groups`), including the OCP 5.0 `groups` field
  (NE-2334, `TLSGroupPreferences` feature gate). `groups` acts as a filter
  on offered key-exchange groups; unrecognized names are dropped with a
  warning; an absent `groups` field means no opinion (Go defaults). Under
  FIPS, `groups` are filtered to the P-curves.
* **Certificate rotation without pod restarts**: serving certificates are
  hot-reloaded from disk (`GetCertificate`, mtime-cached; the metrics
  server uses certwatcher).
* **Appliance TLS profile propagation**: the controller ships a clamped
  value in `orchestrator.env`; a profile change re-triggers appliance
  (re)configuration. Copy appliances from before this change cannot enforce
  the profile — they fail activation with a clear error; recreate the
  appliance template from the current release.
* **Downgrade:** reverting to a release without this change restores
  `:2112` plain HTTP and the previous (ungoverned) TLS behavior. Serving-cert
  mounts and the `:8445` port are inert on downgrade; the added RBAC rules
  remain but are unused. No data migration is involved.

## Implementation History

* 2026-12 — clusterprofile + tlsconfig libraries, metrics HTTPS move,
  appliance propagation, docs (`docs/tls.md`, `docs/metrics.md`, HACKING),
  MTV-7941.

## Drawbacks

* forklift-api now crashloops instead of serving with no webhooks when the
  serving certificate is broken. Deliberate: availability of the migration
  tool must not mask a broken TLS configuration, and silent no-webhooks is
  worse than a loud failure.
* Serving TLS on `:8445` breaks any out-of-tree scrapers that were pointed
  at `:2112`.
* Vanilla Kubernetes loses Go-library TLS defaults in favor of an
  Intermediate floor — a stricter posture that may reject clients stuck at
  pre-1.2 or non-AEAD suites. Intended.

## Alternatives

* **Keep hardcoded per-component TLS** — rejected: unauditable,
  unenforceable.
* **A Forklift-owned TLS CRD** — rejected: duplicate control surface; the
  apiserver CR (OCP) and one env var (vanilla/appliance) suffice and are
  standard.
* **Read the CR via dynamic/unstructured client** — rejected: untyped,
  brittle across releases; the typed `config/v1` client is vendored anyway.
* **Fail-fast when the CR is unreadable** — rejected: availability of the
  migration tool must not depend on the policy read; fallback to
  Intermediate with a warning.
* **Watch-and-swap the profile without pod restart in v1** — deferred;
  startup-read + cert hot-reload covers service-ca rotation and the rare
  profile change.
* **Enforce CR ordering of `groups`** — rejected: Go deliberately uses
  internal order; emulating it adds complexity with no security benefit (the
  filter is the security-relevant semantic).
* **OPA wiring** — rejected for v1: its TLS floor follows the pinned OPA
  release; accepted and documented gap.

## Known gaps (accepted, documented)

* **OPA (validation) does not honor the cluster profile.** See
  `docs/tls.md`.
* **Populator metrics** are HTTPS on PodIP `:8443` with a throwaway
  self-signed certificate, scraped only by the volume-populator machinery
  (`InsecureSkipVerify`); nothing else scrapes them.
* **`/tls-certificate` and fetch-then-pin dials** defer verification until
  the certificate is authenticated by fingerprint/pinning.
* **Client dials** through `pkg/lib/util`, the Nutanix Prism client, the
  NBD announce client, and nutanix-http-populator use `FORKLIFT_TLS_PROFILE`
  (Intermediate floor); per-provider clients (oVirt/OpenStack/AAP/storage,
  thumbprint-pinned vSphere) remain provider-scoped by design.
* **OCP 4.x has no `groups` field**; clusters without the
  `TLSGroupPreferences` gate are unaffected.
* **Copy appliances predating `-tls-profile`** fail activation with a clear
  error; recreate the appliance template.
* **FIPS with no `groups` in a custom `tlsSecurityProfile`** pins the
  approved P-curve set instead of Go defaults.
* **virt-v2v-monitor** serves `/metrics` over plain HTTP on `:2112`;
  unchanged, nothing scrapes it.
