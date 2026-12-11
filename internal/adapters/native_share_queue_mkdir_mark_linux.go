//go:build linux

package adapters

import (
	"errors"
	"os"
	"regexp"
	"syscall"
	"unsafe"
)

var queuedMkdirNonce = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func queuedMkdirMark(fd *os.File, nonce string) error {
	_, err := queuedMkdirMarkAttr(fd, nonce, true)
	if err != nil && !errors.Is(err, syscall.EEXIST) {
		return err
	}
	match, err := queuedMkdirHasMark(fd, nonce)
	if err != nil {
		return err
	}
	if !match {
		return syscall.ENODATA
	}
	return fd.Sync()
}

// A missing attribute is a negative match. An existing, different value is a
// conflict, including when it is malformed. Preserve filesystem errors.
func queuedMkdirHasMark(fd *os.File, nonce string) (bool, error) {
	return queuedMkdirMarkAttr(fd, nonce, false)
}

func queuedMkdirMarkAttr(fd *os.File, nonce string, create bool) (bool, error) {
	if !queuedMkdirNonce.MatchString(nonce) {
		return false, syscall.EINVAL
	}
	info, err := fd.Stat()
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, syscall.ENOTDIR
	}
	conn, err := fd.SyscallConn()
	if err != nil {
		return false, err
	}
	const name = "trusted.unraid_cli.mkdir\x00"
	var data [36]byte
	var n uintptr
	var errno syscall.Errno
	err = conn.Control(func(raw uintptr) {
		if create {
			const xattrCreate = 1
			copy(data[:], nonce)
			_, _, errno = syscall.Syscall6(syscall.SYS_FSETXATTR, raw,
				uintptr(unsafe.Pointer(unsafe.StringData(name))), uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), xattrCreate, 0)
		} else {
			n, _, errno = syscall.Syscall6(syscall.SYS_FGETXATTR, raw,
				uintptr(unsafe.Pointer(unsafe.StringData(name))), uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 0, 0)
		}
	})
	if err != nil {
		return false, err
	}
	if !create {
		switch errno {
		case syscall.ENODATA:
			return false, nil
		case syscall.ERANGE:
			return false, syscall.EEXIST
		case 0:
			if n != uintptr(len(data)) || string(data[:]) != nonce {
				return false, syscall.EEXIST
			}
		}
	}
	if errno != 0 {
		return false, errno
	}
	return true, nil
}
