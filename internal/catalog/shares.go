package catalog

import (
	"errors"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode"
)

// ShareEdit.page allows 256 characters. Support Unicode text while keeping
// native line-oriented configuration delimiters outside the input language.
const ShareCommentValue = `[^\x00-\x1f\x7f-\x9f"\\\x24\x60]{0,256}`

func ShareQueueDispatchAction(id string) bool {
	return id == "shares.jobs.enqueue" || id == "shares.jobs.start"
}

func shareActions() []Action {
	type props = map[string]Schema
	var actions []Action
	add := func(id, effect, kind string, inputs props, required []string, out Schema, evidence string, deps ...string) {
		if inputs == nil {
			inputs = props{}
		}
		inputs["target"] = targetSchema(kind)
		if id == "shares.create" {
			inputs["target"] = pattern("^[A-Za-z]([A-Za-z0-9._-]{0,38}[A-Za-z0-9_-])?$")
		}
		if kind != "host" && !collection(id) {
			required = append(required, "target")
		}
		if effect != "read" {
			out = runSchema(Object(props{"ref": Str, "values": {Type: "object"}}, "ref"))
		}
		actions = append(actions, Action{ID: id, Effect: effect, Target: kind, Input: Object(inputs, required...), Output: out, Preflight: effect != "read", Evidence: evidence, Requires: deps})
	}
	names := Object(props{"items": {Type: "array", Items: &Str}}, "items")
	fields := Object(props{"values": {Type: "object"}}, "values")
	artifact := Object(props{"id": uuid, "owner": Str, "filename": Str, "target": Str, "action": Str, "expires": Str, "sha256": pattern("^[0-9a-f]{64}$"), "size": Number}, "id", "owner", "filename", "target", "action", "expires", "sha256", "size")
	boolString := pattern("^(yes|no)$")
	disks := pattern("^(disk[1-9][0-9]*(,disk[1-9][0-9]*)*)?$")
	pool := pattern("^([a-z][a-z0-9_-]{0,63})?$")
	security := pattern("^(public|secure|private)$")
	stored := props{"comment": pattern("^" + ShareCommentValue + "$"), "allocator": pattern("^(highwater|fillup|mostfree)$"), "split_level": pattern("^[0-5]?$"), "floor": pattern("^[0-9]{1,16}$"), "include": disks, "exclude": disks, "cache_policy": pattern("^(no|yes|only|prefer)$"), "cache_pool": pool, "cache_pool2": pool}
	create := maps.Clone(stored)
	create["cow"] = pattern("^(no|auto)$")
	edit := maps.Clone(stored)
	edit["export"] = pattern("^(yes|no|hidden)$")
	edit["security"] = security
	const boot = "/boot/config"
	const emhttp = "/var/local/emhttp"
	shareList := Object(map[string]Schema{"items": {Type: "array", Items: &Schema{
		Type: "object",
		Properties: map[string]Schema{
			"name": Str, "comment": Str, "export": Str, "security": Str,
			"exclusive": Str, "cow": Str,
		},
		Required: []string{"name", "comment", "export", "security", "exclusive", "cow"}, Additional: boolPtr(false),
	}}}, "items")
	add("shares.list.get", "read", "share", nil, nil, shareList, "Configured shares with export and policy state", boot)
	add("shares.share.list", "read", "host", nil, nil, shareList, "Configured shares with export and policy state for every share", boot)
	add("shares.config.get", "read", "share", nil, nil, fields, "Share placement and access configuration", boot)
	add("shares.config.update", "write", "share", edit, nil, Schema{}, "Changed share settings read back", emhttp, boot, "emcmd")
	add("shares.rename", "write", "share", props{"new_name": pattern("^[A-Za-z]([A-Za-z0-9._-]{0,38}[A-Za-z0-9_-])?$")}, []string{"new_name"}, Schema{}, "Old share absent and new share active with preserved settings", emhttp, boot, "emcmd")
	add("shares.create", "write", "share", create, nil, Schema{}, "New share present in native state and configuration", emhttp, boot, "emcmd")
	add("shares.delete", "write", "share", props{"confirm": Bool}, []string{"confirm"}, Schema{}, "Empty share and configuration absent after confirmed deletion", emhttp, boot, "emcmd")
	hash := pattern("^[0-9a-f]{64}$")
	job := Object(props{"id": hash, "operation": Str}, "id", "operation")
	queue := Object(props{"generation": hash, "items": {Type: "array", Items: &job}}, "generation", "items")
	add("shares.jobs.queue.get", "read", "host", nil, nil, queue, "Native file-manager queue generation and ordered job references", "file_manager")
	ordinaryUndo := props{"generation": hash, "job": hash, "confirm": Bool}
	typedUndo := maps.Clone(ordinaryUndo)
	typedUndo["operation"] = pattern("^mkdir$")
	typedUndo["share"] = targetSchema("share")
	typedUndo["path"] = Str
	add("shares.jobs.undo", "write", "host", maps.Clone(typedUndo), []string{"generation", "job", "confirm"}, Schema{}, "Native queue entry removed, or authorized managed directory stage retired", "file_manager")
	ordinaryUndo["target"], typedUndo["target"] = targetSchema("host"), targetSchema("host")
	actions[len(actions)-1].Input.OneOf = []Schema{
		Object(ordinaryUndo, "generation", "job", "confirm"),
		Object(typedUndo, "generation", "job", "confirm", "operation", "share", "path"),
	}
	addDispatch := func(id, effect, evidence string, start bool) {
		dispatch := props{"generation": hash, "operation": pattern("^(search|mkdir)$"), "pattern": Str, "share": targetSchema("share"), "source": pattern("^flash_config$"), "path": Str}
		required := []string{"generation", "operation"}
		if start {
			dispatch["job"] = hash
			required = append(required, "job")
		}
		add(id, effect, "host", dispatch, required, Schema{}, evidence, "file_manager")
		shape := func(operation string, fields ...string) Schema {
			p := props{"target": targetSchema("host"), "operation": pattern("^" + operation + "$"), "generation": hash}
			if start {
				p["job"] = hash
			}
			for _, field := range fields {
				p[field] = dispatch[field]
			}
			return Object(p, append(slices.Clone(required), fields...)...)
		}
		actions[len(actions)-1].Input.OneOf = []Schema{shape("search", "share", "pattern"), shape("search", "source", "pattern"), shape("mkdir", "share", "path")}
	}
	addDispatch("shares.jobs.enqueue", "write", "Search appended to the native queue or a directory creation staged in an idle, empty queue", false)
	addDispatch("shares.jobs.start", "exec", "Exact queue head searched or its authorized directory created with ownership and mode read back", true)
	add("shares.jobs.active.get", "read", "host", nil, nil, fields, "Current WebGUI file-manager job reference and cancellation eligibility", "file_manager")
	add("shares.jobs.cancel", "exec", "host", props{"job": pattern("^[0-9a-f]{64}$")}, []string{"job"}, Schema{}, "Termination of the pinned native file-manager process and release of that exact job", "file_manager")
	add("shares.files.list", "read", "share", props{"path": Str}, nil, names, "Entries beneath the opened share root", boot)
	add("shares.directory.create", "write", "share", props{"path": Str}, []string{"path"}, Schema{}, "New directory identity, owner and mode read back within the share", boot)
	search := Object(props{"items": {Type: "array", Items: &Str}, "truncated": Bool}, "items", "truncated")
	properties := Object(props{"files": Number, "directories": Number, "bytes": Number, "modified_at": Str, "locations": {Type: "array", Items: &Str}}, "files", "directories", "bytes", "modified_at", "locations")
	add("shares.files.properties.get", "read", "share", props{"paths": array(Str, 64)}, []string{"paths"}, properties, "Counts, logical bytes, most recent selection modification time and mounted disk locations", emhttp)
	add("shares.files.search", "read", "share", props{"path": Str, "pattern": Str, "limit": {Type: "integer", Minimum: 1, Maximum: 1000}}, []string{"pattern"}, search, "Relative paths matching a case-insensitive name pattern below the selected directory", boot)
	add("shares.file.read", "read", "share", props{"path": Str}, []string{"path"}, artifact, "Scoped download of at most 16 MiB, with SHA-256 and byte count", boot)
	add("shares.file.write", "write", "share", props{"path": Str, "artifact_id": uuid}, []string{"path", "artifact_id"}, Schema{}, "Uploaded artifact bytes atomically published and read back", boot)
	add("shares.file.delete", "write", "share", props{"path": Str, "confirm": Bool}, []string{"path", "confirm"}, Schema{}, "Requested path absent", boot)
	add("shares.file.copy", "exec", "share", props{"path": Str, "destination": Str, "destination_share": targetSchema("share"), "move": Bool}, []string{"path", "destination"}, Schema{}, "Copy or move within the authorized shares, with destination readback", boot)
	add("shares.file.rename", "write", "share", props{"path": Str, "destination": Str}, []string{"path", "destination"}, Schema{}, "New name present and old name absent in the same share", boot)
	ownership := Schema{Type: "integer", Maximum: 2147483647}
	add("shares.file.permissions.update", "write", "share", props{"path": Str, "mode": pattern("^[0-7]{3}$"), "uid": ownership, "gid": ownership, "recursive": Bool}, []string{"path"}, Schema{}, "Mode and ownership read back from the selected entry", boot)
	add("shares.global.settings.update", "write", "host", props{"disk_shares": pattern("^(yes|no|auto)$"), "user_shares": boolString, "exclusive": boolString, "hard_links": boolString, "direct_io": pattern("^(auto|0|1)$"), "max_files": pattern("^[1-9][0-9]{0,9}$"), "include": disks, "exclude": disks, "emptying": disks}, nil, Schema{}, "Requested global share values read back from emhttp and flash configuration", emhttp, boot, "emcmd")
	add("shares.smb.export.update", "write", "share", props{"export": pattern("^(yes|no|hidden|time_machine|time_machine_hidden)$"), "security": security, "case_sensitive": pattern("^(auto|yes|forced)$"), "volume_limit_mb": pattern("^[0-9]{0,12}$")}, nil, Schema{}, "Share export and security settings read back from emhttp, flash and Samba's parsed configuration", emhttp, boot, "emcmd", "testparm")
	add("shares.nfs.export.update", "write", "share", props{"export": boolString, "security": security, "host_rules": Str}, nil, Schema{}, "NFS export configuration and effective export table for the selected share", emhttp, boot, "emcmd", "exportfs")
	add("shares.cleanup", "write", "share", props{"confirm": Bool}, []string{"confirm"}, Schema{}, "Confirmed removal of the selected unused share configuration", emhttp, boot)
	add("shares.usage.compute", "exec", "share", nil, nil, Schema{}, "Measured usage by disk for the selected share", emhttp, boot)
	return actions
}

