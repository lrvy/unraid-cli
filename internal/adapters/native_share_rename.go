package adapters

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const shareRenameAction = "shares.rename"

func renameShareKeys(source, target string) []string {
	keys := []string{"share:" + source, "share:" + target}
	slices.Sort(keys)
	return keys
}

// Locate the data-bearing directory on each mounted array disk or pool.
// The user-share view can present one directory for several devices.
func (n NativeShares) renameLocations(id string, disks map[string]string) (map[string][2]uint64, error) {
	locations := map[string][2]uint64{}
	for disk := range shareStores(disks) {
		root, err := os.OpenRoot(filepath.Join(n.mountPath(), disk))
		if err != nil {
			return nil, err
		}
		info, err := root.Lstat(id)
		root.Close()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, errTarget
		}
		dev := info.Sys().(*syscall.Stat_t)
		locations[disk] = [2]uint64{uint64(dev.Dev), uint64(dev.Ino)}
	}
	return locations, nil
}

func (n NativeShares) renameState(ctx context.Context, key, source, target string) (shareEdit, map[string][2]uint64, error) {
	var p shareEdit
	if !safe(source) || strings.EqualFold(source, target) || !shareCreateName.MatchString(target) || strings.HasSuffix(target, ".") {
		return p, nil, errTarget
	}
	action, id := shareRenameAction, source
	switch key {
	case "share:" + source:
	case "share:" + target:
		action, id = "shares.create", target
	default:
		return p, nil, errTarget
	}
	p, err := n.planShare(ctx, action, key, nil)
	if err != nil {
		return p, nil, err
	}
	locations, err := n.renameLocations(id, p.disks)
	if err != nil || (len(locations) > 0) != (id == source) {
		return p, nil, errTarget
	}
	return p, locations, nil
}

func (n NativeShares) RenameVersion(ctx context.Context, key, source, target string) (string, error) {
	p, locations, err := n.renameState(ctx, key, source, target)
	if err != nil {
		return "", err
	}
	return storageDigest([]any{p.version, locations}), nil
}

func (n NativeShares) Rename(ctx context.Context, source, target string) (Reference, error) {
	keys := renameShareKeys(source, target)
	if err := authorize(ctx, shareRenameAction, keys...); err != nil {
		return Reference{}, ErrNotApplied
	}
	origin, locations, err := n.renameState(ctx, "share:"+source, source, target)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if _, _, err = n.renameState(ctx, "share:"+target, source, target); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	before, err := n.Config(ctx, source)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	shares, err := n.table("shares")
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	form, err := n.settingsForm("cmdEditShare", "shares", target, shares[source], placementSettings, nil, nil)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	form.values.Set("shareNameOrig", source)
	if _, err = n.tool.run(ctx, emcmd, form.values.Encode()); err != nil {
		return Reference{}, err
	}
	var digest string
	err = waitShareChange(ctx, func() bool {
		shares, err := n.table("shares")
		if err != nil {
			return false
		}
		var old, newShare shareEdit
		if n.shareState(source, &old, shares) != nil || old.active || old.directory || old.cfg != "" {
			return false
		}
		if n.shareState(target, &newShare, shares) != nil || !newShare.active || !newShare.directory {
			return false
		}
		remaining, err := n.renameLocations(source, origin.disks)
		if err != nil || len(remaining) > 0 {
			return false
		}
		moved, err := n.renameLocations(target, origin.disks)
		if err != nil || !maps.Equal(locations, moved) {
			return false
		}
		after, err := n.Config(ctx, target)
		if err != nil {
			return false
		}
		for k, v := range before.Values {
			if after.Values[k] != v {
				return false
			}
		}
		digest = storageDigest([]any{source, target, newShare.directoryIdentity, newShare.cfg, after.Values, moved})
		return true
	})
	if err != nil {
		return Reference{}, err
	}
	return Reference{Ref: digest, Values: map[string]string{"name": target, "previous": source}}, nil
}

func (f FakeShares) RenameVersion(ctx context.Context, key, source, target string) (string, error) {
	defer f.locked("version")()
	return f.renameVersion(key, source, target)
}

func (f FakeShares) renameVersion(key, source, target string) (string, error) {
	if strings.EqualFold(source, target) {
		return "", errTarget
	}
	switch key {
	case "share:" + source:
		return f.simulatedShareVersion("shares.config.update", key, nil)
	case "share:" + target:
		for name := range f.Configs {
			if strings.EqualFold(name, target) {
				return "", errTarget
			}
		}
		return f.simulatedShareVersion("shares.create", key, nil)
	}
	return "", errTarget
}

func (f FakeShares) Rename(ctx context.Context, source, target string) (Reference, error) {
	if authorize(ctx, shareRenameAction, renameShareKeys(source, target)...) != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.locked(shareRenameAction)()
	for _, key := range renameShareKeys(source, target) {
		if _, err := f.renameVersion(key, source, target); err != nil || f.Fail[key] {
			return Reference{}, ErrNotApplied
		}
	}
	f.Configs[target] = f.Configs[source]
	delete(f.Configs, source)
	if acl, ok := f.Access[source]; ok {
		f.Access[target] = acl
		delete(f.Access, source)
	}
	for _, k := range slices.Collect(maps.Keys(f.Directories)) {
		if suffix, ok := strings.CutPrefix(k, source+"/"); ok {
			f.Directories[target+"/"+suffix] = f.Directories[k]
			delete(f.Directories, k)
		}
	}
	for _, k := range slices.Collect(maps.Keys(f.share)) {
		if suffix, ok := strings.CutPrefix(k, source+"/"); ok {
			f.share[target+"/"+suffix] = f.share[k]
			delete(f.share, k)
		}
	}
	ref := storageDigest([]any{source, target, f.Versions["share:"+source], f.Configs[target]})
	delete(f.Versions, "share:"+source)
	f.Versions["share:"+target] = ref
	return Reference{Ref: ref, Values: map[string]string{"name": target, "previous": source}}, nil
}
