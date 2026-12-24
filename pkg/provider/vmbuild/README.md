# vmbuild: destination object renderer

Renders a provider-agnostic `VMBuildInfo` into the destination object for a
migration: either a `kubevirt.io/v1 VirtualMachine` or a CNV 5.0
`template.kubevirt.io/v1beta1 VirtualMachineTemplate`. Providers populate
`VMBuildInfo` from their inventory. This package owns rendering only and
is golden-tested.

## Template layout

Both built-in outputs share the same defines; `templates/vm.tmpl` is the full
`VirtualMachine` document, `templates/vmtemplate.tmpl` wraps it (`spec.virtualMachine`,
required by the CNV 5.0 CRD):

| File | Define | Contents |
|------|--------|----------|
| `templates/objectmeta.tmpl` | `objectMeta` | metadata (name, namespace, labels, annotations) |
| `templates/vmspec.tmpl` | `vmSpec` | spec: instancetype/preference, template pod spec, DataVolumes |
| `templates/vm.tmpl` | (document) | apiVersion/kind header + `vmSpec`; embedded into the VMTemplate via `renderVM` |
| `templates/domain.tmpl` | `domain`, `firmware` | domain: cpu, memory, firmware, features, devices |
| `templates/devices.tmpl` | `devices`, `interfaceBinding` | disks, interfaces, inputs, TPM |
| `templates/networks.tmpl` | `networks` | pod/multus networks |
| `templates/volumes.tmpl` | `volumes`, `dataVolumeTemplates` | PVC volumes, CDI DataVolume templates |

`go:embed` + `text/template`; sprig helpers + `pkg/templateutil`. Empty-list
sections render as `[]` to keep YAML valid (`networks: []`).

## VMTemplate parameters

The VMTemplate output declares a single mandatory `NAME` parameter
(`generate: expression`, `from: '<target-name>-[a-z0-9]{16}'`) that is
substituted into `virtualMachine.metadata.name` (and the `app` label) at
instantiation, the same convention as the OpenShift Virtualization common
templates. No other parameters are emitted on purpose: an imported template's
properties (CPU/memory/disks/NICs) are facts from the source inventory, and
making them parameters would only produce values nobody wants overridden at
boot. Resizing happens per-VM after instantiation. `CLOUD_USER_PASSWORD`
and `DATA_SOURCE_*` parameters used by the boot-source templates do not
apply: the disks are pre-imported PVCs, and there is no cloud-init volume
in an imported image.

## Output selection

`plan.Spec.Type == "template"` renders `VirtualMachineTemplate`
(`Build(info, VirtualMachineTemplate)`); the `VirtualMachine` output is
also built and golden-tested but unused by this plan.

## Goldens

`testdata/*.yaml` are golden files (`go test ./pkg/provider/vmbuild -update`
refreshes them). Determinism is asserted in `TestBuildDeterministic`.
