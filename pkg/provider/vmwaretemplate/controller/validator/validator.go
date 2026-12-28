// Package validator owns the template-migration validation rules. The plan
// controller delegates to it.
package validator

import (
	"context"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	vsphereweb "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	"github.com/kubev2v/forklift/pkg/provider/vmbuild"

	k8serr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Condition types emitted by plan validation for template-typed plans.
const (
	VMNotATemplate = "VMNotATemplate"
	VMIsATemplate  = "VMIsATemplate"

	TemplateExcludeDisksNotSupported = "TemplateExcludeDisksNotSupported"
	TemplateSharedDisksNotSupported  = "TemplateSharedDisksNotSupported"
)

// Reason codes used by template conditions.
const (
	ReasonNotTemplate  = "NotTemplate"
	ReasonIsTemplate   = "IsTemplate"
	ReasonNotSupported = "NotSupported"
	ReasonNotValid     = "NotValid"
)

// MigrationTypeNotValid is the condition type shared with the plan
// controller. It is emitted by the shared provider validation and by
// the template rules below.
const MigrationTypeNotValid = "MigrationTypeNotValid"

// TemplateTypeRequested reports whether the plan's migration type is
// "template".
func TemplateTypeRequested(p *api.Plan) bool {
	return p != nil && p.Spec.Type == api.MigrationTemplate
}

// IsVSphereSource reports whether the plan's source provider is vSphere.
func IsVSphereSource(p *api.Plan) bool {
	return p != nil && p.Provider.Source != nil && p.Provider.Source.Type() == api.VSphere
}

// WarmRejected reports whether the plan requests template migration with
// the warm flag set (templates cannot be snapshotted, so this is rejected).
func WarmRejected(p *api.Plan) bool {
	return TemplateTypeRequested(p) && p.Spec.Warm
}

// MigrationTypeConditions returns the conditions for a template-typed plan
// whose source/type combination is invalid, else nil.
func MigrationTypeConditions(p *api.Plan) []libcnd.Condition {
	if !TemplateTypeRequested(p) {
		return nil
	}
	var conds []libcnd.Condition
	if !IsVSphereSource(p) {
		conds = append(conds, libcnd.Condition{
			Type:     MigrationTypeNotValid,
			Status:   libcnd.True,
			Category: api.CategoryCritical,
			Reason:   ReasonNotSupported,
			Message:  "migration type `template` requires a VMware (vSphere) source provider.",
		})
	}
	if WarmRejected(p) {
		conds = append(conds, libcnd.Condition{
			Type:     MigrationTypeNotValid,
			Status:   libcnd.True,
			Category: api.CategoryCritical,
			Reason:   ReasonNotValid,
			Message:  "migration type `template` cannot be combined with `warm: true`; vSphere forbids snapshotting templates.",
		})
	}
	return conds
}

// FindVMTemplate reports whether a VMTemplate matching ref exists in its
// namespace, mirroring the destination inventory VM lookup used for
// regular migrations.
func FindVMTemplate(c client.Client, r ref.Ref) (bool, error) {
	tmpl := &unstructured.Unstructured{}
	tmpl.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   vmbuild.VMTemplateAPIGroup,
		Version: vmbuild.VMTemplateAPIVersion,
		Kind:    vmbuild.VMTemplateKind,
	})
	err := c.Get(context.TODO(), client.ObjectKey{Name: r.Name, Namespace: r.Namespace}, tmpl)
	if err == nil {
		return true, nil
	}
	if k8serr.IsNotFound(err) {
		return false, nil
	}
	return false, err
}

// VMExclusivity classifies an inventory VM against a plan's migration type.
type VMExclusivity int

const (
	ExclusivityOK VMExclusivity = iota
	// ExclusivityNotATemplate is a non-template VM in a template plan.
	ExclusivityNotATemplate
	// ExclusivityIsATemplate is a template VM in a cold/warm plan.
	ExclusivityIsATemplate
	// ExclusivityForeign is a non-vSphere object in a template plan.
	ExclusivityForeign
)

// ClassifyVM reports how an inventory object relates to the plan's
// migration type for the template-exclusivity rule.
func ClassifyVM(v interface{}, planType api.MigrationType) VMExclusivity {
	vm, isVSphere := v.(*vsphereweb.VM)
	if isVSphere && vm == nil {
		// A typed-nil result carries no usable information.
		if planType == api.MigrationTemplate {
			return ExclusivityForeign
		}
		return ExclusivityOK
	}
	if planType == api.MigrationTemplate {
		if !isVSphere {
			return ExclusivityForeign
		}
		if vm.IsTemplate {
			return ExclusivityOK
		}
		return ExclusivityNotATemplate
	}
	if isVSphere && vm.IsTemplate {
		return ExclusivityIsATemplate
	}
	return ExclusivityOK
}

// ExclusivityConditions builds the VM conditions for the template/regular
// exclusivity rule. Empty input slices yield no conditions.
func ExclusivityConditions(notTemplate, isTemplate []string) []libcnd.Condition {
	var conds []libcnd.Condition
	if len(notTemplate) > 0 {
		conds = append(conds, libcnd.Condition{
			Type:     VMNotATemplate,
			Status:   libcnd.True,
			Reason:   ReasonNotTemplate,
			Category: api.CategoryCritical,
			Message:  "Plan with migration type `template` may only contain VMware templates.",
			Items:    notTemplate,
		})
	}
	if len(isTemplate) > 0 {
		conds = append(conds, libcnd.Condition{
			Type:     VMIsATemplate,
			Status:   libcnd.True,
			Reason:   ReasonIsTemplate,
			Category: api.CategoryCritical,
			Message:  "VMware templates can only be migrated with migration type `template`.",
			Items:    isTemplate,
		})
	}
	return conds
}

// UnsupportedFeatureConditions builds the critical conditions for features
// a template plan does not support: the destination build requires a PVC
// per disk. Empty input slices yield no conditions.
func UnsupportedFeatureConditions(excluded, shared []string) []libcnd.Condition {
	var conds []libcnd.Condition
	if len(excluded) > 0 {
		conds = append(conds, libcnd.Condition{
			Type:     TemplateExcludeDisksNotSupported,
			Status:   libcnd.True,
			Reason:   ReasonNotSupported,
			Category: api.CategoryCritical,
			Message:  "Migration type `template` does not support excludeDisks; remove the excluded disks from the plan.",
			Items:    excluded,
		})
	}
	if len(shared) > 0 {
		conds = append(conds, libcnd.Condition{
			Type:     TemplateSharedDisksNotSupported,
			Status:   libcnd.True,
			Reason:   ReasonNotSupported,
			Category: api.CategoryCritical,
			Message:  "Migration type `template` does not support shared disks.",
			Items:    shared,
		})
	}
	return conds
}
