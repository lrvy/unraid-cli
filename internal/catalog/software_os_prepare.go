package catalog

const OSPrepare = "software.os_update.prepare"
const selectedReleasePattern = `[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9]+([.-][A-Za-z0-9]+)*)?`

func OSPrepareEvidence() Schema {
	sha := pattern(`^[0-9a-f]{64}$`)
	values := Object(map[string]Schema{"version": pattern("^" + selectedReleasePattern + "$"), "release_sha256": sha, "plugin_sha256": sha}, "version", "release_sha256", "plugin_sha256")
	return Object(map[string]Schema{"ref": pattern("^os-release-plg:" + selectedReleasePattern + ":[0-9a-f]{64}$"), "values": values}, "ref", "values")
}

func osPrepareAction() Action {
	return Action{ID: OSPrepare, Effect: "write", Target: "host", Preflight: true,
		Input: Object(map[string]Schema{"sha256": pattern(`^[0-9a-f]{64}$`), "version": pattern("^" + selectedReleasePattern + "$")}, "sha256"), Output: runSchema(OSPrepareEvidence()),
		Requires: []string{"/boot/config", "/var/local/emhttp", "plugin_manager", "php_cli"},
		Evidence: "Selected publisher release version and archive SHA-256 with the verified manifest SHA-256 read back from the native cache"}
}
