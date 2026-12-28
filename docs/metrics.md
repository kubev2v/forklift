# Forklift Metrics

This document covers the architecture behind metric collection, labeling
conventions, and how to add new metrics as a developer. For the complete list
of every metric (types, labels, descriptions, and example PromQL queries) see
the [Metrics Reference](./metrics-reference.md).

## Architecture overview

The forklift-controller exposes all `mtv_*` metrics on a single HTTPS
endpoint that is scraped by the in-cluster Prometheus stack.

```
┌─────────────────────────────────────────────────────┐
│  forklift-controller                                │
│                                                     │
│  RecordMigrationMetrics ──┐                         │
│  RecordPlanMetrics ───────┤  promauto (default reg) │
│                           ▼                         │
│           controller-runtime metrics server          │
│           HTTPS :8445/metrics                        │
│                 │                                   │
│                 ▼                                   │
│  Service(metrics 8445) ◄── ServiceMonitor ◄── Prometheus
└─────────────────────────────────────────────────────┘
```

### Metrics endpoint

Metrics are registered with `promauto` into the **controller-runtime
registry** (`metrics.Registry` from `sigs.k8s.io/controller-runtime/pkg/metrics`)
in [pkg/monitoring/metrics/forklift-controller/metrics.go](../pkg/monitoring/metrics/forklift-controller/metrics.go)
— the registry the controller-runtime manager metrics server serves.
They are served by the controller-runtime manager's metrics server:
**HTTPS on `:8445/metrics`** (controller container only; the inventory
container serves no metrics endpoint). The TLS configuration honors the
cluster TLS profile (the apiserver CR on OpenShift, `FORKLIFT_TLS_PROFILE`
on vanilla Kubernetes) and the certificate is mounted from the serving-cert
convention (`/var/run/secrets/serving-cert`) with hot-reload. `pprof` stays
on `localhost:6060` (plain HTTP, localhost only).

The OpenShift Prometheus stack discovers this endpoint through the
`ServiceMonitor` resource rendered from
[operator/roles/forkliftcontroller/templates/monitor/servicemonitor-metrics.yml.j2](../operator/roles/forkliftcontroller/templates/monitor/servicemonitor-metrics.yml.j2),
which selects the `metrics` port (8445) with `scheme: https` and trusts the
serving certificate via `tlsConfig.ca` (the service-ca bundle ConfigMap on
OCP). The ServiceMonitor is rendered on OpenShift only — on vanilla
Kubernetes there is no ServiceMonitor, so wire your own scrape config, e.g. a
ServiceMonitor pointing at the `metrics` port with the serving-cert secret's
`ca.crt` (cert-manager issuer) as the CA.
The plain-HTTP `:2112` endpoint and the `METRICS_PORT` environment variable
were removed.

Populator endpoints (`ovirt-populator`, `openstack-populator`,
`nutanix-nfs-populator`, `nutanix-http-populator`,
`vsphere-copy-offload-populator`) serve `/metrics` over **HTTPS on PodIP
`:8443`** with a throwaway self-signed certificate — the volume-populator
machinery scrapes them with `InsecureSkipVerify` to drive CR
progress/completion metrics. Nothing else scrapes them.

Two background goroutines drive the controller metrics:

- **`RecordMigrationMetrics`** -- started by the Migration controller
  (`pkg/controller/migration/controller.go`). Polls every 10 seconds, lists all
  `Migration` objects, and increments counters for terminal states (Succeeded,
  Failed, Canceled). Also counts individual VM terminal states within each
  migration. Uses in-memory maps keyed by migration UID (and migration
  UID + VM ID for per-VM counts) to guarantee each entry is counted exactly
  once.

- **`RecordPlanMetrics`** -- started by the Plan controller
  (`pkg/controller/plan/controller.go`). Polls every 10 seconds, lists all
  `Plan` objects, and recalculates gauge values from scratch. Also counts
  Planned VMs from each plan's `spec.vms` list. Stale label combinations
  (plans that no longer exist or changed state) are reset to zero or deleted.

---

## Metric catalog

See the [Metrics Reference](./metrics-reference.md) for the complete catalog of
every metric, including type, labels, description, and example queries.

At a glance:

| Area | Key metrics | Source |
|---|---|---|
| Migrations | `mtv_migrations_status_total`, `mtv_workload_migrations_status_total`, `mtv_migrated_vms_total`, `mtv_migration_duration_seconds`, `mtv_migrations_duration_seconds`, `mtv_migration_data_transferred_bytes` | `pkg/monitoring/metrics/forklift-controller/` |
| Plans | `mtv_plans_status`, `mtv_plan_alert_status`, `mtv_planned_vms_total` | `pkg/monitoring/metrics/forklift-controller/` |

---

## Labeling conventions

### Prometheus / OpenShift conventions

Forklift follows standard Prometheus naming conventions adopted by the
OpenShift ecosystem:

| Convention | Example |
|---|---|
| Project prefix | `mtv_` for controller-level metrics |
| Counter suffix | `_total` (e.g. `mtv_migrations_status_total`) |
| Duration unit suffix | `_seconds` (e.g. `mtv_migration_duration_seconds`) |
| Size unit suffix | `_bytes` (e.g. `mtv_migration_data_transferred_bytes`) |
| Histogram buckets | named `_bucket`, `_sum`, `_count` (auto-generated) |
| Snake_case labels | `storage_vendor`, `clone_method`, `owner_uid` |

### Forklift-specific label values

