package adapters

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func (f FakeStorage) TopologyVersion(ctx context.Context, action string, in map[string]any) (string, error) {
	defer f.locked("topologyVersion")()
	grants, members, e := topologyRequest(action, in)
	if e != nil {
		return "", e
	}
	expect, ok := f.TopologyMembers[action]
	if !ok || !slices.Equal(expect, members) {
		return "", errTarget
	}
	versions := map[string]string{}
	for _, key := range grants {
		versions[key] = f.Versions[key]
	}
	return storageDigest([]any{action, versions, members, f.ArrayState}), nil
}
func (f FakeStorage) ChangeTopology(ctx context.Context, action string, in map[string]any, gen string) (Reference, error) {
	grants, members, e := topologyRequest(action, in)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	if e = authorize(ctx, action, grants...); e != nil {
		return Reference{}, e
	}
	defer f.locked("changeTopology")()
	versions := map[string]string{}
	for _, key := range grants {
		versions[key] = f.Versions[key]
	}
	if !slices.Equal(members, f.TopologyMembers[action]) || gen != storageDigest([]any{action, versions, members, f.ArrayState}) {
		return Reference{}, ErrNotApplied
	}
	for _, key := range grants {
		f.Versions[key] = disk.ID()
	}
	observed := map[string]string{"members": strings.Join(members, ",")}
	switch action {
	case "storage.array.new_config":
		f.ArrayState["mdState"] = "NEW_ARRAY"
		observed["md_state"] = "NEW_ARRAY"
	case "storage.array.maintenance_mode.start":
		f.ArrayState["startMode"] = "Maintenance"
		observed["start_mode"] = "Maintenance"
	case "storage.disk.format":
		observed["fs_state"] = "Mounted"
	case "storage.disk.clear", "storage.disk.rebuild.start":
		observed["state"] = "running"
	case "storage.disk.rebuild.cancel":
		observed["state"] = "inactive"
	case "storage.disk.wipe", "storage.pool.erase":
		observed["signatures"] = "0"
	case "storage.pool.create", "storage.pool.remove":
		observed["pool"] = in["target"].(string)
	default:
		id, _ := in["disk"].(string)
		if id == "" {
			id = in["target"].(string)
		}
		if strings.HasSuffix(action, ".unassign") {
			id = ""
		}
		observed["assigned_id"] = id
	}
	f.TopologyChanges[action] = maps.Clone(observed)
	return Reference{Ref: storageDigest(observed), Values: observed}, nil
}