func (a Action) shareTargets(m M) ([]string, error) {
	bad := errors.New("invalid share input")
	id, _ := m["target"].(string)
	if a.ID == "shares.list.get" && id == "" {
		return []string{"*"}, nil
	}
	for _, k := range []string{"path", "destination"} {
		if p, ok := m[k].(string); ok && (!fs.ValidPath(p) || strings.ContainsAny(p, "\\\x00") || len(p) > 4096 || p == "." && a.ID != "shares.files.list" && a.ID != "shares.files.search") {
			return nil, bad
		}
	}
	if confirm, ok := m["confirm"].(bool); ok && !confirm {
		return nil, bad
	}
	switch a.ID {
	case "shares.config.update", "shares.smb.export.update", "shares.nfs.export.update", "shares.global.settings.update":
		count := len(m)
		if id != "" {
			count--
		}
		if count == 0 {
			return nil, bad
		}
		if rules, ok := m["host_rules"].(string); ok && (len(rules) > 4096 || strings.ContainsAny(rules, "\r\n\x00")) {
			return nil, bad
		}
	case "shares.jobs.enqueue", "shares.jobs.start", "shares.jobs.undo":
		if m["operation"] == "mkdir" {
			if !ValidShareQueueDirectoryPath(m["path"].(string)) {
				return nil, bad
			}
			return []string{"host", "share:" + m["share"].(string)}, nil
		}
		if a.ID == "shares.jobs.undo" {
			return []string{"host"}, nil
		}
		glob := m["pattern"].(string)
		if len(glob) == 0 || len(glob) > 128 || strings.Contains(glob, "/") || strings.IndexFunc(glob, unicode.IsControl) >= 0 {
			return nil, bad
		}
		share, shared := m["share"].(string)
		_, flash := m["source"].(string)
		if shared == flash {
			return nil, bad
		}
		if shared {
			return []string{"host", "share:" + share}, nil
		}
		return []string{"host"}, nil
	case "shares.rename":
		target := m["new_name"].(string)
		if strings.EqualFold(id, target) {
			return nil, bad
		}
		keys := []string{"share:" + id, "share:" + target}
		slices.Sort(keys)
		return keys, nil
	case "shares.files.properties.get":
		var seen []string
		for _, raw := range m["paths"].([]any) {
			p := raw.(string)
			if !fs.ValidPath(p) || strings.ContainsAny(p, "\\\x00") || len(p) > 4096 {
				return nil, bad
			}
			for _, v := range seen {
				if p == v || p == "." || v == "." || strings.HasPrefix(p, v+"/") || strings.HasPrefix(v, p+"/") {
					return nil, bad
				}
			}
			seen = append(seen, p)
		}
	case "shares.files.search":
		glob := m["pattern"].(string)
		if len(glob) == 0 || len(glob) > 255 || strings.ContainsAny(glob, "/\x00") {
			return nil, bad
		}
		if _, err := path.Match(glob, ""); err != nil {
			return nil, bad
		}
	case "shares.file.permissions.update":
		if m["uid"] == nil && m["gid"] == nil && m["mode"] == nil {
			return nil, bad
		}
		for _, k := range []string{"uid", "gid"} {
			if n, ok := m[k].(float64); ok && n < 0 {
				return nil, bad
			}
		}
	case "shares.file.copy", "shares.file.rename":
		dest, _ := m["destination_share"].(string)
		if dest != "" && dest != id {
			keys := []string{"share:" + id, "share:" + dest}
			slices.Sort(keys)
			return keys, nil
		}
		if m["path"] == m["destination"] {
			return nil, bad
		}
	}
	if a.Target == "host" {
		return []string{"host"}, nil
	}
	return []string{"share:" + id}, nil
}