These labels are shared across most controller metrics and have a fixed set of
allowed values:

| Label | Values | Meaning |
|---|---|---|
| `status` | `Succeeded`, `Failed`, `Canceled`, `Executing`, `Running`, `Pending`, `Blocked`, `Deleted` | Lifecycle state of a plan, migration, or VM. Counters use the terminal states (`Succeeded`, `Failed`, `Canceled`); gauges may use the full set. Not every metric exposes every value -- check the per-metric docs in the [Metrics Reference](./metrics-reference.md). |
| `provider` | `openshift`, `vsphere`, `ovirt`, `openstack`, `ova`, `ec2`, `hyperv` | The source virtualization platform the VMs are being migrated from. The value comes from `sourceProvider.Type().String()` and matches the `ProviderType` constants defined in `pkg/apis/forklift/v1beta1/provider.go`. |
| `mode` | `Cold`, `Warm`, `Live` | The migration strategy. **Cold** shuts down the source VM and copies disks in a single pass. **Warm** performs incremental snapshot-based replication while the source VM stays running, then does a final cutover. **Live** performs a live migration without shutting down the source VM. |
| `target` | `Local`, `Remote` | Where the VMs are being migrated to. **Local** means the destination is the same OpenShift cluster that runs the forklift-controller (the destination provider has no URL configured). **Remote** means the destination is a different OpenShift cluster reached via an explicit URL. |
| `plan` | UID string | The Kubernetes UID of the `Plan` resource that owns the migration. Used to correlate migration-level metrics back to a specific plan, especially when multiple plans target the same provider/mode/target combination. |
| `plan_name` | string | The human-readable `.metadata.name` of the plan. Present only on `mtv_plan_alert_status` to make alerting rules easier to read without requiring a UID-to-name lookup. |
| `phase` | string | The pipeline phase the plan is in or where it failed. For succeeded plans this is `Completed`; for executing plans it is `Executing`; for failed plans it is a comma-separated list of the error phases reported by each failed VM. Present only on `mtv_plan_alert_status`. |

### Deduplication strategy

- **Migration counters** (`mtv_migrations_status_total`,
  `mtv_workload_migrations_status_total`): use three in-memory maps
  (`processedSucceededMigrations`, `processedFailedMigrations`,
  `processedCanceledMigrations`) keyed by migration UID. Each migration is
  counted exactly once per terminal state.

- **Planned VM counter** (`mtv_planned_vms_total`): `processedPlannedVMs`
  keyed by `planUID/vmID`. Each VM in a plan spec is counted exactly once per
  plan, regardless of how many times the plan is executed.

- **Migrated VM counter** (`mtv_migrated_vms_total`): `processedVMStatuses`
  keyed by `migrationUID/vmID/status`. Each VM is counted once per terminal
  state per migration attempt. Re-running a plan creates a new Migration CR
  with a new UID, so the same VM will be counted again in the new attempt.

- **Plan gauges** (`mtv_plans_status`, `mtv_plan_alert_status`): recalculated
  from scratch every 10-second cycle. Label combinations that existed in the
  previous cycle but are absent in the current one are explicitly set to zero
  (for `mtv_plans_status`) or deleted (for `mtv_plan_alert_status`).

---

## Developer guide

### Where to define new metrics

All controller-level Prometheus metrics are defined as package-level `var`
blocks in
[pkg/monitoring/metrics/forklift-controller/metrics.go](../pkg/monitoring/metrics/forklift-controller/metrics.go)
using the package-level `registerer` (`promauto.With(metrics.Registry)`),
which registers into the controller-runtime registry served on `:8445`.
No manual `Register()` call is needed. Do not use bare `promauto.New*` —
those target the default registry, which nothing scrapes.

### Where to record new metrics

Recording logic lives in the `*_metrics.go` files in the same package:

- [migration_metrics.go](../pkg/monitoring/metrics/forklift-controller/migration_metrics.go) -- migration lifecycle metrics
- [plan_metrics.go](../pkg/monitoring/metrics/forklift-controller/plan_metrics.go) -- plan status metrics

Both follow the same pattern: a goroutine that polls every 10 seconds, lists
the relevant CRs, and updates metrics.

### Adding a new controller metric

1. **Define** the metric in `metrics.go`:

   ```go
   myNewGauge = promauto.NewGaugeVec(prometheus.GaugeOpts{
       Name: "mtv_my_new_metric",
       Help: "Description of what this metric measures",
   },
       []string{"label_a", "label_b"},
   )
   ```

2. **Record** it in the appropriate `*_metrics.go` file inside the polling
   loop:

   ```go
   myNewGauge.With(prometheus.Labels{"label_a": valA, "label_b": valB}).Set(value)
   ```

3. **Document** the metric in the
   [Metrics Reference](./metrics-reference.md).

### Key source files

| File | Purpose |
|---|---|
| `pkg/monitoring/metrics/forklift-controller/metrics.go` | Metric definitions |
| `pkg/monitoring/metrics/forklift-controller/migration_metrics.go` | Migration metric recording loop |
| `pkg/monitoring/metrics/forklift-controller/plan_metrics.go` | Plan metric recording loop |
| `pkg/metrics/promethousutil.go` | Populator debug `/metrics` (plain HTTP, 127.0.0.1) |
| `cmd/forklift-controller/main.go` | controller-runtime HTTPS metrics server (`:8445`) |
| `operator/roles/forkliftcontroller/templates/monitor/servicemonitor-metrics.yml.j2` | ServiceMonitor for Prometheus scraping |
