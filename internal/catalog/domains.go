package catalog

import (
	"errors"
	"io/fs"
	"slices"
	"strings"
	"time"
)

var name = pattern(`^[A-Za-z0-9_][A-Za-z0-9_. -]{0,126}[A-Za-z0-9_]$|^[A-Za-z0-9_]$`)
var uuid = pattern(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func pattern(p string) Schema { return Schema{Type: "string", Pattern: p} }
func targetSchema(kind string) Schema {
	switch kind {
	case "host":
		return pattern(`^host$`)
	case "vm":
		return uuid
	case "user":
		return pattern(`^[a-z_][a-z0-9_-]{0,31}$`)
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
		p["target"] = targetSchema(kind)
		if kind != "host" && !collection(id) {
			req = append(req, "target")
		}
		if effect != "read" {
			if id == "identity.credential.set" {
				out = runSchema(Object(props{"ref": uuid, "expires_at": Str}, "ref", "expires_at"))
			} else {
				out = runSchema(ref)
			}
		}
		a := Action{ID: id, Effect: effect, Target: kind, Input: Object(p, req...), Output: out, Preflight: effect != "read", Evidence: evidence}
		switch id {
		case "vm.list.get", "vm.snapshot.create", "vm.lifecycle.start", "vm.lifecycle.stop":
			a.Requires = []string{"virsh"}
		case "storage.parity.start", "storage.parity.stop", "storage.parity.status":
			a.Requires = []string{"mdcmd"}
		case "storage.array.status.get", "network.settings.get", "system.notifications.list":
			a.Requires = []string{"/var/local/emhttp"}
		case "storage.disk.list.get":
			a.Requires = []string{"/var/local/emhttp", "smartctl"}
		case "storage.pool.maintenance.start", "storage.pool.maintenance.stop":
			a.Requires = []string{"/var/local/emhttp", "mdcmd"}
		case "software.plugin.install", "software.plugin.remove", "software.plugins.get":
			a.Requires = []string{"/boot/config/plugins"}
		}
		actions = append(actions, a)
	}
	read := func(id, kind string, out Schema, ev string) { add(id, "read", kind, nil, nil, out, ev) }
	write := func(id, kind string, p props, req []string, ev string) { add(id, "write", kind, p, req, obj, ev) }
	fields := Object(props{"values": obj}, "values")
	names := items(Str)
	read("storage.array.status.get", "host", fields, "Array state from emhttp")
	read("storage.disk.list.get", "disk", items(Object(props{"id": name, "device": Str, "smart": obj}, "id", "device", "smart")), "Stable disk ID and SMART report")
	for _, v := range []string{"start", "stop"} {
		write("storage.pool.maintenance."+v, "disk", nil, nil, "Native maintenance task ID")
		write("storage.parity."+v, "host", nil, nil, "Parity state read from mdcmd")
		write("vm.lifecycle."+v, "vm", nil, nil, "Read back domain state by UUID")
	}
	read("storage.parity.status", "host", fields, "mdcmd check status")
	read("shares.list.get", "share", names, "Names of configured shares")
	read("shares.config.get", "share", fields, "Allowed config fields")
	write("shares.config.update", "share", props{"comment": pattern(`^[A-Za-z0-9 .,/_-]{0,256}$`), "export": pattern(`^(yes|no|hidden)$`), "security": pattern(`^(public|secure|private)$`), "allocator": pattern(`^(highwater|fillup|mostfree)$`)}, nil, "Digest of saved config read back")
	add("shares.files.list", "read", "share", props{"path": Str}, nil, names, "Directory entries within the selected share")
	read("vm.list.get", "vm", names, "libvirt domain UUIDs")
	write("vm.snapshot.create", "vm", props{"name": name}, []string{"name"}, "Snapshot name read back from libvirt")
	for _, v := range []string{"interfaces", "routes"} {
		read("network."+v+".get", "host", items(obj), "ip JSON records")
	}
	read("network.settings.get", "host", fields, "Host settings")
	write("network.settings.update", "host", props{"hostname": pattern(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)}, []string{"hostname"}, "Saved hostname config digest")
	read("identity.users.get", "user", names, "Local passwd user names")
	write("identity.share_access.update", "user", props{"shares": array(name, 63), "access": pattern(`^(read|write|none)$`)}, []string{"shares", "access"}, "One committed share configuration generation")
	write("identity.credential.set", "user", props{"credential_ref": uuid}, []string{"credential_ref"}, "Expiring write-only reference; secret supplied via /credentials")
	read("software.plugins.get", "plugin", names, "Installed plugin IDs")
	for _, v := range []string{"install", "remove"} {
		write("software.plugin."+v, "plugin", nil, nil, "Read back plugin registration against allowlisted local manifest")
	}
	read("software.os_update.check", "host", fields, "Installed release and locally cached update status")
	read("hardware.sensors.get", "host", fields, "hwmon input readings")
	read("hardware.usb.get", "host", fields, "USB vendor/product identifiers")
	read("hardware.ups.get", "host", Object(props{"available": Bool, "reason": Str, "values": obj}, "available"), "upsc values or an unavailable reason")
	read("system.time.get", "host", Object(props{"time": Str}, "time"), "Local clock in RFC3339")
	write("system.time.set", "host", props{"time": Str}, []string{"time"}, "Observed clock after date -s")
	read("system.notifications.list", "host", names, "Local notification records")
	add("system.notifications.send", "external", "host", props{"message": pattern(`^[A-Za-z0-9][A-Za-z0-9 .,!?_-]{0,511}$`)}, []string{"message"}, obj, "Notifier acceptance reference (not proof of remote delivery)")
	read("system.diagnostics.export", "host", Object(props{"id": Str, "filename": Str, "owner": Str, "target": Str, "action": Str, "expires": Str}, "id", "expires"), "Permission-bound diagnostic artifact")
	return actions
}
func collection(id string) bool {
	return slices.Contains([]string{"storage.disk.list.get", "shares.list.get", "vm.list.get", "identity.users.get", "software.plugins.get"}, id)
}

// Named resources are qualified in grants so that a user and a share of the
// same name never confer authority on one another. Inputs use the native ID.
func (a Action) ValidScope(key string) bool {
	if a.Target == "container" {
		return pattern(`^[0-9a-f]{64}$`).Valid(key)
	}
	if a.Target == "host" {
		return key == "host"
	}
	v, ok := strings.CutPrefix(key, a.Target+":")
	return ok && targetSchema(a.Target).Valid(v)
}
func (a Action) domainTargets(m M) ([]string, error) {
	bad := errors.New("invalid action input")
	switch a.ID {
	case "system.time.set":
		if _, e := time.Parse(time.RFC3339, m["time"].(string)); e != nil {
			return nil, bad
		}
	case "shares.files.list":
		if p, ok := m["path"].(string); ok && (!fs.ValidPath(p) || strings.ContainsAny(p, "\\\x00")) {
			return nil, bad
		}
	case "shares.config.update":
		if len(m) < 2 {
			return nil, bad
		}
	}
	t, ok := m["target"].(string)
	if collection(a.ID) && !ok {
		return []string{"*"}, nil
	}
	if a.Target == "host" {
		return []string{"host"}, nil
	}
	keys := []string{a.Target + ":" + t}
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
