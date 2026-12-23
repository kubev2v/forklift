# TLS in Forklift

> Design rationale: [enhancements/centralized-tls-management.md](enhancements/centralized-tls-management.md).

Forklift serves HTTPS in several places. Since MTV-7941 every Forklift-owned
HTTPS server builds its TLS configuration through one code path —
`pkg/lib/tlsconfig` — driven by one policy source — `pkg/lib/clusterprofile` —
and one certificate acquisition order. This page is the reference; the
implementations are the source of truth.

## Policy sources

| Environment | Source of the TLS profile |
|---|---|
| OpenShift | The cluster-wide apiserver CR `apiservers.config.openshift.io/cluster`, `spec.tlsSecurityProfile` (read once at startup via a fresh, non-cached client) |
| Vanilla Kubernetes | `FORKLIFT_TLS_PROFILE` environment variable: `intermediate` (default) or `modern`. `old` is rejected; unknown values log an error and fall back to `intermediate` |
| Copy appliances (NBD announce) | `FORKLIFT_TLS_PROFILE` delivered in `/etc/pki/nbd/current/orchestrator.env`, resolved in-cluster from the apiserver CR (see [Appliances](#appliances)) |

Resolution **never fails fast**: if the CR is unreadable (RBAC, network,
vanilla cluster), the component logs a warning and falls back to the
**Intermediate** profile.

### OpenShift profiles

| CR `type` | Effect |
|---|---|
| `Old` | Honored verbatim (explicit cluster-admin decision; logged loudly) |
| `Intermediate` | TLS 1.2+, AEAD cipher suites (default) |
| `Modern` | TLS 1.3-only |
| `Custom` | `minTLSVersion` + `ciphers` (OpenSSL names) + `groups` honored as configured |

On **OCP 5.0** the profile may include a `groups` list (NE-2334,
feature-gated `TLSGroupPreferences`) constraining the key-exchange groups —
this is the only knob that binds TLS 1.3. Forklift honors it as a *filter* on
the offered groups (Go picks the order), for named and custom profiles alike.
The named Old/Intermediate/Modern profiles carry
`X25519MLKEM768, X25519, secp256r1, secp384r1`; a hand-written CR spec without
`groups` means **no opinion** (`CurvePreferences` stays nil — Go's default set,
which includes post-quantum hybrids on Go ≥ 1.24) — except under FIPS mode,
where the approved P-curve set is pinned instead (see below). `4.x` clusters
have no `groups` field and are unaffected.

Under **FIPS mode** (`fips140=on`) the group list is filtered to the
FIPS-approved P-curves (`secp256r1`, `secp384r1`, `secp521r1`) before it reaches
`tls.Config` — for **named and custom profiles**. The ML-KEM hybrids and
X25519 are dropped (library-go's allowlist is deliberately stricter than
Go-native FIPS; logged when filtering happens). If filtering would leave zero
groups, the Intermediate profile groups are used instead. An empty `groups`
list in the CR never results in offering zero groups. If a custom spec
**omits** `groups` entirely, FIPS mode pins the approved Intermediate
P-curve set rather than Go defaults (which can negotiate non-approved
hybrids).

`ciphers` map through OpenSSL→IANA translation; unrecognized cipher names or
groups are dropped with a warning. TLS ≤ 1.2 ciphers are the only
configurable ones — Go ignores `CipherSuites` for TLS 1.3 (its suites are not
configurable).

**Unsupported:** Insecure Kubernetes. There is no profile below Intermediate
on vanilla Kubernetes.

## Certificate acquisition (serving)

Resolved in this order, identical everywhere:

1. Explicit env/flag paths (`API_TLS_CERTIFICATE`/`API_TLS_KEY`,
   `SERVICES_TLS_CERTIFICATE`/`SERVICES_TLS_KEY` on forklift-api; the
   forklift-api *services* server keeps env override because the webhook and
   services certificates are distinct secrets that cannot share the
   convention directory; the inventory keeps mount-path override).
2. The serving-cert convention: `/var/run/secrets/serving-cert/{tls.crt,tls.key}`.
3. Otherwise: the component fails to start (crashloop with clear logs — never
   silently self-signed availability), unless `FORKLIFT_DEV_SELF_SIGNED=true`
   is set (dev/e2e only; logged loudly; the fallback is a throwaway
   self-signed certificate).

Issuance is unchanged: OCP keeps the **service-ca** operator (Service
annotation `service.beta.openshift.io/serving-cert-secret-name` + webhook CA
injection via `inject-cabundle`); vanilla Kubernetes keeps **cert-manager**
(`Certificate` resources minting the same serving-cert secrets — including the
metrics serving-cert).

Certificates are **hot-reloaded**: servers use `GetCertificate` with an
mtime-cached loader, so service-ca/cert-manager rotation needs no pod restart.
(The controller-runtime metrics server additionally ships its own cert
watcher.)

## Component map

| Component | Port | TLS | Policy | Cert |
|---|---|---|---|---|
| forklift-api — webhooks | 8443 | HTTPS | CR/env profile | serving-cert (forklift-api-serving-cert), convention mount |
| forklift-api — services (`/tls-certificate`) | 8444 | HTTPS | CR/env profile | serving-cert (forklift-services-serving-cert), env override |
| inventory (forklift-controller `ROLE=inventory`) | 8443 | HTTPS | CR/env profile | serving-cert (forklift-inventory-serving-cert), convention mount |
| forklift-controller manager metrics | **8445** | HTTPS | CR/env profile | serving-cert (forklift-metrics-serving-cert), convention mount |
| OVA proxy | 8443 | HTTPS | CR/env profile | serving-cert (forklift-ova-proxy-serving-cert), convention mount |
| OPA validation | 8181 | HTTPS | **not governed** — see [Exceptions](#exceptions) | serving-cert (forklift-validation-serving-cert) |
| NBD announce (copy appliance) | 8443 | mTLS | appliance env (`orchestrator.env`) | private CA minted in-cluster, `/etc/pki/nbd` |
| populator `/metrics` (ovirt/openstack/nutanix-nfs/nutanix-http/vsphere-copy-offload) | 8443 | HTTPS (throwaway self-signed, **PodIP-reachable**) | — | ephemeral self-signed (scraped by the volume-populator machinery with `InsecureSkipVerify`) |
| pprof | 6060 | plain HTTP, localhost only | — | — |
| virt-v2v / deep-inspection / ova-provider-server / hyperv-provider-server / MCP server | 8080/8081 | plain HTTP, in-pod only | — | — |
| UI plugin / CLI download | 9443 | HTTPS (nginx) | nginx defaults | serving-cert |

The metrics endpoint serves only in the **controller** container; the
**inventory** container serves no metrics endpoint (previously both exposed a
plain-HTTP endpoint on `:2112`, silently racing each other — fixed). The
On OpenShift the `ServiceMonitor` selects the `metrics` port (8445) with
`scheme: https` and trusts the serving certificate via `tlsConfig.ca`: the
service-ca bundle injected into an annotated ConfigMap
(`service.beta.openshift.io/inject-cabundle=true`), since serving-cert
secrets carry no CA there. The ServiceMonitor is rendered on OpenShift only;
on vanilla Kubernetes configure scraping yourself (the cert-manager
serving-cert secret carries a `ca.crt`). The `METRICS_PORT` environment
variable is retired.

## Appliances

Copy appliances run in the *source* environment with **no route to the OCP
API**. The in-cluster controller resolves the effective profile once at
startup and ships a clamped value — `modern` iff the cluster profile is
TLS 1.3-only, else `intermediate` — to the appliance over SSH in
`/etc/pki/nbd/current/orchestrator.env` as `FORKLIFT_TLS_PROFILE` (the same
channel that ships the private CA). The appliance maps it with the same
`FromEnv()` code path; its announce endpoint serves with that profile over
the cluster-pinned private CA with mutual TLS. A profile change re-triggers
appliance re-activation because `orchestrator.env` is compared byte-wise
during configuration checks (`nbd-orchestrator -check-config`, compared
including the new variable). Existing appliances keep the old profile until
their next (re)configuration — by design.

## Exceptions

- **OPA (validation) does not honor the profile.** Its TLS floor follows the
  pinned OPA release; serving cert/key are wired by the operator. This is an
  accepted, documented gap. Any profile below OPA's floor applies only on
  vanilla Kubernetes as usual (the profile is not propagated into OPA at all).
- **`/tls-certificate` and other fetch-then-pin dials** (`pkg/lib/util`
  `GetTlsCertificate`) deliberately perform an *unverified* fetch — the
  certificate is authenticated afterwards, either by comparing its SHA-1
  fingerprint against the provider's thumbprint (vSphere connect) or by a
  subsequent CA-validated dial (`VerifyTlsCertificate`). This is the only
  place outside the OPA gap where verification is deferred.
- **Plain-HTTP in-pod servers** (virt-v2v status server, deep-inspection,
  provider-sidecar servers, MCP server) are cluster-internal/localhost only;
  they are not exposed via Routes/Ingresses.
- **virt-v2v-monitor** (`cmd/virt-v2v-monitor`) serves its `/metrics` over
  plain HTTP on `:2112` and was left unchanged: nothing scrapes it and it runs
  inside the virt-v2v pod. It is the one remaining `:2112` endpoint.
- **Populator metrics** are HTTPS on `PodIP:8443` with a throwaway self-signed
  certificate. They exist so the volume-populator machinery can scrape
  `https://<PodIP>:8443/metrics` with `InsecureSkipVerify` to drive CR
  progress/completion metrics — removing or closing that listener breaks
  populator progress reporting. Nothing else scrapes them. The controller
  metrics endpoint (`:8445` HTTPS) is the endpoint Prometheus scrapes.
- **Client dials** made through `pkg/lib/util`, the Nutanix Prism client
  (`pkg/lib/client/nutanix`), the NBD announce client, and the
  nutanix-http-populator use the profile from `FORKLIFT_TLS_PROFILE`
  (Intermediate floor) unless the caller supplies one; the forklift-api
  services server passes the resolved profile. The in-pod migrator pods
  resolve this from the environment default — the OCP CR is not propagated
  into them.
- **Per-provider client TLS remains provider-scoped by design** and does not
  consume the profile: the oVirt/OpenStack/AAP/storage-resolver clients honor
  each provider's `insecureSkipVerify` opt-in and/or CA material from the
  provider secret, the validation policy client talks to the in-pod OPA
  instance, and vSphere dials authenticate by thumbprint pinning. These are
  not serving configs and were not folded into `tlsconfig`; TLS 1.2 is the
  floor where a minimum version is set explicitly.

## FIPS

Under a FIPS-140 runtime the profile's group list is filtered to the
P-curves *before* serving (and for client dials). Cipher suites are unaffected
(Go handles FIPS-compatible suites natively; TLS 1.3 suites are not
configurable). Note the deliberate strictness of the allowlist: X25519 and the
ML-KEM hybrids are dropped even though Go-native FIPS would negotiate them —
matching library-go (`pkg/crypto.FIPSApprovedTLSGroups`). The named profiles
therefore serve P-256/P-384 only under FIPS.
