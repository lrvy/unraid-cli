package adapters

import (
	"bytes"
	"context"
	"errors"
	"github.com/lrvy/unraid-cli/internal/disk"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

func (n *NativeIdentity) Version(ctx context.Context, key string) (string, error) {
	if strings.HasPrefix(key, "share:") {
		return (NativeShares{}).Version(ctx, key)
	}
	return n.UserVersion(ctx, userUpdate, key)
}
func (n *NativeIdentity) Credential(ctx context.Context, user, secret string, seal SealCredential) (Reference, error) {
	if e := authorize(ctx, "identity.credential.set", "user:"+user); e != nil {
		return Reference{}, e
	}
	if _, e := n.Version(ctx, "user:"+user); e != nil || secret == "" {
		return Reference{}, errTarget
	}
	return seal(secret), nil
}
func accessConfig(data []byte, user, access string) ([]byte, error) {
	if !accountName.MatchString(user) || !slices.Contains([]string{"none", "read", "write"}, access) {
		return nil, errTarget
	}
	values := parseINI(string(data))[""]
	changes := map[string]string{}
	for k, mode := range map[string]string{"shareReadList": "read", "shareWriteList": "write"} {
		var users []string
		for _, u := range strings.Split(values[k], ",") {
			u = strings.TrimSpace(u)
			if u != "" && u != user {
				users = append(users, u)
			}
		}
		if mode == access {
			users = append(users, user)
		}
		changes[k] = strings.Join(users, ",")
	}
	return patch(data, changes)
}
func (n *NativeIdentity) ShareAccess(ctx context.Context, user string, shares []string, access string) (Reference, error) {
	keys := []string{"user:" + user}
	for _, id := range shares {
		keys = append(keys, "share:"+id)
	}
	if e := authorize(ctx, "identity.share_access.update", keys...); e != nil {
		return Reference{}, e
	}
	if _, e := n.Version(ctx, "user:"+user); e != nil {
		return Reference{}, e
	}
	return n.publishAccess(ctx, user, shares, access)
}

// Stage a complete sibling directory. Fail closed on unsupported filesystems,
// missing targets, symlinks, non-regular entries, or a changed source snapshot.
// fatDirectory reports the FAT magic of the filesystem holding path.
func fatDirectory(path string) bool {
	var fs syscall.Statfs_t
	if syscall.Statfs(path, &fs) != nil {
		return false
	}
	return fs.Type == 0x4d44
}

func commitAccess(dir, user string, shares []string, access string) (ref Reference, err error) {
	// Before the one publish syscall no target file has been changed. Errors
	// after publication (such as a parent fsync failure) remain ambiguous.
	published := false
	defer func() {
		if err != nil && !published {
			err = errors.Join(ErrNotApplied, err)
		}
	}()
	if len(shares) == 0 {
		return Reference{}, errTarget
	}
	updates := map[string]bool{}
	for _, id := range shares {
		if !safe(id) || updates[id+".cfg"] {
			return Reference{}, errTarget
		}
		updates[id+".cfg"] = true
	}
	sourceDir, e := os.Lstat(dir)
	if e != nil || !sourceDir.IsDir() {
		return Reference{}, errTarget
	}
	stage, e := os.MkdirTemp(filepath.Dir(dir), ".shares-")
	if e != nil {
		return Reference{}, e
	}
	defer os.RemoveAll(stage)
	entries, e := os.ReadDir(dir)
	if e != nil {
		return Reference{}, e
	}
	original := map[string][]byte{}
	originalInfo := map[string]os.FileInfo{}
	var versions []string
	changed := map[string]string{}
	for _, entry := range entries {
		file := entry.Name()
		b, e := regular(filepath.Join(dir, file))
		if e != nil {
			return Reference{}, e
		}
		info, e := entry.Info()
		if e != nil || !info.Mode().IsRegular() {
			return Reference{}, errTarget
		}
		original[file] = b
		originalInfo[file] = info
		source := filepath.Join(dir, file)
		destination := filepath.Join(stage, file)
		if !updates[file] {
			// Preserve the original inode, timestamps and extended attributes
			// whenever the boot filesystem supports hard links.
			if e = os.Link(source, destination); e == nil {
				continue
			}
			if !errors.Is(e, syscall.EPERM) && !errors.Is(e, syscall.EOPNOTSUPP) && !errors.Is(e, syscall.ENOSYS) {
				return Reference{}, e
			}
			// FAT boot media cannot link files and have no per-file xattrs.
			// Preserve the metadata FAT exposes; fail closed on other media
			// where copying would silently discard ACLs or extended attributes.
			const fatMagic = 0x4d44
			var filesystem syscall.Statfs_t
			if syscall.Statfs(source, &filesystem) != nil || filesystem.Type != fatMagic {
				return Reference{}, e
			}
		}
		changedFile := updates[file]
		if changedFile {
			b, e = accessConfig(b, user, access)
			if e != nil {
				return Reference{}, e
			}
			changed[file] = disk.Hash(b)
			versions = append(versions, file+":"+changed[file])
			delete(updates, file)
		}
		native, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return Reference{}, errTarget
		}
		if e = disk.WriteOwned(destination, b, info.Mode(), int(native.Uid), int(native.Gid)); e != nil {
			return Reference{}, e
		}
		if !changedFile {
			if e = os.Chtimes(destination, info.ModTime(), info.ModTime()); e != nil {
				return Reference{}, e
			}
		}
	}
	if len(updates) > 0 {
		return Reference{}, errTarget
	}
	entries, e = os.ReadDir(dir)
	if e != nil || len(entries) != len(original) {
		return Reference{}, errTarget
	}
	for _, f := range entries {
		b, e := regular(filepath.Join(dir, f.Name()))
		old, ok := original[f.Name()]
		now, statErr := f.Info()
		previous := originalInfo[f.Name()]
		if !ok || e != nil || statErr != nil || !os.SameFile(previous, now) || previous.Mode() != now.Mode() || !previous.ModTime().Equal(now.ModTime()) || !bytes.Equal(b, old) {
			return Reference{}, errTarget
		}
	}
	meta, ok := sourceDir.Sys().(*syscall.Stat_t)
	if !ok {
		return Reference{}, errTarget
	}
	if e = os.Chown(stage, int(meta.Uid), int(meta.Gid)); e != nil {
		return Reference{}, e
	}
	if e = os.Chmod(stage, sourceDir.Mode()); e != nil {
		return Reference{}, e
	}
	if e = disk.Exchange(dir, stage); e != nil {
		// FAT boot media cannot exchange two directories atomically. Fall back
		// to a guarded two-step swap; the readback below still verifies every
		// changed file, and a failed second rename restores the original.
		if !fatDirectory(filepath.Dir(dir)) {
			return Reference{}, e
		}
		old := dir + ".cli-old"
		_ = os.RemoveAll(old)
		if e = os.Rename(dir, old); e != nil {
			return Reference{}, e
		}
		if e = os.Rename(stage, dir); e != nil {
			_ = os.Rename(old, dir)
			return Reference{}, e
		}
		_ = os.RemoveAll(old)
	} 
	published = true
	parent, e := os.Open(filepath.Dir(dir))
	if e != nil {
		return Reference{}, e
	}
	defer parent.Close()
	if e = parent.Sync(); e != nil {
		return Reference{}, e
	}
	for file, want := range changed {
		b, e := regular(filepath.Join(dir, file))
		if e != nil || disk.Hash(b) != want {
			return Reference{}, errTarget
		}
	}
	return Reference{Ref: hash(strings.Join(versions, "\n"))}, nil
}

// CheckIdentityGrant also protects official GraphQL mutations dispatched by
// the same gateway as native writes.
func CheckIdentityGrant(ctx context.Context, action string, keys []string) error {
	if !strings.HasPrefix(action, "identity.") {
		return errTarget
	}
	return authorize(ctx, action, keys...)
}
