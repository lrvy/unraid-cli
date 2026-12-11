package adapters

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Tools > New Permissions applies nobody:users and copies the original
// owner's read/write bits to all classes. Directories always become 0777.
const newPermsAction = "storage.newperms.apply"

func newPermsMode(mode fs.FileMode, dir bool) fs.FileMode {
	if dir {
		return 0777
	}
	owner := mode.Perm() & 0600
	return owner | owner>>3 | owner>>6
}

func (n NativeStorage) newPermsReady() (string, error) {
	state, err := n.arrayStatus()
	if err != nil {
		return "", err
	}
	if state["fsState"] != "Started" {
		return "", errTarget
	}
	return storageDigest(selected(state, "fsState", "mdState", "sbEvents", "mdNumDisks")), nil
}

func newPermsRoot(parent, id string) (fileEndpoint, error) {
	if !safe(id) || !fileRelative(id) {
		return fileEndpoint{}, errTarget
	}
	root, err := openShareDirectory(parent, id, ".")
	return fileEndpoint{root, "."}, err
}

func (n NativeStorage) NewPermsVersion(ctx context.Context, key string) (string, error) {
	return n.newPermsVersionAt(ctx, "/mnt/user", key)
}

func (n NativeStorage) newPermsVersionAt(ctx context.Context, parent, key string) (string, error) {
	id, ok := strings.CutPrefix(key, "share:")
	if !ok || !safe(id) {
		return "", errTarget
	}
	array, err := n.newPermsReady()
	if err != nil {
		return "", err
	}
	root, err := newPermsRoot(parent, id)
	if err != nil {
		return "", err
	}
	defer root.dir.Close()
	v, err := shareTreeVersion(ctx, root)
	if err != nil {
		return "", err
	}
	return hash(array + ":" + v), nil
}

func (n NativeStorage) ApplyNewPerms(ctx context.Context, id string) (Reference, error) {
	if err := authorize(ctx, newPermsAction, "share:"+id); err != nil {
		return Reference{}, ErrNotApplied
	}
	if _, err := n.newPermsReady(); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	// Unraid documents these numeric identities on the New Permissions page.
	return applyNewPerms(ctx, "/mnt/user", id, 99, 100)
}

func (v newPermsCounts) values(uid, gid int) map[string]string {
	return map[string]string{"state": "verified", "uid": strconv.Itoa(uid), "gid": strconv.Itoa(gid), "files": strconv.Itoa(v.files), "directories": strconv.Itoa(v.dirs)}
}

type newPermsCounts struct{ files, dirs int }

func newPermsManifest(ctx context.Context, p fileEndpoint, uid, gid int, verify bool) (string, newPermsCounts, error) {
	h := sha256.New()
	var counts newPermsCounts
	err := visitShareTree(ctx, p, func(name string, _ fileEndpoint, _ *os.File, st fs.FileInfo) error {
		n := st.Sys().(*syscall.Stat_t)
		mode := newPermsMode(st.Mode(), st.IsDir())
		if verify && (int(n.Uid) != uid || int(n.Gid) != gid || st.Mode().Perm() != mode || st.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0) {
			return errTarget
		}
		fmt.Fprintf(h, "%q/%d/%d/%t/%03o/%d/%d\n", name, n.Dev, n.Ino, st.IsDir(), mode, uid, gid)
		if st.IsDir() {
			counts.dirs++
		} else {
			counts.files++
		}
		return nil
	}, nil)
	return fmt.Sprintf("%x", h.Sum(nil)), counts, err
}

// The upstream script invokes recursive chown and chmod using pathnames. Use
// pinned descriptors so a changing share cannot redirect a permission change
// to a symlink or hard-linked file in a sibling share.
func applyNewPerms(ctx context.Context, parent, id string, uid, gid int) (Reference, error) {
	if err := authorize(ctx, newPermsAction, "share:"+id); err != nil {
		return Reference{}, ErrNotApplied
	}
	p, err := newPermsRoot(parent, id)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer p.dir.Close()
	expected, counts, err := newPermsManifest(ctx, p, uid, gid, false)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	err = visitShareTree(ctx, p, nil, func(_ string, _ fileEndpoint, f *os.File, st fs.FileInfo) error {
		mode := newPermsMode(st.Mode(), st.IsDir())
		info := st.Sys().(*syscall.Stat_t)
		if int(info.Uid) != uid || int(info.Gid) != gid {
			if err := f.Chown(uid, gid); err != nil {
				return err
			}
		}
		if err := f.Chmod(mode); err != nil {
			return err
		}
		return f.Sync()
	})
	if err != nil {
		return Reference{}, err
	}
	actual, verified, err := newPermsManifest(ctx, p, uid, gid, true)
	if err != nil || actual != expected || counts != verified {
		return Reference{}, errTarget
	}
	return Reference{Ref: actual, Values: verified.values(uid, gid)}, nil
}
