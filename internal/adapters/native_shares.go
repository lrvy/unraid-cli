package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lrvy/unraid-cli/internal/disk"
)

type NativeShares struct {
	exclusiveChecks *exclusiveShareChecks
	stateDir        string
	configDir       string
	mountDir        string
	tool            nativeTool
}

const shareDir = "/boot/config/shares"

func (n NativeShares) sharePath(id string) (string, error) {
	if !safe(id) {
		return "", errTarget
	}
	return filepath.Join(n.configPath(), id+".cfg"), nil
}
func (n NativeShares) Version(ctx context.Context, key string) (string, error) {
	id, ok := strings.CutPrefix(key, "share:")
	if !ok {
		return "", errTarget
	}
	if !safe(id) {
		return "", errTarget
	}
	cfg, exists, err := n.savedShare(id)
	if err != nil {
		return "", err
	}
	if exists {
		return disk.Hash(cfg), nil
	}
	fields, err := n.Config(ctx, id)
	if err != nil {
		return "", err
	}
	state, err := json.Marshal(fields)
	return disk.Hash(state), err
}

func (n NativeShares) savedShare(id string) ([]byte, bool, error) {
	path, err := n.sharePath(id)
	if err != nil {
		return nil, false, err
	}
	entries, err := os.ReadDir(n.configPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	for _, e := range entries {
		if !strings.EqualFold(e.Name(), id+".cfg") {
			continue
		}
		if !e.Type().IsRegular() || e.Name() != id+".cfg" {
			return nil, false, errTarget
		}
		data, err := regular(path)
		return data, true, err
	}
	return nil, false, nil
}
func (n NativeShares) Names(ctx context.Context, id string) (List[string], error) {
	names := map[string]bool{}
	stored, err := listNames(n.configPath(), ".cfg", "")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return List[string]{}, err
	}
	for _, name := range stored.Items {
		names[name] = true
	}
	active, err := n.table("shares")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return List[string]{}, err
	}
	for name := range active {
		if safe(name) {
			names[name] = true
		}
	}
	if id != "" {
		if !names[id] {
			return List[string]{}, errTarget
		}
		return List[string]{[]string{id}}, nil
	}
	result := slices.AppendSeq([]string{}, maps.Keys(names))
	slices.Sort(result)
	return List[string]{result}, nil
}

// Unraid creates shares with default settings before a share-specific cfg
// exists. Also retain orphaned persisted settings for inspection and cleanup.
func (n NativeShares) Config(ctx context.Context, id string) (Fields, error) {
	data, saved, err := n.savedShare(id)
	if err != nil {
		return Fields{}, err
	}
	rows, err := n.table("shares")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Fields{}, err
	}
	active := rows[id] != nil
	if !saved && !active {
		return Fields{}, errTarget
	}
	cfg := parseINI(string(data))[""]
	out := map[string]string{"comment": "", "allocator": "", "export": "", "security": ""}
	switch rows[id]["exclusive"] {
	case "yes", "1":
		out["exclusive"] = "yes"
	case "no", "0":
		out["exclusive"] = "no"
	}
	groups := []struct {
		table  string
		fields map[string]shareSetting
	}{
		{"shares", placementSettings}, {"shares", map[string]shareSetting{"cow": creationCOW}}, {"sec", smbSettings}, {"sec_nfs", nfsSettings},
	}
	for _, group := range groups {
		var runtime map[string]string
		if active {
			if group.table == "shares" {
				runtime = rows[id]
			} else {
				table, e := n.table(group.table)
				if e != nil && !errors.Is(e, fs.ErrNotExist) {
					return Fields{}, e
				}
				runtime = table[id]
			}
		}
		for name, setting := range group.fields {
			value, ok := cfg[setting.form]
			if effective, exists := runtime[setting.state]; exists {
				value, ok = effective, true
			}
			if !ok {
				continue
			}
			if group.table == "sec_nfs" && name != "host_rules" {
				name = "nfs_" + name
			}
			if setting.form == "shareExport" || setting.form == "shareExportNFS" {
				for friendly, native := range exportCode {
					if value == native {
						value = friendly
						break
					}
				}
			}
			out[name] = value
		}
	}
	return Fields{out}, nil
}
func (n NativeShares) Update(ctx context.Context, id string, fields map[string]string) (Reference, error) {
	return n.ChangeShare(ctx, "shares.config.update", id, fields)
}
func (n NativeShares) Files(ctx context.Context, id, path string) (List[string], error) {
	out := List[string]{[]string{}}
	if _, e := n.Version(ctx, "share:"+id); e != nil {
		return out, e
	}
	return listShareDirectory(filepath.Join(n.mountPath(), "user"), id, path, n)
}
func shareFiles(parent, id, path string) (List[string], error) {
	return listShareDirectory(parent, id, path)
}
