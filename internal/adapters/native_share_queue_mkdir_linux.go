//go:build linux && amd64

package adapters

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// open_tree without AT_RECURSIVE clones the stage inode, excluding mounted
// descendants. Propagation is made private before the clone becomes visible.
func mountQueuedMkdir(source *os.File, dest string) (string, error) {
	const (
		openTree      = 428
		moveMount     = 429
		mountSetattr  = 442
		emptyPath     = 0x1000
		clone         = 1
		moveFromEmpty = 4
		moveToEmpty   = 0x40
		noSymFollow   = 0x200000
	)
	empty := byte(0)
	tree, _, errno := syscall.Syscall(openTree, source.Fd(), uintptr(unsafe.Pointer(&empty)), emptyPath|clone|syscall.O_CLOEXEC)
	runtime.KeepAlive(source)
	if errno != 0 {
		return "", errno
	}
	defer syscall.Close(int(tree))
	const required = syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC
	attr := [4]uint64{required | noSymFollow, 0, syscall.MS_PRIVATE, 0}
	_, _, errno = syscall.Syscall6(mountSetattr, tree, uintptr(unsafe.Pointer(&empty)), emptyPath, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if errno != 0 {
		return "", errno
	}
	target, err := os.OpenFile(dest, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer target.Close()
	// Attaching to a shared mount can propagate a new writable view into peer
	// namespaces even when the detached tree itself was made private.
	if err = queuedMkdirMountFlags(target, false); err != nil {
		return "", err
	}
	_, _, errno = syscall.Syscall6(moveMount, tree, uintptr(unsafe.Pointer(&empty)), target.Fd(), uintptr(unsafe.Pointer(&empty)), moveFromEmpty|moveToEmpty, 0)
	runtime.KeepAlive(&empty)
	if errno != 0 {
		return "", errno
	}

	// The destination was created under a root-private, unique job directory.
	// A failed ordinary rollback must be surfaced with a nonempty identity so
	// the caller preserves the job and does not remove the underlying stage.
	id, err := verifyQueuedMkdirMount(source, dest)
	if err != nil {
		if rollback := syscall.Unmount(dest, 0); rollback != nil {
			return "unverified", errors.Join(err, rollback)
		}
		return "", err
	}
	return id, nil
}

func verifyQueuedMkdirMount(source *os.File, dest string) (string, error) {
	fd, err := os.OpenFile(dest, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer fd.Close()
	created, err := source.Stat()
	if err != nil {
		return "", err
	}
	actual, err := fd.Stat()
	if err != nil || !os.SameFile(actual, created) {
		return "", errTarget
	}
	original, err := searchRootIdentity(source)
	if err != nil {
		return "", err
	}
	mounted, err := searchRootIdentity(fd)
	if err != nil || mounted == original {
		return "", errTarget
	}
	var flags syscall.Statfs_t
	if err = syscall.Fstatfs(int(fd.Fd()), &flags); err != nil {
		return "", err
	}
	const required = syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC
	if flags.Flags&syscall.MS_RDONLY != 0 || flags.Flags&required != required {
		return "", errTarget
	}
	if err = queuedMkdirMountFlags(fd, true); err != nil {
		return "", err
	}
	return mounted, nil
}

func unmountQueuedMkdir(path, id string) error {
	fd, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	current, err := searchRootIdentity(fd)
	if closeErr := fd.Close(); closeErr != nil {
		return closeErr
	}
	if err != nil || current != id {
		return errTarget
	}
	// Busy worker descriptors must prevent publication, even if the worker
	// removed its pid file or disappeared. A lazy detach would bypass this.
	return syscall.Unmount(path, 0)
}

// A root PHP process in another mount namespace or chroot can resolve the
// identical absolute worker path to a different filesystem. Require the same
// mount namespace and the same mount+inode for the filesystem root.
func queuedMkdirWorker() (string, error) {
	id, err := nativeSearchWorker()
	if err != nil {
		return "", err
	}
	ns, err := os.Stat("/proc/self/ns/mnt")
	if err != nil {
		return "", err
	}
	root, err := os.Open("/")
	if err != nil {
		return "", err
	}
	defer root.Close()
	selfRoot, err := searchRootIdentity(root)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return "", err
	}
	for _, ent := range entries {
		if _, err := strconv.ParseUint(ent.Name(), 10, 32); err != nil || !ent.IsDir() {
			continue
		}
		dir := filepath.Join("/proc", ent.Name())
		b, err := os.ReadFile(filepath.Join(dir, "stat"))
		if err != nil {
			continue
		}
		end := strings.LastIndexByte(string(b), ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(b[end+1:]))
		if len(fields) < 20 || storageDigest([]string{ent.Name(), fields[19]}) != id {
			continue
		}
		workerNS, err := os.Stat(filepath.Join(dir, "ns/mnt"))
		if err != nil || !os.SameFile(workerNS, ns) {
			return "", errTarget
		}
		workerRoot, err := os.Open(filepath.Join(dir, "root"))
		if err != nil {
			return "", err
		}
		got, err := searchRootIdentity(workerRoot)
		workerRoot.Close()
		if err != nil || got != selfRoot {
			return "", errTarget
		}
		return id, nil
	}
	return "", errTarget
}

func queuedMkdirMountFlags(f *os.File, attached bool) error {
	id, err := shareMountID(f)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		left, _, ok := strings.Cut(line, " - ")
		fields := strings.Fields(left)
		if !ok || len(fields) < 6 || fields[0] != strconv.FormatUint(id, 10) {
			continue
		}
		for _, flag := range fields[6:] {
			if strings.HasPrefix(flag, "shared:") || strings.HasPrefix(flag, "master:") || strings.HasPrefix(flag, "propagate_from:") {
				return errTarget
			}
		}
		if attached && !slices.Contains(strings.Split(fields[5], ","), "nosymfollow") {
			return errTarget
		}
		return nil
	}
	return errTarget
}
