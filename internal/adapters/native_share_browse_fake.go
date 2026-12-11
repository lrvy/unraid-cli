package adapters

import (
	"context"
	"path"
	"slices"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func (f FakeShares) directoryVersion(id, relative string) (string, error) {
	p := simulatedEndpoint{id, relative}
	if !safe(id) || !fileRelative(relative) || f.Versions["share:"+id] == "" {
		return "", errTarget
	}
	if _, parentExists := f.Directories[p.parent()]; !parentExists {
		return "", errTarget
	}
	if _, exists := f.fileAt(p); exists {
		return "", errTarget
	}
	return storageDigest([]string{f.Versions["share:"+id], p.key(), "absent"}), nil
}

func (f FakeShares) DirectoryVersion(ctx context.Context, id, relative string) (string, error) {
	defer f.locked("version")()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return f.directoryVersion(id, relative)
}

func (f FakeShares) CreateDirectory(ctx context.Context, id, relative string) (Reference, error) {
	const action = "shares.directory.create"
	if err := authorize(ctx, action, "share:"+id); err != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.locked(action)()
	if _, err := f.directoryVersion(id, relative); err != nil || f.Fail["share:"+id] || ctx.Err() != nil {
		return Reference{}, ErrNotApplied
	}
	return f.createDirectory(id, relative)
}

// The caller holds the fake-state lock and has verified directoryVersion.
func (f FakeShares) createDirectory(id, relative string) (Reference, error) {
	p := simulatedEndpoint{id, relative}
	f.putEntry(p, simulatedShareFile{Mode: "777", UID: 99, GID: 100})
	f.Directories[p.key()] = []string{}
	created, exists := f.fileAt(p)
	children, isDir := f.Directories[p.key()]
	if !exists || !isDir || len(children) != 0 || created.Mode != "777" || created.UID != 99 || created.GID != 100 {
		return Reference{}, errTarget
	}
	f.Versions["share:"+id] = disk.ID()
	values := map[string]string{"state": "created", "mode": created.Mode, "uid": "99", "gid": "100"}
	return Reference{Ref: storageDigest([]any{f.Versions["share:"+id], p.key(), values}), Values: values}, nil
}

func (f FakeShares) SearchFiles(ctx context.Context, id, relative, pattern string, limit int) (ShareSearchResult, error) {
	defer f.locked("shares.files.search")()
	s, err := newShareSearch(pattern, limit)
	if err != nil {
		return ShareSearchResult{}, err
	}
	if !safe(id) || (relative != "." && !fileRelative(relative)) {
		return ShareSearchResult{}, errTarget
	}
	if _, exists := f.Directories[id+"/"+relative]; !exists {
		return ShareSearchResult{}, errTarget
	}
	var walk func(string) error
	walk = func(dir string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, name := range f.Directories[id+"/"+dir] {
			if !fileRelative(name) || path.Base(name) != name {
				continue
			}
			next := path.Join(dir, name)
			s.match(next, name)
			if s.result.Truncated {
				return nil
			}
			if _, isDir := f.Directories[id+"/"+next]; isDir {
				if err := walk(next); err != nil {
					return err
				}
				if s.result.Truncated {
					return nil
				}
			}
		}
		return nil
	}
	rootName := path.Base(relative)
	if relative == "." {
		rootName = id
	}
	s.match(relative, rootName)
	if err = walk(relative); err != nil {
		return ShareSearchResult{}, err
	}
	slices.Sort(s.result.Items)
	return s.result, nil
}
