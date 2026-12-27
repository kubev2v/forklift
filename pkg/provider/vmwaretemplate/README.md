# VMware Templates Provider

Imports VMware (vSphere) **templates** into OpenShift Virtualization as
**VMTemplate CRs** (`template.kubevirt.io/v1beta1`, CNV 5.0), instead of as
VirtualMachines. This is the destination-object half of [MTV-93](https://redhat.atlassian.net/browse/MTV-93).

A plan with `spec.type: template` selects vSphere templates the same way a
cold migration selects regular VMs: same inventory, same CDI (VDDK) disk
transfer, same in-place virt-v2v conversion. The differences:

- the destination object is a **VMTemplate CR** (not a VirtualMachine),
- the power phases are skipped (a template is never powered on/off),
- hooks and the guest-reboot wait are omitted (a template is never booted),
- the destination-creation pipeline step is **CreateTemplate** instead of
  VM creation (a copy-appliance teardown step follows it when the copy
  appliance is enabled).

## Requirements

- **OpenShift Virtualization (CNV) 5.0**: provides the VMTemplate CRD
  (`virtualmachinetemplates.template.kubevirt.io`, verified on CNV 5.0.3).
- **MTV/Forklift with this feature merged.**
- Source: **vSphere 7/8** accessed through the standard **vSphere provider**
  (vCenter or ESXi), same credentials as a regular vSphere migration. There is
  no separate template provider. `type: template` is a migration type, not a
  provider type.
- Template disks export through **CDI's VDDK importer** using the template's
  MoRef (verified end to end).
- **Warm migration is impossible for templates** (vSphere forbids snapshotting
  templates). Plans combining `type: template` with `warm: true` are rejected
  by plan validation.

## Quick start

List the templates (hidden by default, `--templates` lists them):

```bash
oc mtv get inventory vms --provider vsphere-prod --templates \
  --query "where isTemplate = true"
```

Create the plan (mappings and target provider are auto-detected):

```bash
oc mtv create plan --name import-rhel9-base \
  --source vsphere-prod \
  --vms "where isTemplate = true" \
  --migration-type template \
  --target-namespace imported-templates
```

Start and watch it:

```bash
oc mtv start plan --name import-rhel9-base -n konveyor-forklift
oc mtv get plan --name import-rhel9-base --vms --disk -n konveyor-forklift -w
```

For a full walkthrough with verification steps, see [docs/e2e.md](./docs/e2e.md).

Rules enforced by plan validation:

| Plan | Selected VM | Result |
|------|-------------|--------|
| `type: template` | vSphere template | validates |
| `type: template` | regular vSphere VM | `VMNotATemplate` (Critical) |
| `type: template` | non-vSphere source | `MigrationTypeNotValid` (Critical) |
| `type: template` + `warm: true` | anything | `MigrationTypeNotValid` (Critical) |
| `cold` / `warm` / `conversion` | vSphere template | `VMIsATemplate` (Critical) |

## What gets created

A plan with `type: template` migrates cold (CDI VDDK transfer + in-place
virt-v2v conversion) and then builds the destination object:

```
vSphere template ── inventory (vSphere, unchanged)
                 ── CDI VDDK DataVolumes (copy, unchanged)
                 ── virt-v2v conversion on target PVCs (unchanged)
                 ── CreateTemplate phase:
                      inventory VM → vmbuild.VMBuildInfo (populator)
                                   → vmtemplate.tmpl render (pkg/provider/vmbuild)
                                   → ensure VMTemplate on the destination
                 ── done
```

The imported PVCs are referenced by the VMTemplate's `dataVolumeTemplates`.
Each VM instantiated from the imported template clones the golden PVC, so
instances never share disks.

Migrated PVCs and DataVolumes get an owner reference to the VMTemplate and
the `migration-done` label, so deleting the VMTemplate garbage-collects the
disks.

### Labels on the VMTemplate

The importer stamps the same bookkeeping labels a migrated VM receives, plus
`resource: vmtemplate-config`:

- `migration` = Migration UID
- `plan` = Plan UID
- `plan-name`, `plan-namespace`
- `vmID` = source template MoRef
- `resource` = `vmtemplate-config`

### Target name

`vms[].targetName` on the plan sets the VMTemplate's `metadata.name`
(DNS1123). Without it, the source template name is used, normalized for
DNS1123 compatibility.

### Instantiating the imported template

Requires OpenShift Virtualization 5.0. Clone the imported golden PVCs per
instance:

```bash
virtctl template process "${TEMPLATE}" -n "$NS" --create -p NAME=my-vm
```

### Boot-source / instancetype wiring

The built VMTemplate can reference an instancetype and a preference
(`vms[].instanceType` / `vms[].preference` on the plan, as for VMs). CDI
boot-source registration (DataSource) and the CNV 5.0 template-to-boot-source
flow are not wired up by this provider. Add them manually:

```bash
oc get virtualmachinetemplate.template.kubevirt.io -n imported-templates
```

## Listing templates (inventory)

The vSphere inventory VM list hides templates on regular plans (MTV-1609).
Pass `--templates` to include them (marked `isTemplate: true`):

```bash
oc mtv get inventory vms --provider vsphere-prod --templates \
  --query "where isTemplate = true"
```

Singular lookups (`GET /vms/<id>`) always return templates.

## RBAC

The forklift-controller ClusterRole grants
`get/list/watch/create/update/patch/delete` on `virtualmachinetemplates`
and `virtualmachinetemplates/finalizers` in `template.kubevirt.io`
(`operator/config/rbac/forklift-controller_role.yaml`). The migration
("migrator") SA carries the same permissions
(`forklift-controller_migrator_role.yml`).

- Local destination (default): the controller does template creation with the
  cluster's service account, covered by the role above.
- Remote destination: the credentials in the destination provider's secret
  must reference an SA with the same VMTemplate permissions on the destination
  cluster, or template creation fails with Forbidden.

## Troubleshooting

- `VMNotATemplate` on a plan with `type: template`: the selected VM is not a
  template. List templates with `--templates` (see "Listing templates").
- `VMIsATemplate` on a cold plan: a template was selected. Either use
  `--migration-type template` or deselect it.
- Migration stuck at **Create template** with `Step 'CreateTemplate' not found`:
  pipeline/step mismatch. Check the plan's `status.migration.vms[].pipeline`.
- VMTemplate created but disks still pending: the migration PVCs/DVs are
  listed by migration/plan/vmID labels. Verify the labels on the PVCs.
- `no matching PVC for disk(s)`: the disk's backing file (after trimming the
  `-NNNNNN.vmdk` snapshot suffix) does not match any migration PVC. Check
  the storage map and exclude-disk settings.
- **Failed or canceled import leaves the VMTemplate behind**: cleanup on
  failure (`deleteVmOnFailMigration`) removes the migration's VM/PVC
  resources but is VM-centric and does not delete a VMTemplate that was
  already published mid-pipeline. Before re-running the plan with the same
  target name, delete the leftover `virtualmachinetemplate` (its PVCs are
  garbage-collected through the VMTemplate's owner references), or use a
  different `targetName`. The retry also refuses to adopt a leftover
  template whose clone sources no longer match.
- `type: template` plans do not support `excludeDisks` or shared disks.
  Plan validation rejects both (`TemplateExcludeDisksNotSupported`,
  `TemplateSharedDisksNotSupported`).

