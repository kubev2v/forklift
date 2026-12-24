# MTV-93 — Importing a VMware template as a CNV VMTemplate (e2e)

Jira: https://redhat.atlassian.net/browse/MTV-93

End-to-end verification that a VMware (vSphere) **template** can be migrated
with `type: template` and lands on OpenShift as a
`VirtualMachineTemplate` CR (`template.kubevirt.io/v1beta1`, CNV 5.0) instead of
a `VirtualMachine`. Covers inventory listing, plan validation, migration
execution, the destination VMTemplate and its disks, and cleanup.

## Prerequisites

- `oc` with the `mtv` plugin installed (MTV installed on the cluster)
- `govc` installed and vSphere credentials exported:
  `GOVC_URL`, `GOVC_USERNAME`, `GOVC_PASSWORD`, `GOVC_INSECURE` (as applicable)
- `VDDK_IMAGE` set to a usable VDDK image (e.g. the one pinned in the MTV
  deployment manifests)
- **Find a small vSphere template to import** and export its name as `$TEMPLATE`
  using govc (do not use a large template, the migration copies all of its
  disks). Example:

```bash
# List the templates on the vSphere side
govc find / -type m -config.template true

# (Optional) see sizes before choosing, e.g.:
govc vm.info /Datacenter/vm/<template-name>
```

Pick a small template (small disk, few disks, e.g. a ~10–30 GB cloud image
template) and export it:

```bash
export TEMPLATE=<name-of-the-small-template>
```

## 1. Create the test namespace

```bash
export NS=mtv-93-test
oc create namespace "$NS"
oc project "$NS"
```

Expected: `namespace/mtv-93-test created`.

## 2. Set the VDDK init image

The vSphere source provider needs a VDDK init image for disk transfer:

```bash
oc mtv settings set --setting vddk_image --value "${VDDK_IMAGE}"
oc mtv settings get --setting vddk_image
```

Expected: the setting prints back the image you set (not `(not set)`).

## 3. Create the OpenShift (host) target provider

```bash
oc mtv create provider --name host --type openshift -n "$NS"
oc wait provider.forklift.konveyor.io/host -n "$NS" --for=condition=Ready --timeout=300s
```

Expected: provider becomes `Ready` (auto-detects the local cluster API).

## 4. Create the vSphere source provider

```bash
oc mtv create provider --name vsphere-test --type vsphere \
  --url "https://${GOVC_URL}/sdk" \
  --username "${GOVC_USERNAME}" \
  --password "${GOVC_PASSWORD}" \
  --provider-insecure-skip-tls \
  -n "$NS"

oc wait provider.forklift.konveyor.io/vsphere-test -n "$NS" \
  --for=condition=Ready --timeout=300s
```

Expected: provider becomes `Ready`. On failure:

```bash
oc mtv describe provider --name vsphere-test -n "$NS"
```

## 5. Verify the template is visible in inventory

Templates are hidden by default, `--templates` lists them (`isTemplate: true`):

```bash
oc mtv get inventory vms --provider vsphere-test -n "$NS" --templates
```

Expected: the table includes `$TEMPLATE` with `isTemplate: true`. Pick it
(the MoRef `id` of the template can be seen with `-o json`).

## 6. Create the template-import plan

Mappings are auto-detected from inventory:

```bash
oc mtv create plan --name mtv-93-plan \
  --source vsphere-test \
  --vms "${TEMPLATE}" \
  --migration-type template \
  --target-namespace "$NS" \
  -n "$NS"

oc wait plan/mtv-93-plan -n "$NS" --for=condition=Ready --timeout=300s
```

Expected: plan becomes `Ready`. Confirm the migration type:

```bash
oc get plan mtv-93-plan -n "$NS" -o jsonpath='{.spec.type}{"\n"}'
```

Expected output (exactly):

```text
template
```

And confirm the plan conditions carry no critical template-exclusivity
problems (`VMNotATemplate` / `VMIsATemplate` must be absent):

```bash
oc mtv describe plan --name mtv-93-plan -n "$NS"
```

Expected: the plan is `Ready` (or near `Ready`). No critical conditions
related to templates are reported.

## 7. (Optional) Negative check: a regular VM is rejected

Pick a regular VM (e.g. a small powered-off VM):

```bash
govc find -l / -type m -config.template false | head -3
```

Pick one of the printed VM names (ignoring the `VirtualMachine` column),
export it, and try to add it to a `type: template` plan:

```bash
export VM=<regular-vm-name>
oc mtv create plan --name mtv-93-neg --source vsphere-test \
  --vms "${VM}" \
  --migration-type template \
  -n "$NS"
oc get plan mtv-93-neg -n "$NS" -o jsonpath='{.status.conditions}' | jq
```

