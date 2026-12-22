package adapters

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

// swapIgnoredFallback serializes the three-step swap used when the filesystem
// does not support RENAME_EXCHANGE (fuse.shfs), so two concurrent swaps cannot
// interleave their temporary name.
var swapIgnoredFallback sync.Mutex

const ignoredName = "ignored.json"
const ignoredDir = "unraidcheck"

// softwareCacheEntry names one of the fixed native cache files under /tmp.
// Stock PHP and the plugin manager can change them outside the agent lock.
// Pin their directory and preserve metadata when replacing an existing entry.
type softwareCacheEntry struct {
	NativeSoftware
	directory string
	name      string
}

func (n NativeSoftware) ignoredCache() softwareCacheEntry {
	return softwareCacheEntry{n, ignoredDir, ignoredName}
}

func (n NativeSoftware) readIgnoredFile() (softwareCacheSnapshot, error) {
	return n.ignoredCache().read()
}

func (n NativeSoftware) commitIgnoredFile(before softwareCacheSnapshot, after []byte, remove bool) error {
	return n.ignoredCache().commit(before, after, remove)
}

type softwareCacheSnapshot struct {
	raw        []byte
	present    bool
	generation string
	parent     string
	// object omits ctime because the kernel updates it on rename.
	object string
}

func softwareCacheIdentity(st os.FileInfo) string {
	v := st.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d/%d/%d/%d/%d", v.Dev, v.Ino, v.Uid, v.Gid, st.Mode())
}

func (n softwareCacheEntry) owner() uint32 {
	if n.Root == "" {
		return 0
	}
	return uint32(os.Geteuid()) // Host scratch fixture.
}

func (n softwareCacheEntry) openTmp() (*os.Root, error) {
	p := n.path("/tmp")
	if resolved, err := filepath.EvalSymlinks(p); err != nil || resolved != p {
		return nil, errTarget
	}
	r, err := os.OpenRoot(p)
	if err != nil {
		return nil, err
	}
	st, err := r.Stat(".")
	if err != nil || st.Sys().(*syscall.Stat_t).Uid != n.owner() ||
		(st.Mode().Perm()&0022 != 0 && st.Mode()&os.ModeSticky == 0) {
		r.Close()
		return nil, errTarget
	}
	return r, nil
}

func (n softwareCacheEntry) parent(tmp *os.Root) (*os.Root, string, error) {
	t, err := tmp.Stat(".")
	if err != nil {
		return nil, "", err
	}
	key := softwareCacheIdentity(t)
	st, err := tmp.Lstat(n.directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil, key, nil
	}
	if err != nil || !st.IsDir() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != n.owner() {
		return nil, "", errTarget
	}
	dir, err := tmp.OpenRoot(n.directory)
	if err != nil {
		return nil, "", err
	}
	now, err := dir.Stat(".")
	if err != nil || !os.SameFile(st, now) || sameShareMount(tmp, dir) != nil {
		dir.Close()
		return nil, "", errTarget
	}
	return dir, key + "/" + softwareCacheIdentity(now), nil
}

func absentSoftwareCache(parent string) softwareCacheSnapshot {
	return softwareCacheSnapshot{parent: parent, generation: hash(parent + ":absent")}
}

func (n softwareCacheEntry) readAt(dir *os.Root, name, parent string) (softwareCacheSnapshot, error) {
	if dir == nil {
		return absentSoftwareCache(parent), nil
	}
	f, st, err := (fileEndpoint{dir, name}).open(false)
	if errors.Is(err, os.ErrNotExist) {
		return absentSoftwareCache(parent), nil
	}
	if err != nil {
		return softwareCacheSnapshot{}, err
	}
	defer f.Close()
	id := st.Sys().(*syscall.Stat_t)
	if id.Uid != n.owner() || st.Mode().Perm()&0022 != 0 || st.Size() > maxManifest {
		return softwareCacheSnapshot{}, errTarget
	}
	data, err := io.ReadAll(io.LimitReader(f, maxManifest+1))
	if err != nil || int64(len(data)) != st.Size() {
		return softwareCacheSnapshot{}, errTarget
	}
	attrs, err := nextbootAttrDigest(f)
	if err != nil {
		return softwareCacheSnapshot{}, err
	}
	last, err := dir.Lstat(name)
	if err != nil || fileGeneration(last) != fileGeneration(st) {
		return softwareCacheSnapshot{}, errTarget
	}
	object := fmt.Sprintf("%s/%d/%d/%s/%s", softwareCacheIdentity(st), st.ModTime().UnixNano(), id.Nlink, attrs, hash(string(data)))
	return softwareCacheSnapshot{raw: data, present: true, generation: hash(parent + ":" + object + ":" + shareFileCTime(id)), parent: parent, object: object}, nil
}

func (n softwareCacheEntry) read() (softwareCacheSnapshot, error) {
	tmp, err := n.openTmp()
	if err != nil {
		return softwareCacheSnapshot{}, err
	}
	defer tmp.Close()
	dir, key, err := n.parent(tmp)
	if err != nil {
		return softwareCacheSnapshot{}, err
	}
	if dir != nil {
		defer dir.Close()
	}
	res, err := n.readAt(dir, n.name, key)
	if err == nil {
		err = n.checkParent(key)
	}
	return res, err
}

