//go:build linux && amd64

package disk

import (
	"os"
	"sync"
	"syscall"
	"unsafe"
)

// exchangeFallback serializes the three-step swap taken when the filesystem
// rejects RENAME_EXCHANGE (fuse.shfs on Unraid).
var exchangeFallback sync.Mutex

// Exchange atomically publishes an entire directory generation. Unlike a
// sequence of renames plus rollback, observers never see a partial generation.
//
// fuse.shfs (Unraid /mnt/user) rejects RENAME_EXCHANGE with EINVAL and has no
// atomic swap primitive. There we degrade to a three-step swap through a
// private temporary name — the same trade-off native_identity.go already makes
// for FAT boot media — and let the callers' readback checks catch a mismatch.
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
	if errno == 0 {
		return nil
	}
	if errno != syscall.EINVAL && errno != syscall.EOPNOTSUPP {
		return errno
	}
	exchangeFallback.Lock()
	defer exchangeFallback.Unlock()
	tmp := a + ".cli-swap"
	_ = os.Remove(tmp)
	if e = os.Rename(b, tmp); e != nil {
		return e
	}
	if e = os.Rename(a, b); e != nil {
		_ = os.Rename(tmp, b)
		return e
	}
	if e = os.Rename(tmp, a); e != nil {
		_ = os.Rename(b, a)
		_ = os.Rename(tmp, b)
		return e
	}
	return nil
}
