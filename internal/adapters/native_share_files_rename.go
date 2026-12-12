package adapters

import (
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
	if errno != 0 {
		return errno
	}
	return nil
}
