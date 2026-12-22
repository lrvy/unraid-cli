package adapters

import (
	"errors"
	"io/fs"
	"runtime"
	"syscall"
	"unsafe"
)

// renameat2(RENAME_NOREPLACE) on the supported Unraid architecture, and
// renameatx_np(RENAME_EXCL) on the developer Mac. Both take directory fds.
func renameShareFile(src, dst fileEndpoint, exclusive bool) error {
	from, err := src.dir.Open(".")
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := dst.dir.Open(".")
	if err != nil {
		return err
	}
	defer to.Close()
	s, err := syscall.BytePtrFromString(src.name)
	if err != nil {
		return err
	}
	d, err := syscall.BytePtrFromString(dst.name)
	if err != nil {
		return err
	}
	var trap, flags uintptr
	switch {
	case runtime.GOOS == "linux" && runtime.GOARCH == "amd64":
		trap = 316
		if exclusive {
			flags = 1
		}
	case runtime.GOOS == "darwin":
		trap = 488
		if exclusive {
			flags = 4
		}
	default:
		return syscall.ENOTSUP
	}
	_, _, errno := syscall.Syscall6(trap, from.Fd(), uintptr(unsafe.Pointer(s)), to.Fd(), uintptr(unsafe.Pointer(d)), flags, 0)
	runtime.KeepAlive(from)
	runtime.KeepAlive(to)
	if errno == 0 || !exclusive || (errno != syscall.EINVAL && errno != syscall.EOPNOTSUPP) {
		return errno
	}
	// RENAME_NOREPLACE unsupported here (fuse.shfs returns EINVAL; measured on
	// the real Unraid host; linkat on shfs returns EPERM for directories, so
	// link+unlink is not an option). Fall back to a plain renameat2 with
	// flags=0 after confirming the destination does not exist. The check is
	// done through the destination Root with lstat, so the window is the same
	// one the callers already accept when they publish a new name.
	if _, lerr := dst.dir.Lstat(dst.name); lerr == nil {
		return syscall.EEXIST
	} else if !errors.Is(lerr, fs.ErrNotExist) {
		return lerr
	}
	_, _, perrno := syscall.Syscall6(trap, from.Fd(), uintptr(unsafe.Pointer(s)), to.Fd(), uintptr(unsafe.Pointer(d)), 0, 0)
	runtime.KeepAlive(from)
	runtime.KeepAlive(to)
	if perrno != 0 {
		return perrno
	}
	return nil
}
