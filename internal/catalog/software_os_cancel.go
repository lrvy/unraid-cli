package catalog

const OSCancel = "software.os_update.cancel"

func OSCancelEvidence() Schema {
	version := pattern("^" + selectedReleasePattern + "$")
	digest := pattern("^[0-9a-f]{64}$")
	values := Object(map[string]Schema{"from_version": version, "to_version": version, "boot_id": uuid, "restored_sha256": digest, "registration_sha256": digest}, "from_version", "to_version", "boot_id", "restored_sha256", "registration_sha256")
	return Object(map[string]Schema{"ref": pattern("^os-cancel:[0-9a-f]{64}$"), "values": values}, "ref", "values")
}

func osCancelAction() Action {
	version := pattern("^" + selectedReleasePattern + "$")
	return Action{ID: OSCancel, Effect: "write", Target: "host", Preflight: true, Input: Object(map[string]Schema{"from_version": version, "to_version": version}, "from_version", "to_version"), Output: runSchema(OSCancelEvidence()), Requires: []string{"/boot/config", "system_mount", "php_cli"}, Evidence: "Running version, cancelled staged version, unchanged boot ID, restored boot file digests and factory registration"}
}
