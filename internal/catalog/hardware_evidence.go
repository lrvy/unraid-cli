package catalog

func hwArray(row Schema) Schema { return Schema{Type: "array", Items: &row} }

func hardwareEvidence(action string) Schema {
	type p = map[string]Schema
	switch action {
	case "hardware.cpu.governor.update":
		return Object(p{"saved": Str, "live": {Type: "object"}}, "saved", "live")
	case "hardware.power.button.update":
		return Object(p{"saved": Str}, "saved")
	case "hardware.cpu.isolation.update":
		return Object(p{"requested": Str, "saved": hwArray(Str), "live": Str, "kernel_isolated": Str, "boot_id": Str, "reboot_required": Bool}, "requested", "saved", "live", "boot_id", "reboot_required")
	case "hardware.cpu.pinning.update":
		return Object(p{"target": pinTarget, "saved": Str, "live": Str, "domain_state": Str, "vcpus": Number, "template_managed": Bool,
			"old_id": pattern(`^[0-9a-f]{64}$`), "new_id": pattern(`^[0-9a-f]{64}$`), "mounts_digest": Str, "siblings_digest": Str, "template_digest": Str,
			"effective_cpus": Str, "inherited": Bool}, "target", "saved")
	case "hardware.ups.config.update":
		return Object(p{"saved_digest": Str, "service": Str, "running": Bool, "ups_status": Str}, "saved_digest", "service", "running")
	case "hardware.pci.vfio.update":
		return Object(p{"group_identity": Str, "address": pciAddress, "vendor_device": Str, "enabled": Bool, "saved": Bool, "live_driver": Str, "boot_id": Str, "reboot_required": Bool}, "address", "vendor_device", "enabled", "saved", "live_driver", "boot_id", "reboot_required")
	case "hardware.sriov.update":
		row := Object(p{"index": Number, "address": pciAddress, "driver": Str, "mac": Str}, "index", "address")
		return Schema{Type: "object", OneOf: []Schema{
			Object(p{"address": pciAddress, "vendor_device": Str, "saved_count": Number, "live_count": Number, "virtual_functions": hwArray(row)}, "address", "vendor_device", "saved_count", "live_count", "virtual_functions"),
			Object(p{"vf": pciAddress, "pf": pciAddress, "index": Str, "driver": Str, "mac": Str, "saved_digest": Str}, "vf", "pf", "index", "driver", "mac", "saved_digest"),
		}}
	case "hardware.drivers.rebuild":
		return Object(p{"module_count": Number, "index_digest": Str}, "module_count", "index_digest")
	}
	panic("unknown hardware writer")
}

func hardwareReportSchema(action string) Schema {
	type p = map[string]Schema
	unavailable := Object(p{"available": Bool, "reason": Str}, "available", "reason")
	var ready Schema
	switch action {
	case "hardware.hardware_profile.get":
		ready = Object(p{"available": Bool, "profile_xml": Str}, "available", "profile_xml")
	default:
		var row Schema
		switch action {
		case "hardware.pci.devices.get":
			row = Object(p{"address": pciAddress, "vendor": Str, "device": Str, "class": Str, "driver": Str, "iommu_group": Str}, "address", "vendor", "device", "class", "driver", "iommu_group")
		case "hardware.drivers.get":
			row = Object(p{"name": Str, "state": Str}, "name", "state")
		case "hardware.processes.get":
			row = Object(p{"pid": Str, "name": Str, "state": Str}, "pid", "name", "state")
		default:
			panic("unknown hardware report")
		}
		ready = Object(p{"available": Bool, "items": hwArray(row)}, "available", "items")
	}
	return Schema{Type: "object", OneOf: []Schema{unavailable, ready}}
}
