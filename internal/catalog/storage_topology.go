package catalog

import (
	"errors"
	"slices"
	"strings"
)

// The caller names all participating disk IDs. Native preflight independently
// enumerates the affected slots and rejects both omissions and extra IDs.
func StorageTopologyAction(id string) bool {
	switch id {
	case "storage.array.maintenance_mode.start", "storage.array.new_config", "storage.disk.slot.assign", "storage.disk.slot.unassign", "storage.disk.format", "storage.disk.clear", "storage.disk.rebuild.start", "storage.disk.rebuild.cancel", "storage.disk.wipe", "storage.pool.create", "storage.pool.remove", "storage.pool.erase", "storage.pool.disk.assign", "storage.pool.disk.unassign":
		return true
	}
	return false
}
func storageTopologyActions() []Action {
	type props = map[string]Schema
	pool := pattern("^[a-z]([a-z0-9._-]{0,38}[a-z_-])?$")
	slots := pattern("^(parity2?|disk[1-9][0-9]?)$")
	members := Schema{Type: "array", Items: &name, MaxItems: 240}
	var actions []Action
	add := func(id, kind string, fields props, req []string, ev string) {
		fields["confirm"] = Bool
		req = append(req, "confirm")
		fields["members"] = members
		req = append(req, "members")
		fields["target"] = targetSchema(kind)
		if kind == "pool" {
			fields["target"] = pool
		}
		if kind != "host" {
			req = append(req, "target")
		}
		a := Action{ID: id, Target: kind, Effect: "write", Preflight: true, Input: Object(fields, req...), Output: runSchema(Object(props{"ref": Str, "values": {Type: "object"}}, "ref", "values")), Requires: []string{"emcmd", "/var/local/emhttp"}, Evidence: ev}
		if id == "storage.disk.wipe" || id == "storage.pool.erase" {
			a.Requires = append(a.Requires, "lsblk", "wipefs")
		}
		targets := a.Output.Properties["targets"]
		targets.MaxItems = 242
		a.Output.Properties["targets"] = targets
		actions = append(actions, a)
	}
	add("storage.array.maintenance_mode.start", "host", props{}, nil, "Maintenance startMode, started array and all managed filesystems unmounted")
	add("storage.array.new_config", "host", props{"preserve_array": Bool, "preserve_pools": Bool}, []string{"preserve_array", "preserve_pools"}, "NEW_ARRAY, changed array metadata and the requested preservation of assignments")
	for _, verb := range []string{"assign", "unassign"} {
		add("storage.disk.slot."+verb, "disk", props{"slot": slots}, []string{"slot"}, "Stable disk ID and indexed array slot verified in emhttp")
		add("storage.pool.disk."+verb, "pool", props{"slot": {Type: "integer", Minimum: 1, Maximum: 240}, "disk": name}, []string{"slot", "disk"}, "Specified pool slot and assignment of each other member verified")
	}
	add("storage.disk.format", "disk", props{}, nil, "All eligible filesystem roots mounted for the same member devices after masked format")
	add("storage.disk.clear", "disk", props{}, nil, "Native clear started for the selected new data disk group")
	add("storage.disk.rebuild.start", "disk", props{}, nil, "Native data reconstruction active for the selected set")
	add("storage.disk.rebuild.cancel", "disk", props{}, nil, "Matching active reconstruction stopped")
	add("storage.disk.wipe", "disk", props{}, nil, "No filesystem or partition signatures on the verified, unmounted physical device")
	add("storage.pool.create", "pool", props{"slots": {Type: "integer", Minimum: 1, Maximum: 240}}, []string{"slots"}, "The requested number of empty slots in a new data pool")
	add("storage.pool.remove", "pool", props{}, nil, "Empty pool removed while neighboring assignments remain intact")
	add("storage.pool.erase", "pool", props{}, nil, "No signatures on any verified member of the offline pool")
	return actions
}

func (a Action) topologyTargets(m M) ([]string, error) {
	invalid := errors.New("invalid storage targets")
	if m["confirm"] != true {
		return nil, invalid
	}
	var grants []string
	t, _ := m["target"].(string)
	if a.Target == "host" {
		grants = []string{"host"}
	} else {
		grants = []string{a.Target + ":" + t}
	}
	switch a.ID {
	case "storage.disk.slot.assign", "storage.disk.slot.unassign":
		grants = append(grants, "slot:"+m["slot"].(string))
	}
	var ids []string
	for _, v := range m["members"].([]any) {
		id := v.(string)
		if slices.Contains(ids, id) {
			return nil, invalid
		}
		ids = append(ids, id)
	}
	if a.Target == "disk" && !slices.Contains(ids, t) {
		return nil, invalid
	}
	if disk, ok := m["disk"].(string); ok && !slices.Contains(ids, disk) {
		return nil, invalid
	}
	if strings.HasPrefix(a.ID, "storage.pool.") && strings.Contains(t, "..") {
		return nil, invalid
	}
	slices.Sort(ids)
	for _, id := range ids {
		k := "disk:" + id
		if !slices.Contains(grants, k) {
			grants = append(grants, k)
		}
	}
	return grants, nil
}
