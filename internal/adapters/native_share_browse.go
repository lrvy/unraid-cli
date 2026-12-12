package adapters

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

type ShareSearchResult struct {
	Items     []string `json:"items"`
	Truncated bool     `json:"truncated"`
}

func (n NativeShares) DirectoryVersion(ctx context.Context, id, relative string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	p, err := shareFileEndpoint(filepath.Join(n.mountPath(), "user"), id, relative, n)
	if err != nil {
		return "", err
	}
	defer p.dir.Close()
	return p.absentVersion()
}

func (n NativeShares) CreateDirectory(ctx context.Context, id, relative string) (Reference, error) {
	if err := authorize(ctx, "shares.directory.create", "share:"+id); err != nil {
		return Reference{}, ErrNotApplied
	}
	if err := ctx.Err(); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	p, err := shareFileEndpoint(filepath.Join(n.mountPath(), "user"), id, relative, n)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer p.dir.Close()
	if _, err = p.dir.Lstat(p.name); !errors.Is(err, fs.ErrNotExist) {
		return Reference{}, ErrNotApplied
	}
	// Case 0 of Dynamix file_manager uses nobody:users with mode 0777.
	uid, gid := 99, 100
	if n.mountDir != "" && os.Geteuid() != 0 {
		uid, gid = os.Geteuid(), os.Getegid()
	}
	return publishShareDirectory(p, uid, gid)
}

func publishShareDirectory(p fileEndpoint, uid, gid int) (Reference, error) {
	// Set ownership and permissions under a private parent before atomically
	// making the new directory visible to concurrent share clients.
	tmp, closeStage, err := newShareStage(p.dir)
	if err != nil {
		return Reference{}, err
	}
	defer closeStage()
	const name = "new-directory"
	if err = tmp.Mkdir(name, 0700); err != nil {
		return Reference{}, err
	}
	defer tmp.Remove(name)
	f, err := tmp.Open(name)
	if err != nil {
		return Reference{}, err
	}
	defer f.Close()
	if err = f.Chown(uid, gid); err != nil {
		return Reference{}, err
	}
	if err = f.Chmod(0777); err != nil {
		return Reference{}, err
	}
	if err = f.Sync(); err != nil {
		return Reference{}, err
	}
	created, err := f.Stat()
	if err != nil {
		return Reference{}, err
	}
	if err = renameShareFile(fileEndpoint{tmp, name}, p, true); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return Reference{}, ErrNotApplied
		}
		return Reference{}, err
	}
	now, err := p.info()
	if err != nil || !now.IsDir() || !os.SameFile(created, now) {
		return Reference{}, errTarget
	}
	state := sharePermissionSnapshot(now)
	if state.UID != uid || state.GID != gid || state.Mode != 0777 {
		return Reference{}, errTarget
	}
	values := state.values()
	values["state"] = "created"
	return Reference{Ref: hash(fileGeneration(now)), Values: values}, nil
}

type shareSearch struct {
	pattern string
	limit   int
	result  ShareSearchResult
}

func newShareSearch(pattern string, limit int) (*shareSearch, error) {
	if limit < 1 || limit > 1000 || pattern == "" || len(pattern) > 255 || strings.ContainsAny(pattern, "/\x00") {
		return nil, errTarget
	}
	folded := strings.ToLower(pattern)
	if _, err := path.Match(folded, ""); err != nil {
		return nil, errTarget
	}
	return &shareSearch{pattern: folded, limit: limit, result: ShareSearchResult{Items: []string{}}}, nil
}

func (s *shareSearch) match(relative, baseName string) {
	match, _ := path.Match(s.pattern, strings.ToLower(baseName))
	if !match {
		return
	}
	if len(s.result.Items) == s.limit {
		s.result.Truncated = true
		return
	}
	s.result.Items = append(s.result.Items, relative)
}

// find -iname compares the basename and includes a matching start directory.
func (n NativeShares) SearchFiles(ctx context.Context, id, relative, pattern string, limit int) (ShareSearchResult, error) {
	search, err := newShareSearch(pattern, limit)
	if err != nil {
		return ShareSearchResult{}, err
	}
	dir, err := openShareDirectory(filepath.Join(n.mountPath(), "user"), id, relative, n)
	if err != nil {
		return ShareSearchResult{}, err
	}
	defer dir.Close()
	rootName := path.Base(relative)
	if relative == "." {
		rootName = id
	}
	search.match(relative, rootName)
	if err = search.walk(ctx, dir, relative); err != nil {
		return ShareSearchResult{}, err
	}
	slices.Sort(search.result.Items)
	return search.result, nil
}

func (s *shareSearch) walk(ctx context.Context, dir *os.Root, relative string) error {
	f, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		entries, readErr := f.ReadDir(128)
		for _, entry := range entries {
			name := entry.Name()
			if !fileRelative(name) {
				continue
			}
			next := path.Join(relative, name)
			s.match(next, name)
			if s.result.Truncated {
				return nil
			}
			if !entry.IsDir() {
				continue
			}
			if err = s.searchDirectory(ctx, dir, next, name); err != nil {
				return err
			}
			if s.result.Truncated {
				return nil
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

func (s *shareSearch) searchDirectory(ctx context.Context, parent *os.Root, relative, name string) error {
	info, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return nil
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return err
	}
	defer child.Close()
	opened, err := child.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return errTarget
	}
	if err = sameShareMount(parent, child); errors.Is(err, errShareMountBoundary) {
		return nil
	} else if err != nil {
		return err
	}
	return s.walk(ctx, child, relative)
}
