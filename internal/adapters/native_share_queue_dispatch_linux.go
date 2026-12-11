//go:build linux && amd64

package adapters

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// Clone only this mount, without descendants, from an already-open directory.
// Making it private prevents future mounts on the original tree from entering
// the worker view. The worker receives a normal absolute path to this clone.
func mountSearchRoot(source *os.File, dest string) error {
	const (
		sysOpenTree     = 428
		sysMoveMount    = 429
		sysMountSetattr = 442
		emptyPath       = 0x1000
		clone           = 1
		moveEmptySource = 0x4
		moveEmptyTarget = 0x40
		noSymFollow     = 0x200000
	)
	empty := byte(0)

	tree, _, e := syscall.Syscall(sysOpenTree, source.Fd(), uintptr(unsafe.Pointer(&empty)), emptyPath|clone|syscall.O_CLOEXEC)
	if e != 0 {
		return e
	}
	defer syscall.Close(int(tree))
	attr := [4]uint64{syscall.MS_RDONLY | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC | noSymFollow, 0, syscall.MS_PRIVATE, 0}
	_, _, e = syscall.Syscall6(sysMountSetattr, tree, uintptr(unsafe.Pointer(&empty)), emptyPath, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if e != 0 {
		return e
	}
	target, err := os.OpenFile(dest, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer target.Close()
	_, _, e = syscall.Syscall6(sysMoveMount, tree, uintptr(unsafe.Pointer(&empty)), target.Fd(), uintptr(unsafe.Pointer(&empty)), moveEmptySource|moveEmptyTarget, 0)
	if e != 0 {
		return e
	}
	// Validate the attached mount (the old directory fd still denotes the
	// covered mountpoint). On any mismatch detach before publishing a row.
	if err = verifySearchMount(source, dest); err != nil {
		if rollback := unmountSearchRoot(dest); rollback != nil {
			return errors.Join(err, rollback)
		}
		return err
	}
	return nil
}
func verifySearchMount(source *os.File, path string) error {
	attached, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer attached.Close()
	expected, e := source.Stat()
	if e != nil {
		return e
	}
	actual, e := attached.Stat()
	if e != nil || !os.SameFile(actual, expected) {
		return errTarget
	}
	sourceID, e := shareMountID(source)
	if e != nil {
		return e
	}
	destID, e := shareMountID(attached)
	if e != nil || destID == sourceID {
		return errTarget
	}
	var st syscall.Statfs_t
	if e = syscall.Fstatfs(int(attached.Fd()), &st); e != nil {
		return e
	}
	const required = syscall.MS_RDONLY | syscall.MS_NODEV | syscall.MS_NOEXEC | syscall.MS_NOSUID
	if st.Flags&required != required {
		return errTarget
	}
	return nil
}
func unmountSearchRoot(path string) error { return syscall.Unmount(path, syscall.MNT_DETACH) }
