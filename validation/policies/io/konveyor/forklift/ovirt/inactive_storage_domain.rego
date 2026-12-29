package io.konveyor.forklift.ovirt

import rego.v1

# Inactive oVirt/RHV storage domains report 0 capacity and 0 free in inventory.
# Disks on those domains fail at CopyDisks (populator cannot reach storage).
inactive_storage_domain_disks contains i if {
	some i
	sd := input.diskAttachments[i].disk.storageDomainRef
	sd.id != ""
	sd.capacity == 0
	sd.free == 0
}

concerns contains flag if {
	count(inactive_storage_domain_disks) > 0
	flag := {
		"id": "ovirt.disk.storage_domain.inactive",
		"category": "Critical",
		"label": "VM disk is on an inactive storage domain",
		"assessment": "One or more of the VM's disks reside on a storage domain that appears inactive (0 capacity / 0 free). The VM disk transfer is likely to fail. Activate the storage domain in RHV/oVirt or exclude the VM from the plan.",
	}
}
