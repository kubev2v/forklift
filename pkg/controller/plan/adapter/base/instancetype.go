package base

import (
	"context"

	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	cnv "kubevirt.io/api/core/v1"
	instancetypeapi "kubevirt.io/api/instancetype"
	instancetype "kubevirt.io/api/instancetype/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// LookupInstancetype returns the kind of a destination instance type named name.
// A namespaced VirtualMachineInstancetype is tried first. Only NotFound falls
// through to VirtualMachineClusterInstancetype.
func LookupInstancetype(c client.Client, namespace, name string) (kind string, err error) {
	namespaced := &instancetype.VirtualMachineInstancetype{}
	err = c.Get(context.TODO(), types.NamespacedName{Namespace: namespace, Name: name}, namespaced)
	if err == nil {
		return instancetypeapi.SingularResourceName, nil
	}
	if !k8serr.IsNotFound(err) {
		return "", liberr.Wrap(err)
	}
	cluster := &instancetype.VirtualMachineClusterInstancetype{}
	err = c.Get(context.TODO(), types.NamespacedName{Name: name}, cluster)
	if err != nil {
		return "", err
	}
	return instancetypeapi.ClusterSingularResourceName, nil
}

// LookupPreference returns the kind of a destination preference named name.
// A namespaced VirtualMachinePreference is tried first. Only NotFound falls
// through to VirtualMachineClusterPreference.
func LookupPreference(c client.Client, namespace, name string) (kind string, err error) {
	namespaced := &instancetype.VirtualMachinePreference{}
	err = c.Get(context.TODO(), types.NamespacedName{Namespace: namespace, Name: name}, namespaced)
	if err == nil {
		return instancetypeapi.SingularPreferenceResourceName, nil
	}
	if !k8serr.IsNotFound(err) {
		return "", liberr.Wrap(err)
	}
	cluster := &instancetype.VirtualMachineClusterPreference{}
	err = c.Get(context.TODO(), types.NamespacedName{Name: name}, cluster)
	if err != nil {
		return "", err
	}
	return instancetypeapi.ClusterSingularPreferenceResourceName, nil
}

// ClearInstanceTypeConflicts removes domain fields that KubeVirt rejects
// when a VirtualMachine references an instance type.
func ClearInstanceTypeConflicts(spec *cnv.VirtualMachineSpec) {
	if spec == nil || spec.Template == nil {
		return
	}
	spec.Template.Spec.Domain.CPU = nil
	spec.Template.Spec.Domain.Memory = nil
	spec.Template.Spec.Domain.Resources = cnv.ResourceRequirements{}
}
