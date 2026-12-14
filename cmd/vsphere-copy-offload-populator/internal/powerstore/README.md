# Dell PowerStore XCOPY Configuration

This document describes the configuration required to enable XCOPY (extended copy) operations with Dell PowerStore storage appliance for the Forklift vSphere XCOPY Volume Populator.

## Overview

The PowerStore XCOPY functionality enables efficient storage-to-storage data migration by offloading copy operations to the PowerStore array. This reduces network overhead and improves migration performance during virtual machine migrations.

## Prerequisites and PowerStore Configuration

- Increase the Max Lun to 16K as per [PowerStore: Volumes Mapped Through REST API By an Application Are Not Visible on the host | Dell India](https://www.dell.com/support/kbdoc/000199943)

- If required to enforce VM concurrently to 1, set the controller_max_vm_inflight to 1. 
  - oc patch forkliftcontrollers.forklift.konveyor.io forklift-controller -n openshift-mtv  --type='merge' -p '{"spec":{"controller_max_vm_inflight":1}}'
- Apply Dell Best practice setting on Host side for optimital XCOPY performorance
  - [PowerStore: How to configure ESXi hosts for optimal XCOPY performance | Dell US](https://www.dell.com/support/kbdoc/en-us/000202386/powerstore-how-to-configure-esxi-hosts-for-optimal-xcopy-performance)
  - https://infohub.delltechnologies.com/en-us/l/dell-powerstore-vmware-vsphere-best-practices-2/xcopy/
  - https://drewtonnesen.wordpress.com/2025/03/20/pstore-vm-bps/#more-7316
- [Apply Dell Best practice multi path setting on Openshift side](https://infohub.delltechnologies.com/en-us/l/dell-powerstore-vmware-vsphere-best-practices-2/introduction-5016/)

- Also refer to latest version of  [Chapter 2. Prerequisites | Installing and using the Migration Toolkit for Virtualization | Migration Toolkit for Virtualization | 2.1 | Red Hat Documentation](https://docs.redhat.com/en/documentation/migration_toolkit_for_virtualization/2.1/html/installing_and_using_the_migration_toolkit_for_virtualization/prerequisites)


## OpenShift Configuration

To create PowerStore Credentials Secret, refer this [README](https://github.com/kubev2v/forklift/blob/main/cmd/vsphere-copy-offload-populator/README.md#secret-with-storage-provider-credentials) for more details.

## StorageMap Configuration

When creating a `StorageMap` for PowerStore XCOPY, reference the secret created above.

**YAML based Configuration Steps:**

```yaml
apiVersion: forklift.konveyor.io/v1beta1
kind: StorageMap
metadata:
  name: powerstore-storagemap
  namespace: openshift-mtv
spec:
  source:
    provider: vsphere
    # ... source configuration
  destination:
    provider: powerstore
    secretRef:
      name: powerstore-xcopy-secret
      namespace: openshift-mtv
```
**UI Configuration Steps:**

When using the OpenShift console to create a StorageMap, follow these steps in the Offload configuration section:

1. **Offload plugin**: Select `vSphere XCOPY` from the dropdown list
2. **Storage secret**: Choose your PowerStore secret (e.g., `powerstore-xcopy-secret`) from the dropdown list
3. **Storage product**: Select `Dell PowerStore` from the dropdown list

## Validation and Testing

### Pre-Migration Validation
Before starting migrations, validate the setup:

```bash
# 1. Verify PowerStore connectivity from the OpenShift cluster
oc run powerstore-test --image=curlimages/curl --rm -i --restart=Never -- \
  curl -k -u $STORAGE_USERNAME:$STORAGE_PASSWORD $STORAGE_HOSTNAME/rest_api/v1/cluster

# 2. Check XCOPY support from the OpenShift cluster  
oc run powerstore-test --image=curlimages/curl --rm -i --restart=Never -- \
  curl -k -u $STORAGE_USERNAME:$STORAGE_PASSWORD $STORAGE_HOSTNAME/rest_api/v1/volume/capabilities

# 3. Verify StorageMap status, replace <powerstore-storagemap> with your actual StorageMap name
oc get storagemap <powerstore-storagemap> -n openshift-mtv -o yaml

# 4. Check Forklift operator and VSphereXcopyVolumePopulator status
oc get migrations -n openshift-mtv | grep plan-1d50gb-10vm-1snap
```

### Test Migration
Perform a small test migration with 1 VM with 1GB disk to validate the setup. Verify successful completion and data integrity

### Test Environment

Testing validated OCP MTV VM migrations using XCOPY with PowerStore VMFS datastore across various configurations:

- **Configurations**: Multiple VMs with multiple disks including snapshots.
- **'Maximum concurrent VM migrations' on MTV**: 1
- **Warm migration**: Validated with minimal configurations (1 VM with 1 50GB disk)
- **Performance**: XCOPY significantly faster than non-XCOPY migrations across all scenarios

#### Versions Used:

- RedHat OpenShift Container Platform: 4.19.21
- Operators:
  - Dell Container Storage Provider: 1.11.0
  - OpenShift Virtualization: 4.19.15
  - Migration Toolkit for Virtualization Operator: 2.10.5
- PowerStore version: 4.4.0.x

## Multi-Appliance Clusters (Co-location) - PowerStoreOS 5.2.0.0 and later

On a PowerStore cluster with more than one appliance, the migration target volume should be created on the same appliance as the source datastore volume (VMFS or vVol) so that XCOPY can run as an array-side copy. This is achieved by passing a co-location hint to the PowerStore Resource Balancer when the volume is created.

### How it works

1. MTV places the `volume.csi.k8s.io/affinity-source-naa` label (the NAA of the source datastore volume) on the destination PVC and propagates it to the prime PVC, which is the PVC the CSI driver actually provisions (MTV-6225).
2. The Dell CSI PowerStore driver reads the label through the `csi-metadata-retriever` sidecar, resolves the NAA to a PowerStore volume ID, and sends `co_locate_resource_id` in the `CreateVolume` request.
3. The PowerStore Resource Balancer uses this hint on a **best-effort basis** to place the new volume on the same appliance as the source volume. If co-location cannot be honored (for example, due to capacity or appliance limits), Forklift automatically falls back to standard host-based copy so the migration still completes.

### Requirements

- MTV with the MTV-6225 fix (label propagation to the prime PVC), targeted for MTV 5.0.1, and `FEATURE_COPY_OFFLOAD` enabled.
- Dell CSI PowerStore driver with co-location support. The Dell CSM release that includes it will follow the official PowerStore release.
- The `csi-metadata-retriever` sidecar deployed with the driver, with `CSI_RETRIEVER_ENDPOINT` set. Without it the driver cannot read the affinity label.

### Validation results

The co-location chain (MTV label on prime PVC, retriever sidecar, CSI NAA to `co_locate_resource_id`, PowerStore Resource Balancer placement) was validated on two 2-appliance PowerStore clusters. Validation used pre-release MTV and CSI builds, because the GA releases at the time did not include the required fixes.

| Cluster | Appliances | Protocol | Source volume | Migration target volume | Result |
|---|---|---|---|---|---|
| Cluster 1 (ESXi 8.0.3, 8 GB VMDK) | A1 + A2 | iSCSI | on A1 | on A1 | PASS, `xcopyUsed=1` |
| Cluster 2 (PowerStoreOS 5.2.0.0, ESXi 8.0.3, 15 GB VMDK) | A1 + A2 | iSCSI | on A1 | on A1 | PASS, `xcopyUsed=1` |

All four migration phases (Initialize, DiskTransfer, ImageConversion, VirtualMachineCreation) completed on Cluster 1.

To verify placement on your own cluster:

- Check that the prime PVC carries the `volume.csi.k8s.io/affinity-source-naa` label.
- Check that the PowerStore volume-create job contains `co_locate_resource_id`.
- Confirm the source datastore volume and the new `csivol-*` volume report the same appliance in PowerStore Manager.

The fixes above must be present in the CSI PowerStore and MTV GA releases you deploy.
