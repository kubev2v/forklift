// Package vmbuild renders destination objects (VirtualMachine or
// VirtualMachineTemplate) from a provider-agnostic VMBuildInfo struct.
// Providers fill the struct from their inventory. This package owns
// rendering only.
package vmbuild

import (
	"bytes"
	_ "embed"
	"fmt"
	"text/template"

	"github.com/Masterminds/sprig/v3"
	cnv "kubevirt.io/api/core/v1"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kubev2v/forklift/pkg/templateutil"
)

// CNV 5.0 VMTemplate GVK, verified on CNV 5.0.3. spec requires an
// embedded `virtualMachine` object (a kubevirt.io/v1 VirtualMachine).
const (
	VMTemplateAPIGroup   = "template.kubevirt.io"
	VMTemplateAPIVersion = "v1beta1"
	VMTemplateKind       = "VirtualMachineTemplate"
)

// VMParamNamePlaceholder is the parameter reference used for the VM name
// embedded in a VirtualMachineTemplate. The template declares a mandatory
// NAME parameter (generate: expression) substituted at instantiation.
const VMParamNamePlaceholder = "${NAME}"

var (
	//go:embed templates/objectmeta.tmpl
	objectMetaTemplate string
	//go:embed templates/vmspec.tmpl
	vmSpecTemplate string
	//go:embed templates/domain.tmpl
	domainTemplate string
	//go:embed templates/devices.tmpl
	devicesTemplate string
	//go:embed templates/networks.tmpl
	networksTemplate string
	//go:embed templates/volumes.tmpl
	volumesTemplate string
	//go:embed templates/vm.tmpl
	vmTemplate string
	//go:embed templates/vmtemplate.tmpl
	vmTemplateTemplate string

	builtTemplates *template.Template
)

func init() {
	funcMap := templateutil.AddTemplateFuncs(sprig.FuncMap())
	funcMap["withApp"] = func(name string, labels map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range labels {
			out[k] = v
		}
		out["app"] = name
		return out
	}
	funcMap["renderVM"] = func(info VMBuildInfo) (string, error) {
		info.Name = VMParamNamePlaceholder
		labels := map[string]string{"app": VMParamNamePlaceholder}
		for k, v := range info.Labels {
			labels[k] = v
		}
		info.Labels = labels
		// Clones must not share the source MAC addresses: leave them
		// empty so KubeVirt assigns a fresh MAC per instance.
		for i := range info.NICs {
			info.NICs[i].Mac = ""
		}
		var buf bytes.Buffer
		if err := builtTemplates.ExecuteTemplate(&buf, "vm.tmpl", info); err != nil {
			return "", err
		}
		return buf.String(), nil
	}
	t := template.New("vmbuild").Funcs(funcMap)
	for name, doc := range map[string]string{
		"objectmeta.tmpl": objectMetaTemplate,
		"vmspec.tmpl":     vmSpecTemplate,
		"domain.tmpl":     domainTemplate,
		"devices.tmpl":    devicesTemplate,
		"networks.tmpl":   networksTemplate,
		"volumes.tmpl":    volumesTemplate,
		"vm.tmpl":         vmTemplate,
		"vmtemplate.tmpl": vmTemplateTemplate,
	} {
		var err error
		t, err = t.New(name).Parse(doc)
		if err != nil {
			panic(fmt.Sprintf("parse %s: %v", name, err))
		}
	}
	builtTemplates = t
}

// validate enforces the VMBuildInfo contract used by the templates:
// DataVolumes (when present) pair 1:1 with Disks in the same order.
func validate(info VMBuildInfo) error {
	if len(info.DataVolumes) > 0 {
		if len(info.DataVolumes) != len(info.Disks) {
			return fmt.Errorf("dataVolumes len %d does not match disks len %d", len(info.DataVolumes), len(info.Disks))
		}
		for i := range info.DataVolumes {
			dv := info.DataVolumes[i]
			if dv.Name == "" {
				return fmt.Errorf("dataVolumes[%d]: name is empty", i)
			}
			if dv.SourcePVC != "" {
				if dv.SourceNamespace == "" {
					return fmt.Errorf("dataVolumes[%d]: source namespace is empty", i)
				}
			}
			if dv.SizeGiB <= 0 {
				return fmt.Errorf("dataVolumes[%d]: size must be positive", i)
			}
		}
	}
	return nil
}

// Build renders the destination object for info according to kind.
//
// The VMTemplate output is used for `migration type: template` plans.
// The VirtualMachine output is defined but unused.
func Build(info VMBuildInfo, kind OutputKind) (client.Object, error) {
	if err := validate(info); err != nil {
		return nil, err
	}

	var name string
	switch kind {
	case VirtualMachine:
		name = "vm.tmpl"
	case VirtualMachineTemplate:
		name = "vmtemplate.tmpl"
	default:
		return nil, fmt.Errorf("unsupported output kind: %d", int(kind))
	}
	var buf bytes.Buffer
	if err := builtTemplates.ExecuteTemplate(&buf, name, info); err != nil {
		return nil, fmt.Errorf("render %s: %w", name, err)
	}

	switch kind {
	case VirtualMachine:
		vm := &cnv.VirtualMachine{}
		if err := yaml.Unmarshal(buf.Bytes(), vm); err != nil {
			return nil, fmt.Errorf("decode rendered VirtualMachine: %w", err)
		}
		return vm, nil
	default:
		obj := &unstructured.Unstructured{}
		if err := yaml.Unmarshal(buf.Bytes(), &obj.Object); err != nil {
			return nil, fmt.Errorf("decode rendered VirtualMachineTemplate: %w", err)
		}
		obj.SetGroupVersionKind(schema.GroupVersionKind{
			Group:   VMTemplateAPIGroup,
			Version: VMTemplateAPIVersion,
			Kind:    VMTemplateKind,
		})
		return obj, nil
	}
}