Expected: a critical condition `VMNotATemplate` listing the VM. This step is
optional. Clean up with `oc mtv delete plan --name mtv-93-neg -n "$NS"`.

## 8. Start the migration

```bash
oc mtv start plan --name mtv-93-plan -n "$NS"
```

Expected: a migration is created.

Poll the phase to completion (single command, bounded):

```bash
oc wait plan/mtv-93-plan -n "$NS" \
  --for=jsonpath='{.status.migration.vms[0].phase}'=Completed \
  --timeout=30m
```

Expected: `plan/mtv-93-plan condition met`. Or read it once:

```bash
oc get plan mtv-93-plan -n "$NS" -o jsonpath='{.status.migration.vms[0].phase}{"\n"}'
```

Expected: `Completed` with VM condition `Succeeded=True`. (Non-interactive:
re-run the `get` until it reports `Completed` rather than using `-w`.)

## 9. Verify the destination objects

The target namespace should contain the VMTemplate, NOT a VirtualMachine:

```bash
oc get virtualmachinetemplate -n "$NS"
```

Expected: one `VIRTUALMACHINETEMPLATE` named `$TEMPLATE` (target name if set),
`READY: True`.

```bash
oc get vm -n "$NS"
```

Expected: no `VIRTUALMACHINE` created for the migrated template.

Describe the VMTemplate: the embedded `spec.virtualMachine` object and
`dataVolumeTemplates` with `pvc` sources should be visible:

```bash
oc describe virtualmachinetemplate "${TEMPLATE}" -n "$NS"
```

Expected: an embedded `virtualMachine` with `name: ${NAME}` (parameter
placeholder), `${NAME}` labels, and `dataVolumeTemplates` whose
`spec.source.pvc` references the imported PVCs.

Disks, cloned on instantiation, live in the same namespace:

```bash
oc get dv,pvc -n "$NS"
```

Expected: PVCs (and DataVolumes) owned by the VMTemplate, labeled with
`migration-done=<migration-uid>`, `plan-name=mtv-93-plan`,
`plan-namespace=mtv-93-test`, `vmID=<templateMoRef>`.

## 10. Instantiate a VM from the template

Requires OpenShift Virtualization 5.0. Create a VM from the imported
template:
The `NAME` parameter has `generate: expression`, so a random name is chosen.
Pass `-p NAME=cloneone` to pick it yourself:

```bash
export INSTANCE=cloneone
virtctl template process "${TEMPLATE}" -n "$NS" --create -p NAME=${INSTANCE}
```

Expected output:

```text
virtualmachine.kubevirt.io/cloneone created
```

## 11. Verify disks are cloned per instance

```bash
oc get dv,pvc -n "$NS"
```

Expected: one DV/PVC per disk of the imported template, named with the
instance prefix (e.g. `cloneone-vol-0` cloned from the migrated disk), plus
the migration's own PVCs. Each instance gets its own disk; the migrated
(golden) PVCs are only the clone source and are not mounted directly.

## 12. Cleanup

```bash
oc delete vm "$INSTANCE" -n "$NS"
oc mtv delete plan --name mtv-93-plan -n "$NS"
oc mtv delete provider --name vsphere-test,host -n "$NS"
oc delete virtualmachinetemplate "${TEMPLATE}" -n "$NS"
oc delete pvc --all -n "$NS"
oc delete namespace "$NS"
```

Expected: namespace `mtv-93-test` is terminating/gone and source vSphere
template is untouched.

## Pass criteria

- The vSphere template migrates and the plan/VM reach `Completed` with
  `Succeeded=True`.
- A `VirtualMachineTemplate` CR exists in the target namespace; **no**
  `VirtualMachine` is created by the migration.
- Instantiating the template (console or CLI) clones the imported PVCs;
  each instance gets its own disk.
- The VMTemplate is reconciled to `Ready: True` by the virt-template
  controller.
- The imported PVCs are the clone source for `dataVolumeTemplates` (each
  instantiated VM clones them).
- The PVCs/DVs carry `migration-done` and are owned by the VMTemplate.

## Fail criteria

- Any VM condition `Failed` or `Canceled` is `True`.
- Per-VM phase terminates in an error phase or never advances past
  `CreateTemplate`.
- A `VirtualMachine` CR is created in the target namespace instead of the
  VMTemplate.
- The `VirtualMachineTemplate` never reaches `Ready: True`.
- PVCs are not cloned for an instantiated VM (shared disks) or are not owned
  by the VMTemplate.
