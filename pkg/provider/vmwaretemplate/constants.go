// Package vmwaretemplate imports VMware (vSphere) templates into
// OpenShift Virtualization as VMTemplate CRs, reusing the vSphere
// inventory and cold data path. Only the destination object differs.
package vmwaretemplate

// ResourceVMTemplateConfig marks objects created by the template flow.
const ResourceVMTemplateConfig = "vmtemplate-config"