func (n softwareCacheEntry) checkParent(key string) error {
	tmp, err := n.openTmp()
	if err != nil {
		return err
	}
	defer tmp.Close()
	dir, got, err := n.parent(tmp)
	if dir != nil {
		dir.Close()
	}
	if err != nil || got != key {
		return errTarget
	}
	return nil
}

func (n softwareCacheEntry) stageFile(dir, stage *os.Root, before softwareCacheSnapshot, data []byte) error {
	f, err := stage.OpenFile("new", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if before.present {
		origin, info, err := (fileEndpoint{dir, n.name}).open(false)
		if err != nil {
			return err
		}
		defer origin.Close()
		id := info.Sys().(*syscall.Stat_t)
		if err = f.Chown(int(id.Uid), int(id.Gid)); err != nil {
			return err
		}
		if err = f.Chmod(info.Mode()); err != nil {
			return err
		}
		if err = copyIgnoredAttrs(origin, f); err != nil {
			return err
		}
		st, err := f.Stat()
		if err != nil || st.Mode() != info.Mode() || st.Sys().(*syscall.Stat_t).Uid != id.Uid || st.Sys().(*syscall.Stat_t).Gid != id.Gid {
			return errTarget
		}
	} else if err := f.Chmod(0644); err != nil {
		return err
	}
	return f.Sync()
}

// Use directory descriptors for the two rename endpoints, including recovery
// after a native writer replaces a path. Linux and Darwin both use flag 2.
func swapIgnoredFiles(left, right fileEndpoint) error {
	from, err := left.dir.Open(".")
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := right.dir.Open(".")
	if err != nil {
		return err
	}
	defer to.Close()
	a, err := syscall.BytePtrFromString(left.name)
	if err != nil {
		return err
	}
	b, err := syscall.BytePtrFromString(right.name)
	if err != nil {
		return err
	}
	var trap uintptr
	switch {
	case runtime.GOOS == "linux" && runtime.GOARCH == "amd64":
		trap = 316 // renameat2(RENAME_EXCHANGE)
	case runtime.GOOS == "darwin":
		trap = 488 // renameatx_np(RENAME_SWAP)
	default:
		return syscall.ENOTSUP
	}
	_, _, errno := syscall.Syscall6(trap, from.Fd(), uintptr(unsafe.Pointer(a)), to.Fd(), uintptr(unsafe.Pointer(b)), 2, 0)
	runtime.KeepAlive(from)
	runtime.KeepAlive(to)
	if errno == 0 {
		return nil
	}
	if errno != syscall.EINVAL && errno != syscall.EOPNOTSUPP {
		return errno
	}
	// fuse.shfs (Unraid /mnt/user) rejects RENAME_EXCHANGE with EINVAL, and
	// there is no atomic swap primitive there. Fall back to a three-step swap
	// through a private temporary name; callers re-read both sides afterwards
	// and reject a mismatch (see the matches() checks around every caller).
	swapIgnoredFallback.Lock()
	defer swapIgnoredFallback.Unlock()
	tmp := left.name + ".cli-swap"
	_ = left.dir.Remove(tmp)
	rename := func(src *os.Root, s string, dst *os.Root, d string) error {
		ps, err := syscall.BytePtrFromString(s)
		if err != nil {
			return err
		}
		pd, err := syscall.BytePtrFromString(d)
		if err != nil {
			return err
		}
		fs, err := src.Open(".")
		if err != nil {
			return err
		}
		defer fs.Close()
		fd, err := dst.Open(".")
		if err != nil {
			return err
		}
		defer fd.Close()
		_, _, e := syscall.Syscall6(trap, fs.Fd(), uintptr(unsafe.Pointer(ps)), fd.Fd(), uintptr(unsafe.Pointer(pd)), 0, 0)
		runtime.KeepAlive(fs)
		runtime.KeepAlive(fd)
		if e != 0 {
			return e
		}
		return nil
	}
	if err := rename(right.dir, right.name, left.dir, tmp); err != nil {
		return err
	}
	if err := rename(left.dir, left.name, right.dir, right.name); err != nil {
		_ = rename(left.dir, tmp, right.dir, right.name)
		return err
	}
	if err := rename(left.dir, tmp, left.dir, left.name); err != nil {
		// Best effort: put the original left entry back where it was.
		_ = rename(right.dir, left.name, left.dir, left.name)
		_ = rename(left.dir, tmp, right.dir, right.name)
		return err
	}
	return nil
}

// Publish the first cache directory and its populated file together. A stock
// mkdir or a symlink placed under sticky /tmp wins without being overwritten.
func (n softwareCacheEntry) createParent(tmp *os.Root, before softwareCacheSnapshot, data []byte) error {
	stage, done, err := newShareStage(tmp)
	if err != nil {
		return ErrNotApplied
	}
	defer done()
	if err = stage.Mkdir("cache", 0700); err != nil {
		return ErrNotApplied
	}
	defer stage.Remove("cache")
	cache, err := stage.OpenRoot("cache")
	if err != nil {
		return ErrNotApplied
	}
	defer cache.Close()
	if err = n.stageFile(nil, cache, before, data); err != nil {
		_ = cache.Remove("new")
		return ErrNotApplied
	}
	if err = cache.Rename("new", n.name); err != nil {
		_ = cache.Remove("new")
		return ErrNotApplied
	}
	// PHP creates this directory and file using its normal 0022 umask.
	// The containing stage remains private until the entire cache is ready.
	if err = cache.Chmod(".", 0755); err != nil {
		_ = cache.Remove(n.name)
		return ErrNotApplied
	}
	prepared, err := n.readAt(cache, n.name, before.parent)
	if err != nil || !prepared.present || n.checkParent(before.parent) != nil {
		_ = cache.Remove(n.name)
		return ErrNotApplied
	}
	if err = renameShareFile(fileEndpoint{stage, "cache"}, fileEndpoint{tmp, n.directory}, true); err != nil {
		_ = cache.Remove(n.name)
		return ErrNotApplied
	}
	now, err := n.read()
	if err != nil || now.object != prepared.object {
		return errTarget
	}
	return nil
}

func (n softwareCacheEntry) commit(before softwareCacheSnapshot, after []byte, remove bool) error {
	if before.generation == "" || len(after) > maxManifest {
		return ErrNotApplied
	}
	tmp, err := n.openTmp()
	if err != nil {
		return ErrNotApplied
	}
	defer tmp.Close()
	dir, key, err := n.parent(tmp)
	if err != nil {
		return ErrNotApplied
	}
	if dir != nil {
		defer dir.Close()
	}
	if key != before.parent {
		return ErrNotApplied
	}
	if dir == nil {
		if before.present || before.generation != absentSoftwareCache(key).generation {
			return ErrNotApplied
		}
		if remove {
			return n.checkParent(key)
		}
		return n.createParent(tmp, before, after)
	}
	lock, err := dir.Open(".")
	if err != nil {
		return ErrNotApplied
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return ErrNotApplied
	}

	current, err := n.readAt(dir, n.name, key)
	if err != nil || current.generation != before.generation || n.checkParent(key) != nil {
		return ErrNotApplied
	}
	if remove && !before.present {
		return nil
	}
	stage, closeStage, err := newShareStage(dir)
	if err != nil {
		return ErrNotApplied
	}
	defer closeStage()
	// Remove only our unpublished candidate. Once an exchange has displaced
	// a native file, retain it on any ambiguous concurrent change.
	cleanup := !remove
	defer func() {
		if cleanup {
			_ = stage.Remove("new")
		}
	}()
	var candidate softwareCacheSnapshot
	if !remove {
		if err = n.stageFile(dir, stage, before, after); err != nil {
			return ErrNotApplied
		}
		candidate, err = n.readAt(stage, "new", key)
		if err != nil || !candidate.present {
			return ErrNotApplied
		}
	}
	leaseIntact := func() bool { return true }
	if before.present {
		guard, info, err := (fileEndpoint{dir, n.name}).open(false)
		if err != nil {
			return ErrNotApplied
		}
		defer guard.Close()
		leaseIntact, err = guardIgnoredWriter(guard)
		named, statErr := dir.Lstat(n.name)
		if err != nil || statErr != nil || !os.SameFile(info, named) {
			return ErrNotApplied
		}
	}
	current, err = n.readAt(dir, n.name, key)
	if err != nil || current.generation != before.generation || !leaseIntact() || n.checkParent(key) != nil {
		return ErrNotApplied
	}
	live, temp := fileEndpoint{dir, n.name}, fileEndpoint{stage, "new"}
	switch {
	case remove:
		err = renameShareFile(live, temp, true)
	case before.present:
		err = swapIgnoredFiles(temp, live)
	default:
		err = renameShareFile(temp, live, true)
	}
	if err != nil {
		return ErrNotApplied
	}
	cleanup = false
	if err = lock.Sync(); err != nil {
		return err
	}
	// A successful rename changes ctime. Verify the inode, content, mode,
	// ownership, attributes and mtime of what actually moved.
	now, nowErr := n.readAt(dir, n.name, key)
	liveMatches := nowErr == nil && now.present == candidate.present && now.object == candidate.object
	old, oldErr := n.readAt(stage, "new", key)
	oldMatches := oldErr == nil && old.present == before.present && old.object == before.object
	if !oldMatches || !liveMatches || !leaseIntact() || n.checkParent(key) != nil {
		// Never overwrite a raced-in live file on delete or initial create.
		if liveMatches && before.present {
			if remove {
				_ = renameShareFile(temp, live, true)
			} else {
				_ = swapIgnoredFiles(temp, live)
			}
		}
		return errTarget
	}
	if before.present {
		// Unlink the verified old inode before releasing the read lease.
		// All possible native names and any ambiguous displaced data survive
		// a failed removal.
		return stage.Remove("new")
	}
	return nil
}
