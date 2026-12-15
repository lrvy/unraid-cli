package catalog

import (
	"errors"
	"slices"
	"strings"
	"time"
)

var name = pattern(`^[A-Za-z0-9_][A-Za-z0-9_. -]{0,126}[A-Za-z0-9_]$|^[A-Za-z0-9_]$`)
var uuid = pattern(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func pattern(p string) Schema { return Schema{Type: "string", Pattern: p} }
func targetSchema(kind string) Schema {
	switch kind {
	case "release":
		return pattern(IgnoredReleasePattern)
	case "host":
		return pattern(`^host$`)
	case "tunnel":
		return pattern(`^wg(0|[1-9]|[1-4][0-9]|5[0-5])$`)
	case "interface":
		return pattern(`^(wlan0|(eth|bond|br)(0|[1-9][0-9]{0,3}))$`)
	case "route":
		return pattern(`^[0-9a-f:.]+/[0-9]{1,3}$`)
	case "vm", "snapshot":
		return uuid
	case "oidc":
		return ssoProviderID
	case "apikey":
		return uuid
	case "apikey_name":
		return keyName
	case "share":
		return pattern("^[A-Za-z0-9_]([A-Za-z0-9_. -]{0,126}[A-Za-z0-9_-])?$")
	case "user":
		return pattern(`^[a-z_][a-z0-9_-]{0,38}\$?$|^[a-z_][a-z0-9_-]{39}$`)
	case "task":
		return pattern("^[a-f0-9]{1,64}$")
	case "notification":
		return pattern(NotificationIDPattern)
	case "package":
		return pattern(`^[a-f0-9]{64}$`)
	case "plugin":
		return pattern(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)
	default:
		return name
	}
}
func domainActions() []Action {
	type props = map[string]Schema
	var actions []Action
	obj := Schema{Type: "object"}
	items := func(row Schema) Schema { return Object(props{"items": {Type: "array", Items: &row}}, "items") }
	ref := Object(props{"ref": Str, "expires_at": Str}, "ref")
	add := func(id, effect, kind string, p props, req []string, out Schema, evidence string) {
		if p == nil {
			p = props{}
		}
		if id != "software.os_update.refresh" {
			p["target"] = targetSchema(kind)
		}
		if strings.HasPrefix(id, "software.language.") || id == "software.languages.get" || id == "software.plugin.install_language" {
			p["target"] = pattern(`^lang-[a-z]{2,3}_[A-Z]{2}$`)
		}
		if id == "identity.ssh_keys.get" || id == "identity.ssh_keys.update" {
			p["target"] = pattern(`^root$`)
		}
		if id == "system.notifications.list" {
			p["target"] = pattern("^(host|" + NotificationIDPattern + ")$")
		}
		if kind != "host" && !collection(id) {
			req = append(req, "target")
		}
		if effect != "read" {
			if id == "system.notifications.send" {
				out = runSchema(Object(props{"ref": Str, "delivery": Str, "receipt_source": Str}, "ref"))
			} else if id == "software.os_update.refresh" {
				values := Object(props{
					"installed": Str, "report_current_version": Str, "report_branch": Str, "report_version": Str,
					"report_available": pattern(`^(true|false)$`), "report_eligible": pattern(`^(true|false)$`), "report_sha256": pattern(`^[0-9a-f]{64}$`),
					"report_status": pattern(`^(up_to_date|update_available)$`),
				}, "installed", "report_current_version", "report_branch", "report_version", "report_available", "report_eligible", "report_status")
				failed := Object(props{
					"installed": Str, "report_current_version": Str, "report_branch": Str, "report_status": pattern(`^failed$`),
				}, "installed", "report_current_version", "report_branch", "report_status")
				out = runSchema(Object(props{"ref": Str, "values": {Type: "object", OneOf: []Schema{values, failed}}}, "ref", "values"))
			} else if id == "software.plugin.download" {
				values := Object(props{"target_version": Str, "payload_count": pattern(`^[0-9]+$`), "payload_sha256": pattern(`^[0-9a-f]{64}$`)}, "target_version", "payload_count", "payload_sha256")
				out = runSchema(Object(props{"ref": Str, "values": values}, "ref", "values"))
			} else if strings.HasPrefix(id, "network.wireguard.") || strings.HasPrefix(id, "network.smb.ad.") || id == "network.tls_certificate.provision" {
				out = runSchema(Object(props{"ref": Str, "values": obj}, "ref"))
			} else if id == "network.management_access.update" {
				out = runSchema(Object(props{"ref": Str, "verification_url": Str, "expires_at": Str, "configuration_saved": Bool, "service_listening": Bool, "client_confirmed": Bool}, "ref"))
			} else if strings.HasPrefix(id, "identity.apikeys.") {
				success := ref
				if id == "identity.apikeys.create" {
					success = Object(props{"ref": uuid, "expires_at": Str, "key_id": uuid}, "ref", "expires_at", "key_id")
				}
				checkpoint := Object(props{"checkpoint": pattern(`^(mutation_(response|metadata|identity|credential)|lookup_(response|metadata|present|missing|identity|grants|stability))$`), "http_status": Number}, "checkpoint", "http_status")
				out = runSchema(Schema{Type: "object", OneOf: []Schema{success, checkpoint}})
			} else if id == "vm.memory.update" || id == "vm.vcpu.update" {
				out = runSchema(Object(props{"ref": Str, "values": obj}, "ref", "values"))
			} else if id == "vm.snapshot.revert" {
				out = runSchema(Object(props{"ref": Str, "vm_state": Str}, "ref", "vm_state"))
			} else if id == "identity.credential.set" {
				out = runSchema(Object(props{"ref": uuid, "expires_at": Str}, "ref", "expires_at"))
			} else {
				out = runSchema(ref)
			}
		}
		a := Action{ID: id, Effect: effect, Target: kind, Input: Object(p, req...), Output: out, Preflight: effect != "read", Evidence: evidence}
		if SoftwareUpdateCheck(id) {
			a.Summary = evidence
			values := Object(props{"id": Str, "installed": Str, "available": Str, "sha256": pattern(`^[0-9a-f]{64}$`)}, "id", "installed", "available", "sha256")
			if id == "software.plugin.check_updates" {
				values.Properties["status"] = pattern(`^validation_failed$`)
				values.Properties["rejected_version"] = Str
			}
			a.Output = runSchema(Object(props{"ref": Str, "values": values}, "ref", "values"))
		}
		switch id {
		case "vm.memory.update", "vm.vcpu.update", "vm.list.get", "vm.usage.get", "vm.autostart.update", "vm.snapshot.create", "vm.snapshot.list", "vm.snapshot.revert", "vm.snapshot.delete", "vm.lifecycle.start", "vm.lifecycle.stop", "vm.lifecycle.pause", "vm.lifecycle.resume", "vm.lifecycle.force_stop":
			a.Requires = []string{"virsh"}
		case "storage.disk.spinup", "storage.disk.spindown":
			a.Requires = []string{"/var/local/emhttp", "emcmd"}
		case "system.notifications.send":
			a.Requires = []string{"notify"}
		case "network.vlan.remove":
			a.Requires = []string{"ip", "inet1", "create_network_ini", "ss", "/boot/config", "/var/local/emhttp"}
		case "network.interface.update", "network.vlan.add", "network.bond.update", "network.bridge.update":
			a.Requires = []string{"ip", "inet1", "create_network_ini", "/boot/config", "/var/local/emhttp"}
		case "network.network_extra.update":
			a.Requires = []string{"ip", "ss", "show_interfaces", "/boot/config"}
		case "network.tailscale.install":
			a.Effect = "exec"
			a.Requires = []string{"plugin_manager", "/boot/config/plugins"}
		case "network.tls_certificate.provision":
			a.Requires = []string{"php", "provision_cert", "openssl", "rc_nginx", "/boot/config", "/var/local/emhttp"}
		case "network.tls_certificate.update":
			a.Requires = []string{"rc_nginx", "/boot/config", "/var/local/emhttp"}
		case "network.wireguard.tunnel.import", "network.wireguard.tunnel.create", "network.wireguard.tunnel.update", "network.wireguard.tunnel.delete", "network.wireguard.peer.add", "network.wireguard.peer.delete":
			a.Requires = []string{"wg", "ip", "/boot/config"}
		case "network.wireless.update":
			a.Requires = []string{"wireless", "iw", "ip", "/boot/config", "wlan0"}
		case "network.smb.ad.join", "network.smb.ad.leave":
			a.Requires = []string{"samba_net", "tdbbackup", "emcmd", "/boot/config", "/var/local/emhttp"}
		case "network.ssh.update":
			a.Requires = []string{"emcmd", "ss", "/boot/config", "/var/local/emhttp"}
		case "network.outgoing_proxy.update":
			a.Requires = []string{"/boot/config", "set_proxy", "php"}
		case "network.management_access.update", "network.management_access.confirm":
			a.Requires = []string{"emcmd", "ss", "rc_nginx", "/boot/config", "/var/local/emhttp"}
		case "network.interface_rules.get", "network.interface_rules.update":
			a.Requires = []string{"network_rules"}
		case "network.interfaces.get", "network.routes.get":
			a.Requires = []string{"ip"}
		case "network.routing_rule.add", "network.routing_rule.delete":
			a.Requires = []string{"ip", "inet1"}
		case "network.ftp.service.update":
			a.Requires = []string{"ftpusers", "ss", "/boot/config", "/var/local/emhttp"}
		case "network.nfs.service.update":
			a.Requires = []string{"emcmd", "nfsSettings", "/boot/config", "/var/local/emhttp"}
		case "network.smb.service.update":
			a.Requires = []string{"emcmd", "ss", "/boot/config", "/var/local/emhttp"}
		case "storage.array.start", "storage.array.stop":
			a.Requires = []string{"/var/local/emhttp", "emcmd"}
		case "storage.parity.pause", "storage.parity.resume":
			a.Requires = []string{"mdcmd", "parity_control"}
		case "storage.parity.history.get":
			a.Requires = []string{"/boot/config"}
		case "storage.parity.start", "storage.parity.stop", "storage.parity.status":
			a.Requires = []string{"mdcmd"}
		case "storage.array.status.get", "network.settings.get", "system.notifications.list":
			a.Requires = []string{"/var/local/emhttp"}
		case "storage.disk.list.get":
			a.Requires = []string{"/var/local/emhttp", "smartctl"}
		case "identity.apikeys.list", "identity.apikeys.create", "identity.apikeys.update", "identity.apikeys.delete", "identity.onboarding.complete":
			a.Backend = "graphql"
		case "identity.ssh_keys.get", "identity.ssh_keys.update":
			a.Requires = []string{"ssh-keygen", "/boot/config"}
		case "identity.registration.install_key":
			a.Requires = []string{"emcmd", "/var/local/emhttp", "/boot/config"}
		case "identity.users.create", "identity.users.password.set":
			a.Requires = []string{"emhttp_socket", "/var/local/emhttp", "smbclient", "php"}
		case "identity.users.update", "identity.users.delete", "identity.share_access.update":
			a.Requires = []string{"emhttp_socket", "/var/local/emhttp"}
		case "identity.users.get", "identity.account.status", "identity.registration.status":
			a.Requires = []string{"/var/local/emhttp"}
		case "software.plugins.nextboot.get", "software.plugins.inactive.get":
			a.Requires = []string{"/boot/config"}
		case "software.plugin.download":
			a.Requires = []string{"/boot/config/plugins", "plugin_manager", "php_cli", "system_unshare", "system_mount"}
		case "software.plugin.inactive.delete":
			a.Requires = []string{"/boot/config", "plugin_archive_remover"}
		case "software.plugins.get":
			a.Requires = []string{"/boot/config/plugins"}
		case "software.plugin.install", "software.plugin.install_url", "software.plugin.reinstall", "software.plugin.update", "software.plugin.check_updates", "software.plugin.remove":
			a.Requires = []string{"/boot/config/plugins", "plugin_manager"}
		case "software.language.local.add", "software.language.local.remove":
			a.Requires = []string{"language_upload", "php_cli", "/boot/config/plugins"}
		case "software.plugin.install_language", "software.language.remove", "software.language.update", "software.language.check_updates", "software.languages.get":
			a.Requires = []string{"/boot/config/plugins", "language_manager"}
		case "software.community_apps.search", "software.community_apps.install":
			a.Requires = []string{"/boot/config/plugins", "ca_catalog", "php_cli"}
		case "software.os_update.refresh":
			a.Requires = []string{"os_release_check", "plugin_manager", "php_cli", "system_unshare", "system_mount", "/var/local/emhttp"}
		case "software.os_update.apply":
			a.Input = Schema{Type: "object", OneOf: []Schema{
				Object(props{"target": targetSchema("host")}),
				Object(props{"prepared_request": pattern(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[1-5][0-9A-Fa-f]{3}-[89ABab][0-9A-Fa-f]{3}-[0-9A-Fa-f]{12}$`)}, "prepared_request"),
			}}
			a.Requires = []string{"/boot/config", "plugin_manager", "php_cli", "system_unshare", "system_mount"}
		case "software.os_rollback", "software.os_update.check":
			a.Requires = []string{"/boot/config", "plugin_manager", "php_cli"}
		}
		if req := systemRequirements(id); len(req) > 0 {
			a.Requires = req
		}
		actions = append(actions, a)
	}
	read := func(id, kind string, out Schema, ev string) { add(id, "read", kind, nil, nil, out, ev) }
	write := func(id, kind string, p props, req []string, ev string) { add(id, "write", kind, p, req, obj, ev) }
	fields := Object(props{"values": obj}, "values")
	names := items(Str)
	read("storage.array.status.get", "host", Object(props{
		"state":            Str,
		"state_enum":       Schema{Type: "string", Enum: arrayStateEnum},
		"fs_state":         Str,
		"fs_state_enum":    Schema{Type: "string", Enum: fsStateEnum},
		"start_mode":       Str,
		"started":          Bool,
		"config_valid":     Bool,
		"superblock_clean": Bool,
		"mover_active":     Bool,
		"disks": Object(props{
			"present":  Number,
			"missing":  Number,
			"disabled": Number,
			"invalid":  Number,
		}, "present", "missing", "disabled", "invalid"),
	}, "state", "fs_state", "started", "disks"), "Array state from emhttp")
	for _, op := range []string{"spinup", "spindown"} {
		add("storage.disk."+op, "exec", "disk", nil, nil, obj, "Requested power state read back from the same emhttp slot and stable disk ID")
	}
	read("storage.disk.list.get", "disk", items(Object(props{"id": name, "device": Str, "smart": obj}, "id", "device", "smart")), "Stable disk ID and SMART report")
	read("storage.disk.list", "host", items(Object(props{"id": name, "device": Str, "smart": obj}, "id", "device", "smart")), "Stable disk ID and SMART report for every disk")
	read("storage.usage.list", "host", items(Object(props{"mount": Str, "total_bytes": Number, "used_bytes": Number, "free_bytes": Number, "usage_percent": Float}, "mount", "total_bytes", "used_bytes", "free_bytes", "usage_percent")), "Filesystem size, used and free bytes for array, user, docker and flash mounts")
	read("storage.parity.status", "host", Object(props{
		"state":       Str,
		"state_enum":  Schema{Type: "string", Enum: arrayStateEnum},
		"action":      Str,
		"active":      Bool,
		"position":    Number,
		"size":        Number,
		"speed":       Number,
		"elapsed":     Number,
		"errors":      Number,
		"corrections": Number,
	}, "state", "action", "active", "position", "size"), "Parity state read from mdcmd")
	for _, v := range []string{"start", "stop"} {
		write("storage.array."+v, "host", nil, nil, "Array and filesystem states read back from emhttp")
		write("storage.parity."+v, "host", nil, nil, "Parity state read from mdcmd")
		write("vm.lifecycle."+v, "vm", nil, nil, "Read back domain state by UUID")
	}
	for _, op := range []string{"pause", "resume"} {
		write("storage.parity."+op, "host", nil, nil, "Same parity check and requested state read back from mdcmd")
	}
	actions = append(actions, storageMoverActions()...)
	actions = append(actions, storageTopologyActions()...)
	actions = append(actions, storageDiskAdminActions()...)
	actions = append(actions, storagePoolActions()...)
	read("storage.parity.history.get", "host", items(Object(props{"date": Str, "duration": Str, "speed": Str, "status": Str, "errors": Str, "action": Str, "size": Str}, "date", "duration", "speed", "status", "errors", "action", "size")), "Native parity history records, newest first")

	actions = append(actions, shareActions()...)
	for _, op := range []string{"pause", "resume", "force_stop"} {
		write("vm.lifecycle."+op, "vm", nil, nil, "Read back domain state by UUID")
	}
	write("vm.memory.update", "vm", props{"memory_mib": {Type: "integer", Minimum: 1, Maximum: 1 << 30}}, []string{"memory_mib"}, "Inactive libvirt definition with verified maximum memory in KiB")
	write("vm.vcpu.update", "vm", props{"vcpus": {Type: "integer", Minimum: 1, Maximum: 4096}}, []string{"vcpus"}, "Inactive libvirt definition with verified maximum vCPU count")
	actions = append(actions, vmManagementActions()...)
	read("vm.usage.get", "vm", Object(props{
		"cpu": Object(props{
			"time_ns":   Number,
			"user_ns":   Number,
			"system_ns": Number,
		}, "time_ns", "user_ns", "system_ns"),
		"balloon": Object(props{
			"current_kib":   Number,
			"maximum_kib":   Number,
			"rss_kib":       Number,
			"available_kib": Number,
			"unused_kib":    Number,
		}, "current_kib", "maximum_kib", "rss_kib", "available_kib", "unused_kib"),
		"block": {Type: "array", Items: &Schema{Type: "object", Properties: props{
			"index":       Number,
			"read_bytes":  Number,
			"write_bytes": Number,
		}, Required: []string{"index", "read_bytes", "write_bytes"}, Additional: boolPtr(false)}},
	}, "cpu", "balloon", "block"), "Scoped libvirt CPU nanoseconds, balloon KiB and block byte counters")
	write("vm.autostart.update", "vm", props{"enabled": Bool}, []string{"enabled"}, "Autostart setting read back from the same UUID")
	read("vm.list.get", "vm", names, "libvirt domain UUIDs")
	read("vm.vm.list", "host", names, "libvirt domain UUIDs for every domain")
	write("vm.snapshot.create", "vm", props{"name": name}, []string{"name"}, "Snapshot name read back from libvirt")
	read("vm.snapshot.list", "vm", names, "Snapshot names read from libvirt for the selected domain")
	write("vm.snapshot.revert", "snapshot", props{"name": name}, []string{"name"}, "Current snapshot and restored domain state read back from libvirt")
	write("vm.snapshot.delete", "snapshot", props{"name": name}, []string{"name"}, "Snapshot absence verified in the domain snapshot list")
	for _, v := range []string{"interfaces", "routes"} {
		read("network."+v+".get", "host", items(obj), "ip JSON records")
	}
	addNetworkWrites(write)
	read("network.interface_rules.get", "host", fields, "Saved physical NIC names and permanent MACs, current assignments, boot ID and pending reboot marker")
	read("network.settings.get", "host", fields, "Host settings")
	write("network.settings.update", "host", props{"hostname": pattern(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)}, []string{"hostname"}, "Saved hostname config digest")
	read("identity.registration.status", "host", Object(props{"state": pattern(RegistrationStatePattern)}, "state"), "Allowlisted Unraid registration state from the running emhttp registry")
	write("identity.registration.install_key", "host", props{"credential_ref": uuid}, []string{"credential_ref"}, "First registration or identical installed key, verified against the selected file and local registration state")
	roles := Schema{Type: "array", Items: &apiKeyRole, MaxItems: 4}
	permission := Object(props{"resource": apiKeyResource, "actions": array(apiKeyPermission, 8)}, "resource", "actions")
	permissions := Schema{Type: "array", Items: &permission, MaxItems: 32}
	keyMeta := Object(props{"id": uuid, "name": Str, "roles": roles, "permissions": permissions}, "id", "name", "roles", "permissions")
	read("identity.apikeys.list", "apikey", items(keyMeta), "Official key metadata without key values")
	for _, kind := range []string{"create", "update"} {
		target := "apikey"
		if kind == "create" {
			target = "apikey_name"
		}
		write("identity.apikeys."+kind, target, props{"roles": {Type: "array", Items: &delegatedKeyRole, MaxItems: 2}, "permissions": permissions}, []string{"roles", "permissions"}, "Official key metadata read back with exact requested grants")
	}
	write("identity.apikeys.delete", "apikey", props{"confirm": Bool}, []string{"confirm"}, "Official key ID confirmed absent")
	write("identity.onboarding.complete", "host", nil, nil, "Onboarding state and current OS version verified against persistent tracker")
	read("identity.ssh_keys.get", "user", items(Str), "Fingerprints in the root account's persisted authorized_keys")
	write("identity.ssh_keys.update", "user", props{"sha256": pattern(`^[0-9a-f]{64}$`), "credential_ref": uuid, "clear": Bool}, []string{"sha256", "credential_ref", "clear"}, "Persisted root public key file digest after replacement")
	read("identity.account.status", "host", Object(props{"credential_configured": Bool, "observed_at": Str, "last_connection_status": pattern(`^(PRE_INIT|CONNECTING|CONNECTED|PING_FAILURE|ERROR_RETRYING)$`)}, "credential_configured"), "Configured Connect credential presence and last timestamped transport event")
	read("identity.users.get", "user", names, "Local accounts in the native WebUI user registry")
	description := pattern(`^[^&:"\p{Cc}]{0,64}$`)
	write("identity.users.create", "user", props{"credential_ref": uuid, "description": description}, []string{"credential_ref"}, "Verified persisted account and native credentials")
	write("identity.users.update", "user", props{"description": description, "avatar_ref": uuid, "reset_avatar": Bool}, nil, "Read back the persisted description and selected PNG avatar")
	write("identity.users.delete", "user", props{"confirm": Bool}, []string{"confirm"}, "Absence from live, persisted and WebUI records")
	write("identity.users.password.set", "user", props{"credential_ref": uuid}, []string{"credential_ref"}, "Credential verified against native account state")
	write("identity.share_access.update", "user", props{"shares": array(name, 63), "access": pattern(`^(read|write|none)$`)}, []string{"shares", "access"}, "One committed share configuration generation")
	write("identity.credential.set", "user", props{"credential_ref": uuid}, []string{"credential_ref"}, "Expiring write-only reference; secret supplied via /credentials")
	archiveState := pattern(`^(error|stale)$`)
	archiveDigest := pattern(`^[0-9a-f]{64}$`)
	read("software.plugins.nextboot.get", "plugin", items(Object(props{"id": Str, "version": Str, "sha256": archiveDigest}, "id", "version", "sha256")), "Plugin manifests staged in the native next-boot queue")
	write("software.plugin.download", "plugin", props{"target_version": pattern(`^[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9]+([.-][A-Za-z0-9]+)*)?$`)}, nil, "Approved manifest and dependency bytes staged for the selected OS version with the installed registration preserved")
	add("software.plugins.inactive.get", "read", "plugin", props{"state": archiveState}, []string{"state"}, items(Object(props{"id": Str, "state": archiveState, "sha256": archiveDigest}, "id", "state", "sha256")), "State, plugin IDs and digests in the selected native error or stale manifest directory")
	write("software.plugin.inactive.delete", "plugin", props{"state": archiveState, "sha256": archiveDigest, "confirm": Bool}, []string{"state", "sha256", "confirm"}, "Approved inactive manifest removed from the selected native archive with matching digest")
	read("software.plugins.get", "plugin", Object(props{"items": {Type: "array", Items: &Str}, "versions": obj}, "items", "versions"), "Installed plugin IDs and versions read from native registrations")
	read("software.plugin.list", "host", Object(props{"items": {Type: "array", Items: &Str}, "versions": obj}, "items", "versions"), "Installed plugin IDs and versions for every plugin")
	write("software.plugin.check_updates", "plugin", nil, nil, "Run the plugin manager to refresh the cached manifest and report installed and available versions and SHA-256")
	write("software.plugin.install_url", "plugin", props{"url": pattern(`^https://[^[:space:]]+$`)}, []string{"url"}, "Approved HTTPS source, pinned digest, installed registration and version")
	write("software.plugin.update", "plugin", nil, nil, "Newer checked manifest matched to administrator approval and registered version")
	write("software.plugin.install_language", "plugin", nil, nil, "Approved language XML and archive, registration and extracted payload digests")
	read("software.languages.get", "plugin", items(Object(props{"id": Str, "locale": Str, "version": Str, "source": Str}, "id", "locale", "version", "source")), "Installed language pack directories and native XML registrations")
	write("software.language.check_updates", "plugin", nil, nil, "Run the language manager to refresh the cached XML and report installed and available versions and SHA-256")
	write("software.language.update", "plugin", nil, nil, "Newer checked XML, approved ZIP, updated registration and extracted translation files")
	write("software.language.local.add", "plugin", nil, nil, "Local developer ZIP applied to the selected locale, merged translations and native developer registration verified")
	write("software.language.local.remove", "plugin", nil, nil, "Inactive developer language removed from runtime, native registration and caches")
	write("software.language.remove", "plugin", nil, nil, "Approved inactive language removed from the boot device, runtime directory, registration and native caches")
	write("software.plugin.reinstall", "plugin", props{"confirm": Bool}, []string{"confirm"}, "Explicit reinstallation of an approved plugin and replacement of its live native registration")
	actions = append(actions,
		softwareBatchAction("software.plugins.update_all", "Checked and approved updates to each selected plugin, with per-plugin registered version and digest"),
		softwareBatchAction("software.plugins.remove_selected", "Removed selected approved plugins, with per-plugin absence from flash and the live registration directory"),
	)
	write("software.os_update.refresh", "host", nil, nil, "Public release and eligibility fields from a fresh stock WebGUI check against the installed release and branch")
	write("software.os_update.apply", "host", nil, nil, "Staged boot release, then boot ID and installed version verified")
	write("software.os_rollback", "host", nil, nil, "Restored previous release, then boot ID and installed version verified")
	for _, v := range []string{"install", "remove"} {
		write("software.plugin."+v, "plugin", nil, nil, "Read back plugin registration against allowlisted local manifest")
	}
	add("software.community_apps.search", "read", "package", props{"query": pattern(`^[^[:cntrl:]]{0,128}$`)}, nil, items(Object(props{"id": Str, "name": Str, "kind": Str, "repo": Str, "source": Str, "author": Str, "language_pack": Str, "template_url": Str}, "id", "name", "kind", "repo", "source", "author")), "Entries from the installed Community Applications catalog")
	write("software.community_apps.install", "package", nil, nil, "Approved catalog package and registered plugin, installed language, or running DockerMan container")
	read("software.os_update.check", "host", fields, "Installed release and locally cached update status")
	actions = append(actions, flashBackupActions()...)
	actions = append(actions, ssoActions()...)
	actions = append(actions, ssoProviderActions()...)
	actions = append(actions, hardwareActions()...)
	hardwareFields := Object(props{"values": obj, "available": Bool, "reason": Str}, "values", "available")
	read("hardware.sensors.get", "host", Object(props{
		"items": {Type: "array", Items: &Schema{Type: "object", Properties: props{
			"chip":   Str,
			"sensor": Str,
			"value":  Number,
		}, Required: []string{"chip", "sensor", "value"}, Additional: boolPtr(false)}},
		"available": Bool,
		"reason":    Str,
	}, "items", "available"), "hwmon input readings")
	read("hardware.usb.get", "host", hardwareFields, "USB vendor/product identifiers")
	read("hardware.ups.get", "host", Object(props{"available": Bool, "reason": Str, "values": obj}, "available"), "upsc values or an unavailable reason")
	read("system.time.get", "host", Object(props{"time": Str}, "time"), "Local clock in RFC3339")
	write("system.time.set", "host", props{"time": Str}, []string{"time"}, "Observed clock after date -s")
	add("system.notifications.list", "read", "notification", props{"state": pattern("^(unread|archive)$")}, nil, notificationListSchema(), "Names and native record fields in the requested notification state")
	add("system.notifications.send", "external", "host", props{"message": pattern(`^[A-Za-z0-9][A-Za-z0-9 .,!?_-]{0,511}$`)}, []string{"message"}, obj, "Correlated recipient receipt after notifier acceptance")
	read("system.diagnostics.export", "host", Object(props{"id": Str, "filename": Str, "owner": Str, "target": Str, "action": Str, "expires": Str}, "id", "expires"), "Permission-bound diagnostic artifact")
	actions = append(actions, osPrepareAction(), osCancelAction())
	actions = append(actions, ignoredReleaseActions()...)
	return append(actions, systemManagementActions()...)
}
func collection(id string) bool {
	if id == IgnoredReleaseList {
		return true
	}
	if id == SSOProviders {
		return true
	}
	if id == "identity.apikeys.list" {
		return true
	}
	if id == "system.tasks.list" || id == "system.notifications.list" {
		return true
	}
	return slices.Contains([]string{"storage.disk.list.get", "shares.list.get", "vm.list.get", "identity.users.get", "software.plugins.get", "software.plugins.nextboot.get", "software.plugins.inactive.get", "software.languages.get", "software.community_apps.search"}, id)
}

// Named resources are qualified in grants so that a user and a share of the
// same name never confer authority on one another. Inputs use the native ID.
func (a Action) ValidScope(key string) bool {
	if ExternalVMSnapshot(a.ID) {
		kind, value, _ := strings.Cut(key, ":")
		id, member, compound := strings.Cut(value, "/")
		if !uuid.Valid(id) {
			return false
		}
		switch kind {
		case "vm":
			return !compound
		case "snapshot":
			return compound && externalVMName.Valid(member)
		case "vm-disk":
			return compound && externalVMDrive.Valid(member)
		}
		return false
	}
	if a.ID == IgnoredReleaseClear && key == "host" {
		return true
	}
	if ShareQueueDispatchAction(a.ID) {
		return key == "host" || (Action{Target: "share"}).ValidScope(key)
	}
	if a.Target == "disk-or-host" {
		return key == "host" || (Action{Target: "disk"}).ValidScope(key)
	}
	if a.ID == "identity.ssh_keys.update" || a.ID == "identity.ssh_keys.get" {
		return key == "user:root"
	}
	if SSOProviderWrite(a.ID) {
		return SSOProviderScope(key)
	}
	if isSSOSubjectAction(a.ID) {
		return key == "oidc:unraid.net"
	}
	if StoragePoolAction(a.ID) || a.ID == "storage.disk.settings.update" {
		kind, id, ok := strings.Cut(key, ":")
		if a.ID == PoolConvert || PoolScheduleAction(a.ID) {
			return ok && kind == "pool" && targetSchema(kind).Valid(id)
		}
		return ok && (kind == "pool" || kind == "disk") && targetSchema(kind).Valid(id)
	}
	if a.ID == "system.notifications.list" && key == "host" {
		return true
	}
	if strings.HasPrefix(a.ID, "docker.containers.") && a.ID != "docker.containers.rebuild_all" {
		return false
	}
	if a.dockerNamedResource() {
		return a.dockerScope(key)
	}
	if a.Target == "pci" {
		addr, ok := strings.CutPrefix(key, "pci:")
		return ok && pciAddress.Valid(addr)
	}
	if a.Target == "workload" {
		if name, ok := strings.CutPrefix(key, "template:"); ok {
			return dockerName.Valid(name)
		}
		return pinTarget.Valid(key)
	}
	if a.Target == "container" {
		if a.ID == "docker.container.update_image" {
			if name, ok := strings.CutPrefix(key, "network:"); ok {
				return validImageNetwork(name)
			}
		}
		// Tokens may grant a container as "container:<id>" or, for existing
		// integrations, as the bare 64-hex id. Both name the same resource.
		if id, ok := strings.CutPrefix(key, "container:"); ok {
			key = id
		}
		return pattern(`^[0-9a-f]{64}$`).Valid(key)
	}
	if a.Target == "host" {
		return key == "host"
	}
	if a.Target == "route" {
		v, ok := strings.CutPrefix(key, "route:")
		return ok && validNetworkPrefix(v)
	}
	if a.Target == "snapshot" {
		_, _, ok := ParseSnapshotKey(key)
		return ok
	}
	v, ok := strings.CutPrefix(key, a.Target+":")
	return ok && targetSchema(a.Target).Valid(v)
}
func boolPtr(b bool) *bool { return &b }

var arrayStateEnum = []string{
	"ARRAY_STATE_UNKNOWN", "ARRAY_STATE_STARTED", "ARRAY_STATE_STOPPED",
	"ARRAY_STATE_NEW_ARRAY", "ARRAY_STATE_STARTING", "ARRAY_STATE_STOPPING",
	"ARRAY_STATE_ERROR",
}

var fsStateEnum = []string{"FS_STATE_UNKNOWN", "FS_STATE_STARTED", "FS_STATE_STOPPED"}

func (a Action) domainTargets(m M) ([]string, error) {
	if a.ID == IgnoredReleaseClear {
		return ignoredReleaseClearTargets(m)
	}
	if v, ok := m["compression"].(float64); a.ID == "storage.flash.backup.create" && ok && v < 0 {
		return nil, errors.New("invalid compression level")
	}
	if StorageTopologyAction(a.ID) {
		return a.topologyTargets(m)
	}
	if a.ID == "system.tasks.clear" {
		var keys []string
		for _, v := range m["targets"].([]any) {
			key := "task:" + v.(string)
			if slices.Contains(keys, key) {
				return nil, errors.New("duplicate task")
			}
			keys = append(keys, key)
		}
		return keys, nil
	}
	if StoragePoolAction(a.ID) {
		return a.poolTargets(m)
	}
	if SSOProviderWrite(a.ID) {
		return ssoProviderTargets(a, m)
	}
	if isSSOSubjectAction(a.ID) {
		return ssoSubjectTargets(a, m)
	}
	if a.ID == "identity.apikeys.create" || a.ID == "identity.apikeys.update" {
		return apiKeyTargets(a, m)
	}
	if a.ID == "identity.apikeys.delete" && m["confirm"] != true {
		return nil, errors.New("confirmation required")
	}
	if a.Domain() == "network" {
		return a.networkTargets(m)
	}
	if a.Domain() == "shares" {
		return a.shareTargets(m)
	}
	bad := errors.New("invalid action input")
	switch a.ID {
	case "software.plugins.remove_selected":
		if m["confirm"] != true {
			return nil, bad
		}
		return softwareBatchTargets(m)
	case "software.plugin.inactive.delete":
		if m["confirm"] != true || strings.HasPrefix(strings.ToLower(m["target"].(string)), "unraidserver") {
			return nil, bad
		}
	case "software.plugin.download":
		if strings.HasPrefix(strings.ToLower(m["target"].(string)), "unraidserver") {
			return nil, bad
		}
	case "software.plugin.reinstall":
		if m["confirm"] != true {
			return nil, bad
		}
	case "software.plugins.update_all":
		return softwareBatchTargets(m)
	case "software.plugin.install_url":
		if !ValidPluginSourceURL(m["url"].(string), m["target"].(string)) {
			return nil, bad
		}
	case "software.plugin.install_language", "software.language.remove", "software.language.update", "software.language.check_updates", "software.language.local.add", "software.language.local.remove":
		if m["target"] == "lang-en_US" {
			return nil, bad
		}
	case "vm.console.open":
		if !ValidWebUIHost(m["webui_host"].(string)) {
			return nil, bad
		}
	case "vm.settings.update":
		if len(m) == 0 || len(m) == 1 && m["target"] != nil {
			return nil, bad
		}
	case "vm.virtio.remove", "vm.external_snapshot.create", "vm.external_snapshot.revert", "vm.external_snapshot.remove", "vm.delete", "vm.template.delete", "vm.lifecycle.reset":
		if m["confirm"] != true {
			return nil, bad
		}
	case "vm.boot_order.update":
		seen := map[string]bool{}
		for _, v := range m["order"].([]any) {
			dev := v.(string)
			if seen[dev] {
				return nil, bad
			}
			seen[dev] = true
		}
	case "identity.users.update":
		_, desc := m["description"]
		_, avatar := m["avatar_ref"]
		reset, hasReset := m["reset_avatar"].(bool)
		if !(desc || avatar || reset) || hasReset && (!reset || avatar) {
			return nil, bad
		}
	case "identity.ssh_keys.get", "identity.ssh_keys.update":
		if m["target"] != "root" {
			return nil, bad
		}
		if a.ID == "identity.ssh_keys.update" {
			return []string{"user:root", "ssh_keyset:" + m["sha256"].(string)}, nil
		}
	case "identity.users.delete":
		if m["target"] == "root" || m["confirm"] != true {
			return nil, bad
		}
	case "identity.users.create":
		if m["target"] == "root" {
			return nil, bad
		}
	case "hardware.cpu.pinning.update":
		target := m["target"].(string)
		if m["recreate"] != nil || m["template"] != nil {
			name, ok := m["template"].(string)
			if !ok || m["recreate"] != true || m["cpus"] != "" || strings.HasPrefix(target, "vm:") {
				return nil, bad
			}
			return []string{target, "template:" + name}, nil
		}
		return []string{target}, nil
	case "hardware.pci.vfio.update":
		if members, ok := m["members"].([]any); ok {
			keys := make([]string, 0, len(members))
			for _, member := range members {
				key := "pci:" + member.(string)
				if slices.Contains(keys, key) {
					return nil, bad
				}
				keys = append(keys, key)
			}
			if !slices.Contains(keys, "pci:"+m["target"].(string)) {
				return nil, bad
			}
			slices.Sort(keys)
			return keys, nil
		}
	case "hardware.sriov.update":
		if count, ok := m["count"].(float64); ok && count < 0 {
			return nil, bad
		}
	case "hardware.ups.config.update":
		if len(m) == 0 || (len(m) == 1 && m["target"] != nil) {
			return nil, bad
		}
	case "storage.newperms.apply":
		if m["confirm"] != true {
			return nil, bad
		}
	case "storage.parity.schedule.update", "storage.trim.settings.update":
		if _, err := StorageScheduleForm(a.ID, m); err != nil {
			return nil, bad
		}
	case "storage.disk.settings.update":
		return diskSettingsTargets(m)
	case "storage.disk.settings.global.update", "storage.disk.smart.settings.update":
		if len(m) == 0 || len(m) == 1 && m["target"] != nil {
			return nil, bad
		}
		if a.ID == "storage.disk.smart.settings.update" {
			key, _ := m["target"].(string)
			if key == "" {
				key = "host"
			}
			if key == "host" {
				for _, k := range []string{"smPort1", "smPort2", "smPort3", "smDevice", "hotTemp", "maxTemp", "smGlue"} {
					if _, ok := m[k]; ok {
						return nil, bad
					}
				}
				if m["smType"] == " " {
					return nil, bad
				}
			}
			if !a.ValidScope(key) {
				return nil, bad
			}
			return []string{key}, nil
		}
	case "storage.mover.settings.update":
		if len(m) == 0 || len(m) == 1 && m["target"] != nil {
			return nil, bad
		}
	case "system.time.set":
		if _, e := time.Parse(time.RFC3339, m["time"].(string)); e != nil {
			return nil, bad
		}
	}
	if err := validateSystemInput(a.ID, m); err != nil {
		return nil, err
	}
	t, ok := m["target"].(string)
	if a.ID == "system.notifications.list" && (!ok || t == "host") {
		return []string{"host"}, nil
	}
	if collection(a.ID) && !ok {
		return []string{"*"}, nil
	}
	if a.Target == "host" {
		return []string{"host"}, nil
	}
	if a.Target == "snapshot" {
		return []string{SnapshotKey(t, m["name"].(string))}, nil
	}
	keys := []string{a.Target + ":" + t}
	switch a.ID {
	case "vm.external_snapshot.create", "vm.external_snapshot.revert", "vm.external_snapshot.remove":
		keys = append(keys, SnapshotKey(t, m["name"].(string)))
		if branch, ok := m["branch"].(string); ok {
			key := SnapshotKey(t, branch)
			if slices.Contains(keys, key) {
				return nil, bad
			}
			keys = append(keys, key)
		}
		drives, err := VMExternalDrives(m)
		if err != nil {
			return nil, err
		}
		for _, drive := range drives {
			keys = append(keys, "vm-disk:"+t+"/"+drive)
		}
		if newer, ok := m["newer"].([]any); ok {
			for _, v := range newer {
				k := SnapshotKey(t, v.(string))
				if slices.Contains(keys, k) {
					return nil, bad
				}
				keys = append(keys, k)
			}
		}
	case "vm.virtio.select":
		keys = append(keys, "host")
	case "vm.disk.create", "vm.disk.resize", "vm.disk.detach":
		keys = append(keys, "vm-disk:"+t+"/"+m["drive"].(string))
	case "vm.clone":
		if m["new_uuid"] == t {
			return nil, bad
		}
		keys = append(keys, "vm:"+m["new_uuid"].(string))
	case "vm.template.save":
		keys = append(keys, "vm-template:"+m["name"].(string))
	case "vm.usb.hotplug":
		keys = append(keys, "usb:"+m["port"].(string))
	}
	if a.ID == "vm.cdrom.change" {
		if iso, ok := m["iso"].(string); ok {
			keys = append(keys, "vm-media:"+iso)
		}
	}
	if a.ID == "identity.share_access.update" {
		for _, v := range m["shares"].([]any) {
			key := "share:" + v.(string)
			if slices.Contains(keys, key) {
				return nil, bad
			}
			keys = append(keys, key)
		}
	}
	return keys, nil
}
