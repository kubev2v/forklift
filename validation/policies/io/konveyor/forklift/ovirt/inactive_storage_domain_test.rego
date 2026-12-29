package io.konveyor.forklift.ovirt

import rego.v1

test_with_active_storage_domain if {
	mock_vm := {
		"name": "test",
		"diskAttachments": [{
			"id": "b749c132-bb97-4145-b86e-a1751cf75e21",
			"interface": "virtio_scsi",
			"disk": {
				"storageType": "image",
				"status": "ok",
				"storageDomain": "sd-1",
				"storageDomainRef": {
					"id": "sd-1",
					"capacity": 107374182400,
					"free": 53687091200,
				},
			},
		}],
	}
	results := concerns with input as mock_vm
	count(results) == 0
}

test_with_inactive_storage_domain if {
	mock_vm := {
		"name": "test",
		"diskAttachments": [{
			"id": "b749c132-bb97-4145-b86e-a1751cf75e21",
			"interface": "virtio_scsi",
			"disk": {
				"storageType": "image",
				"status": "ok",
				"storageDomain": "sd-inactive",
				"storageDomainRef": {
					"id": "sd-inactive",
					"capacity": 0,
					"free": 0,
				},
			},
		}],
	}
	results := concerns with input as mock_vm
	count(results) == 1
}

test_with_empty_storage_domain_object if {
	mock_vm := {
		"name": "test",
		"diskAttachments": [{
			"id": "b749c132-bb97-4145-b86e-a1751cf75e21",
			"interface": "virtio_scsi",
			"disk": {
				"storageType": "lun",
				"status": "ok",
				"storageDomain": "",
				"storageDomainRef": {"id": "", "capacity": 0, "free": 0},
			},
		}],
	}
	results := concerns with input as mock_vm
	count(results) == 0
}

test_with_mixed_active_and_inactive if {
	mock_vm := {
		"name": "test",
		"diskAttachments": [
			{
				"id": "disk-1",
				"interface": "virtio_scsi",
				"disk": {
					"storageType": "image",
					"status": "ok",
					"storageDomain": "sd-active",
					"storageDomainRef": {
						"id": "sd-active",
						"capacity": 107374182400,
						"free": 53687091200,
					},
				},
			},
			{
				"id": "disk-2",
				"interface": "virtio_scsi",
				"disk": {
					"storageType": "image",
					"status": "ok",
					"storageDomain": "sd-inactive",
					"storageDomainRef": {
						"id": "sd-inactive",
						"capacity": 0,
						"free": 0,
					},
				},
			},
		],
	}
	results := concerns with input as mock_vm
	count(results) == 1
}
