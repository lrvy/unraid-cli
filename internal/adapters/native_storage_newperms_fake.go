package adapters

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"strconv"
	"strings"
)

type simulatedPerms struct {
	Directory bool
	Mode      string
	UID, GID  int
}

func (f FakeStorage) newPermsEntries(id string) (map[string]simulatedPerms, error) {
	if !safe(id) || !fileRelative(id) || f.ArrayState["fsState"] != "Started" || f.Versions["share:"+id] == "" {
		return nil, errTarget
	}
	entries := map[string]simulatedPerms{}
	var visit func(string) error
	visit = func(rel string) error {
		key := id + "/" + rel
		raw := f.share[key]
		children, directory := f.Directories[key]
		if rel == "." && !directory {
			return errTarget
		}
		if _, duplicate := entries[key]; duplicate {
			return errTarget
		}
		mode := raw.Mode
		if mode == "" {
			if directory {
				mode = "700"
			} else {
				mode = "600"
			}
		}
		if _, err := strconv.ParseUint(mode, 8, 9); err != nil {
			return err
		}
		entries[key] = simulatedPerms{directory, mode, raw.UID, raw.GID}
		for _, name := range children {
			if !fileRelative(name) || name != path.Base(name) {
				return errTarget
			}
			if err := visit(path.Join(rel, name)); err != nil {
				return err
			}
		}
		return nil
	}
	err := visit(".")
	return entries, err
}

func (f FakeStorage) NewPermsVersion(ctx context.Context, key string) (string, error) {
	defer f.locked("version")()
	id, ok := strings.CutPrefix(key, "share:")
	if !ok {
		return "", errTarget
	}
	entries, err := f.newPermsEntries(id)
	if err != nil {
		return "", err
	}
	return storageDigest([]any{f.Versions[key], f.ArrayState["fsState"], entries}), ctx.Err()
}

func (f FakeStorage) ApplyNewPerms(ctx context.Context, id string) (Reference, error) {
	if err := authorize(ctx, newPermsAction, "share:"+id); err != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.locked(newPermsAction)()
	entries, err := f.newPermsEntries(id)
	if err != nil || f.Fail["share:"+id] || ctx.Err() != nil {
		return Reference{}, ErrNotApplied
	}
	if f.share == nil {
		f.share = shareSimulation{}
	}
	var counts newPermsCounts
	for key, v := range entries {
		if v.Directory {
			counts.dirs++
		} else {
			counts.files++
		}
		mode, _ := strconv.ParseUint(v.Mode, 8, 9)
		raw := f.share[key]
		raw.Mode = fmt.Sprintf("%03o", newPermsMode(fs.FileMode(mode), v.Directory))
		raw.UID, raw.GID = 99, 100
		f.share[key] = raw
		v.UID, v.GID, v.Mode = raw.UID, raw.GID, raw.Mode
		entries[key] = v
	}
	actual, err := f.newPermsEntries(id)
	if err != nil {
		return Reference{}, err
	}
	if !maps.Equal(actual, entries) {
		return Reference{}, errTarget
	}
	v := storageDigest(actual)
	f.Versions["share:"+id] = v
	return Reference{Ref: v, Values: counts.values(99, 100)}, nil
}
