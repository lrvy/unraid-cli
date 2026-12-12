package adapters

import (
	"bytes"
	"context"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// In-memory file contents and metadata complement FakeState.Directories,
// which is also the source for shares.files.list.
type shareSimulation map[string]simulatedShareFile
type simulatedShareFile struct {
	Data     []byte
	Mode     string
	UID, GID int
}

func (f FakeShares) simulatedShareVersion(action, key string, fields map[string]string) (string, error) {
	state := f.ArrayState["mdState"]
	if action == "shares.global.settings.update" {
		if key != "host" || state != "STOPPED" || len(fields) == 0 {
			return "", errTarget
		}
		return storageDigest([]any{f.Versions[key], f.ArrayState}), nil
	}
	id, ok := strings.CutPrefix(key, "share:")
	if !ok || !safe(id) || state != "STARTED" {
		return "", errTarget
	}
	config, configured := f.Configs[id]
	entries, mounted := f.Directories[id+"/."]
	switch action {
	case "shares.create":
		if !shareCreateName.MatchString(id) || strings.HasSuffix(id, ".") || shareReserved(id, f.ArrayState, nil) || configured || mounted {
			return "", errTarget
		}
	case "shares.cleanup":
		if !configured || mounted {
			return "", errTarget
		}
	case "shares.delete":
		if !configured || !mounted || len(entries) > 0 {
			return "", errTarget
		}
	case "shares.config.update", "shares.smb.export.update", "shares.nfs.export.update", "shares.usage.compute":
		if !configured || !mounted {
			return "", errTarget
		}
	default:
		return "", errTarget
	}
	return storageDigest([]any{state, f.Versions[key], config, mounted, entries}), nil
}

func (f FakeShares) ShareConfigVersion(ctx context.Context, action, key string, fields map[string]string) (string, error) {
	defer f.locked("version")()
	return f.simulatedShareVersion(action, key, fields)
}

func (f FakeShares) ChangeShare(ctx context.Context, action, id string, fields map[string]string) (Reference, error) {
	key := "share:" + id
	if action == "shares.global.settings.update" {
		key = "host"
	}
	if e := authorize(ctx, action, key); e != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.locked(action)()
	if _, e := f.simulatedShareVersion(action, key, fields); e != nil || f.Fail[key] {
		return Reference{}, ErrNotApplied
	}
	switch action {
	case "shares.create":
		f.Configs[id] = map[string]string{}
		maps.Copy(f.Configs[id], fields)
		f.Directories[id+"/."] = []string{}
	case "shares.delete", "shares.cleanup":
		delete(f.Configs, id)
		delete(f.Access, id)
		delete(f.Versions, key)
		delete(f.Directories, id+"/.")
		return Reference{Ref: "removed:" + id}, nil
	case "shares.global.settings.update":
		maps.Copy(f.ArrayState, fields)
	case "shares.smb.export.update", "shares.nfs.export.update", "shares.config.update":
		for field, value := range fields {
			if action == "shares.nfs.export.update" && (field == "export" || field == "security") {
				field = "nfs_" + field
			}
			f.Configs[id][field] = value
		}
	default:
		return Reference{}, ErrNotApplied
	}
	f.Versions[key] = disk.ID()
	return Reference{Ref: f.Versions[key]}, nil
}

func (f FakeShares) ComputeUsage(ctx context.Context, id string) (Fields, error) {
	if e := authorize(ctx, "shares.usage.compute", "share:"+id); e != nil {
		return Fields{}, ErrNotApplied
	}
	defer f.locked("shares.usage.compute")()
	if _, e := f.simulatedShareVersion("shares.usage.compute", "share:"+id, nil); e != nil {
		return Fields{}, e
	}
	var n int64
	for p, file := range f.share {
		if strings.HasPrefix(p, id+"/") {
			n += int64(len(file.Data))
		}
	}
	size := strconv.FormatInt(n, 10)
	return Fields{map[string]string{"disk1": size, "disk.total": size}}, nil
}

type simulatedEndpoint struct {
	share, relative string
}

func (p simulatedEndpoint) key() string    { return p.share + "/" + p.relative }
func (p simulatedEndpoint) parent() string { return p.share + "/" + path.Dir(p.relative) }
func (p simulatedEndpoint) base() string   { return path.Base(p.relative) }

func (f FakeShares) fileAt(p simulatedEndpoint) (simulatedShareFile, bool) {
	if !slices.Contains(f.Directories[p.parent()], p.base()) {
		return simulatedShareFile{}, false
	}
	entry, ok := f.share[p.key()]
	if !ok {
		entry.Mode = "600"
	}
	return entry, true
}

func (f FakeShares) ReadFile(ctx context.Context, id, name string) (Diagnostic, error) {
	defer f.locked("shares.file.read")()
	p := simulatedEndpoint{id, name}
	entry, exists := f.fileAt(p)
	_, dir := f.Directories[p.key()]
	if !safe(id) || !fileRelative(name) || !exists || dir {
		return Diagnostic{}, errTarget
	}
	return Diagnostic{Filename: p.base(), Bytes: bytes.Clone(entry.Data)}, ctx.Err()
}

func (f FakeShares) simulatedFileVersion(key, action string, r ShareFileChange) (string, error) {
	if !fileRelative(r.Path) || !safe(r.Share) || !slices.Contains(r.keys(action), key) || f.Versions[key] == "" {
		return "", errTarget
	}
	version := []any{key, f.Versions[key]}
	if key == "share:"+r.Share {
		p := simulatedEndpoint{r.Share, r.Path}
		if _, ok := f.Directories[p.parent()]; !ok {
			return "", errTarget
		}
		entry, exists := f.fileAt(p)
		if !exists && action != "shares.file.write" {
			return "", errTarget
		}
		version = append(version, p.key(), exists, entry)
		if _, directory := f.Directories[p.key()]; directory {
			version = append(version, f.simulatedTree(p))
		}
	}
	if (action == "shares.file.copy" || action == "shares.file.rename") && key == "share:"+r.destinationShare() {
		if !fileRelative(r.Destination) || !safe(r.destinationShare()) {
			return "", errTarget
		}
		dst := simulatedEndpoint{r.destinationShare(), r.Destination}
		if _, ok := f.Directories[dst.parent()]; !ok {
			return "", errTarget
		}
		if _, exists := f.fileAt(dst); exists {
			return "", errTarget
		}
		version = append(version, dst.key())
	}
	return storageDigest(version), nil
}

func (f FakeShares) FileVersion(ctx context.Context, key, action string, r ShareFileChange) (string, error) {
	defer f.locked("version")()
	return f.simulatedFileVersion(key, action, r)
}

func (f FakeShares) putEntry(p simulatedEndpoint, e simulatedShareFile) {
	if f.share == nil {
		f.share = shareSimulation{}
	}
	f.share[p.key()] = e
	siblings := f.Directories[p.parent()]
	if !slices.Contains(siblings, p.base()) {
		siblings = append(siblings, p.base())
		slices.Sort(siblings)
		f.Directories[p.parent()] = siblings
	}
}
func (f FakeShares) removeEntry(p simulatedEndpoint) {
	delete(f.share, p.key())
	delete(f.Directories, p.key())
	f.Directories[p.parent()] = slices.DeleteFunc(f.Directories[p.parent()], func(s string) bool { return s == p.base() })
}

type simulatedShareTree struct {
	Directories map[string][]string
	Files       map[string]simulatedShareFile
}

func (f FakeShares) simulatedTree(p simulatedEndpoint) simulatedShareTree {
	tree := simulatedShareTree{Directories: map[string][]string{}, Files: map[string]simulatedShareFile{}}
	prefix := p.key() + "/"
	for key, entries := range f.Directories {
		if key == p.key() {
			tree.Directories[""] = slices.Clone(entries)
		} else if suffix, ok := strings.CutPrefix(key, prefix); ok {
			tree.Directories["/"+suffix] = slices.Clone(entries)
		}
	}
	for key, file := range f.share {
		if suffix, ok := strings.CutPrefix(key, prefix); ok {
			tree.Files["/"+suffix] = file
		}
	}
	return tree
}

// Collect relative subtree names before editing the maps. A move across
// shares updates the source and destination within the same fake-state lock.
func (f FakeShares) eraseTree(p simulatedEndpoint, tree simulatedShareTree) {
	for suffix := range tree.Directories {
		delete(f.Directories, p.key()+suffix)
	}
	for suffix := range tree.Files {
		delete(f.share, p.key()+suffix)
	}
	f.removeEntry(p)
}

func (f FakeShares) ChangeFile(ctx context.Context, action string, r ShareFileChange) (Reference, error) {
	keys := r.keys(action)
	if e := authorize(ctx, action, keys...); e != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.locked(action)()
	for _, key := range keys {
		if _, e := f.simulatedFileVersion(key, action, r); e != nil || f.Fail[key] {
			return Reference{}, ErrNotApplied
		}
	}
	p := simulatedEndpoint{r.Share, r.Path}
	file, exists := f.fileAt(p)
	_, directory := f.Directories[p.key()]
	var result Reference
	switch action {
	case "shares.file.delete":
		if directory {
			f.eraseTree(p, f.simulatedTree(p))
		} else {
			f.removeEntry(p)
		}
		result = Reference{Ref: hash("absent:" + p.relative), Values: map[string]string{"state": "absent"}}
	case "shares.file.write":
		if directory || len(r.Data) > shareArtifactLimit {
			return Reference{}, ErrNotApplied
		}
		if !exists {
			file.Mode = "600"
		}
		file.Data = bytes.Clone(r.Data)
		f.putEntry(p, file)
		result = simulatedFileDigest(file)
	case "shares.file.copy", "shares.file.rename":
		dst := simulatedEndpoint{r.destinationShare(), r.Destination}
		if action == "shares.file.rename" && dst.share != p.share {
			return Reference{}, ErrNotApplied
		}
		if strings.HasPrefix(dst.key(), p.key()+"/") {
			return Reference{}, ErrNotApplied
		}
		move := action == "shares.file.rename" || r.Move
		if directory {
			tree := f.simulatedTree(p)
			if move {
				f.eraseTree(p, tree)
			}
			f.putEntry(dst, file)
			for suffix, entries := range tree.Directories {
				f.Directories[dst.key()+suffix] = entries
			}
			for suffix, entry := range tree.Files {
				f.share[dst.key()+suffix] = entry
			}
			result = Reference{Ref: storageDigest(tree), Values: map[string]string{"state": "copied"}}
		} else {
			f.putEntry(dst, file)
			result = simulatedFileDigest(file)
			if move {
				f.removeEntry(p)
			}
		}
		if move {
			result.Values["state"] = "moved"
		}
	case "shares.file.permissions.update":
		ref, err := f.updateFilePermissions(p, r)
		if err != nil {
			return Reference{}, err
		}
		result = ref
	default:
		return Reference{}, ErrNotApplied
	}
	for _, key := range keys {
		f.Versions[key] = disk.ID()
	}
	return result, nil
}
func simulatedFileDigest(file simulatedShareFile) Reference {
	digest := disk.Hash(file.Data)
	return Reference{Ref: digest, Values: map[string]string{"sha256": digest, "size": strconv.Itoa(len(file.Data))}}
}

func (f FakeShares) updateFilePermissions(root simulatedEndpoint, r ShareFileChange) (Reference, error) {
	change, err := requestedSharePermissions(r)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	before := map[simulatedEndpoint]simulatedShareFile{}
	var collect func(simulatedEndpoint) error
	collect = func(p simulatedEndpoint) error {
		if _, seen := before[p]; seen {
			return errTarget
		}
		file, ok := f.fileAt(p)
		if !ok {
			return errTarget
		}
		before[p] = file
		if r.Recursive {
			for _, child := range f.Directories[p.key()] {
				if !fileRelative(child) || path.Base(child) != child {
					return errTarget
				}
				if err := collect(simulatedEndpoint{p.share, path.Join(p.relative, child)}); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err = collect(root); err != nil {
		return Reference{}, ErrNotApplied
	}
	verified := map[string]map[string]string{}
	for p, prior := range before {
		updated := prior
		if change.mode != nil {
			updated.Mode = r.Mode
		}
		if change.uid != -1 {
			updated.UID = change.uid
		}
		if change.gid != -1 {
			updated.GID = change.gid
		}
		f.putEntry(p, updated)
		got, ok := f.fileAt(p)
		if !ok || got.Mode != updated.Mode || got.UID != updated.UID || got.GID != updated.GID {
			return Reference{}, errTarget
		}
		verified[p.key()] = map[string]string{"mode": got.Mode, "uid": strconv.Itoa(got.UID), "gid": strconv.Itoa(got.GID)}
	}
	values := verified[root.key()]
	if !r.Recursive {
		return Reference{Ref: storageDigest(values), Values: values}, nil
	}
	return recursivePermissionsResult(values, len(verified), storageDigest(verified)), nil
}
