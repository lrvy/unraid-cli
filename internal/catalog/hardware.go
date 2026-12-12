package catalog

var pciAddress = pattern(`^[0-9a-f]{4}:[0-9a-f]{2}:[01][0-9a-f]\.[0-7]$`)
var pinTarget = pattern(`^([0-9a-f]{64}|vm:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)

func hardwareActions() []Action {
	type props = map[string]Schema
	host := targetSchema("host")
	var out []Action
	for _, r := range []struct{ id, evidence string }{
		{"hardware.pci.devices.get", "PCI addresses, vendor/device IDs, class, IOMMU group and bound driver from sysfs"},
		{"hardware.drivers.get", "Installed kernel module index with observed loaded modules"},
		{"hardware.processes.get", "PID, executable name and process state, excluding command arguments"},
		{"hardware.hardware_profile.get", "Locally collected sanitized lshw XML"},
	} {
		out = append(out, Action{ID: r.id, Effect: "read", Target: "host", Input: Object(props{"target": host}), Output: hardwareReportSchema(r.id), Evidence: r.evidence})
	}
	add := func(id, kind string, p props, required []string, evidence string) {
		switch kind {
		case "pci":
			p["target"] = pciAddress
		case "workload":
			p["target"] = pinTarget
		default:
			p["target"] = host
		}
		var requires []string
		switch id {
		case "hardware.drivers.rebuild":
			requires = []string{"sysdrivers_init"}
		case "hardware.cpu.governor.update":
			requires = []string{"cpu_powermode"}
		}
		out = append(out, Action{ID: id, Requires: requires, Effect: "write", Preflight: true, Target: kind, Input: Object(p, required...), Output: runSchema(hardwareEvidence(id)), Evidence: evidence})
	}
	cpus := pattern(`^([0-9]{1,5}(-[0-9]{1,5})?(,[0-9]{1,5}(-[0-9]{1,5})?)*)?$`)
	add("hardware.cpu.governor.update", "host", props{"governor": pattern(`^(performance|powersave|balance_power|ondemand)$`)}, []string{"governor"}, "Saved power mode and observed CPU policies")
	add("hardware.power.button.update", "host", props{"behavior": pattern(`^(shutdown|reboot|ignore)$`)}, []string{"behavior"}, "Saved power-button behavior")
	add("hardware.cpu.isolation.update", "host", props{"cpus": cpus}, []string{"cpus"}, "Saved boot entries and live kernel isolation after boot")
	add("hardware.cpu.pinning.update", "workload", props{"cpus": cpus, "recreate": Bool, "template": dockerName}, []string{"target", "cpus"}, "Observed CPU pins for the authorized container ID or VM UUID")
	add("hardware.ups.config.update", "host", props{
		"service": pattern(`^(enable|disable)$`), "cable": pattern(`^(usb|simple|smart|ether|custom)$`), "custom_cable": pattern(`^[A-Za-z0-9_-]{0,40}$`),
		"type": pattern(`^(usb|apcsmart|net|snmp|dumb|pcnet|modbus)$`), "device": pattern(`^[A-Za-z0-9./:_-]{0,200}$`), "capacity": pattern(`^[0-9]{0,5}$`),
		"battery_level": pattern(`^[0-9]{1,3}$`), "minutes": pattern(`^[0-9]{1,3}$`), "timeout": pattern(`^[0-9]{1,4}$`), "kill_ups": pattern(`^(yes|no)$`)}, nil, "Saved UPS configuration, observed daemon state and UPS status when enabled")
	add("hardware.pci.vfio.update", "pci", props{"enabled": Bool, "members": array(pciAddress, 64)}, []string{"target", "enabled"}, "Saved boot binding and actual PCI driver on the same device after boot")
	out = append(out, Action{ID: "hardware.sriov.update", Effect: "write", Target: "pci", Preflight: true,
		Input: Schema{Type: "object", OneOf: []Schema{
			Object(props{"target": pciAddress, "count": {Type: "integer", Maximum: 65535}}, "target", "count"),
			Object(props{"target": pciAddress, "vfio": Bool, "mac": pattern(`^[0-9a-f][02468ace](:[0-9a-f]{2}){5}$`)}, "target", "vfio"),
		}}, Output: runSchema(hardwareEvidence("hardware.sriov.update")), Evidence: "Parent function count and addresses, or selected virtual-function driver and MAC, read from sysfs and the physical NIC after persistent settings are saved"})
	add("hardware.drivers.rebuild", "host", props{}, nil, "Rebuilt native driver index read back from sysdrivers.json")
	return out
}
