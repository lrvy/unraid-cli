//go:build linux && amd64

package disk

import (
	"syscall"
	"unsafe"
)

// Exchange atomically publishes an entire directory generation. Unlike a
// sequence of renames plus rollback, observers never see a partial generation.
func Exchange(a, b string) error {
	ap, e := syscall.BytePtrFromString(a)
	if e != nil {
		return e
	}
	bp, e := syscall.BytePtrFromString(b)
	if e != nil {
		return e
	}
	const renameat2 = 316
	const cwd = ^uintptr(99)
	const exchange = 2
	_, _, errno := syscall.Syscall6(renameat2, cwd, uintptr(unsafe.Pointer(ap)), cwd, uintptr(unsafe.Pointer(bp)), exchange, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
