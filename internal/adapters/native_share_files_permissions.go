package adapters

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"strconv"
	"syscall"
)

type sharePermissionState struct {
	Dev, Ino uint64
	Mode     fs.FileMode
	UID, GID int
}

func sharePermissionSnapshot(st fs.FileInfo) sharePermissionState {
	s := st.Sys().(*syscall.Stat_t)
	return sharePermissionState{uint64(s.Dev), s.Ino, st.Mode().Perm(), int(s.Uid), int(s.Gid)}
}

func (s sharePermissionState) values() map[string]string {
	return map[string]string{"mode": fmt.Sprintf("%03o", s.Mode), "uid": strconv.Itoa(s.UID), "gid": strconv.Itoa(s.GID)}
}

type sharePermissionChange struct {
	mode     *fs.FileMode
	uid, gid int
}

func requestedSharePermissions(r ShareFileChange) (sharePermissionChange, error) {
	c := sharePermissionChange{uid: -1, gid: -1}
	if r.Mode == "" && r.UID == nil && r.GID == nil {
		return c, errTarget
	}
	if r.Mode != "" {
		m, e := strconv.ParseUint(r.Mode, 8, 9)
		if e != nil || len(r.Mode) != 3 {
			return c, errTarget
		}
		v := fs.FileMode(m)
		c.mode = &v
	}
	if r.UID != nil {
		if *r.UID < 0 || uint64(*r.UID) > 2147483647 {
			return c, errTarget
		}
		c.uid = *r.UID
	}
	if r.GID != nil {
		if *r.GID < 0 || uint64(*r.GID) > 2147483647 {
			return c, errTarget
		}
		c.gid = *r.GID
	}
	return c, nil
}

func (c sharePermissionChange) wanted(s sharePermissionState) sharePermissionState {
	if c.uid != -1 {
		s.UID = c.uid
	}
	if c.gid != -1 {
		s.GID = c.gid
	}
	if c.mode != nil {
		s.Mode = *c.mode
	}
	return s
}

func (c sharePermissionChange) apply(f *os.File) error {
	if c.uid != -1 || c.gid != -1 {
		if err := f.Chown(c.uid, c.gid); err != nil {
			return err
		}
	}
	if c.mode != nil {
		return f.Chmod(*c.mode)
	}
	return nil
}

func (p fileEndpoint) permissions(ctx context.Context, r ShareFileChange) (Reference, error) {
	c, err := requestedSharePermissions(r)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if r.Recursive {
		return p.recursivePermissions(ctx, c)
	}
	f, before, err := p.open(true)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer f.Close()
	if err = c.apply(f); err != nil {
		return Reference{}, err
	}
	actual, err := p.info()
	if err != nil {
		return Reference{}, err
	}
	state := sharePermissionSnapshot(actual)
	if state != c.wanted(sharePermissionSnapshot(before)) {
		return Reference{}, errTarget
	}
	return Reference{Ref: hash(fileGeneration(actual)), Values: state.values()}, nil
}

func (p fileEndpoint) recursivePermissions(ctx context.Context, c sharePermissionChange) (Reference, error) {
	// Pin the pre-mutation inode and permission state for every relative name.
	// A replacement during traversal must never inherit a stale approved change.
	states := map[string]sharePermissionState{}
	err := visitShareTree(ctx, p, func(name string, _ fileEndpoint, _ *os.File, st fs.FileInfo) error {
		states[name] = sharePermissionSnapshot(st)
		return nil
	}, nil)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	err = visitShareTree(ctx, p, nil, func(name string, _ fileEndpoint, f *os.File, st fs.FileInfo) error {
		before, ok := states[name]
		if !ok || before != sharePermissionSnapshot(st) {
			return errTarget
		}
		return c.apply(f)
	})
	if err != nil {
		return Reference{}, err
	}
	verified := map[string]sharePermissionState{}
	err = visitShareTree(ctx, p, func(name string, _ fileEndpoint, _ *os.File, st fs.FileInfo) error {
		before, ok := states[name]
		actual := sharePermissionSnapshot(st)
		if !ok || c.wanted(before) != actual {
			return errTarget
		}
		verified[name] = actual
		return nil
	}, nil)
	if err != nil {
		return Reference{}, err
	}
	if len(verified) != len(states) {
		return Reference{}, errTarget
	}
	return recursivePermissionsResult(verified["."].values(), len(verified), storageDigest(verified)), nil
}

func recursivePermissionsResult(root map[string]string, count int, digest string) Reference {
	values := maps.Clone(root)
	values["entries"] = strconv.Itoa(count)
	values["state"] = "verified"
	return Reference{Ref: digest, Values: values}
}
