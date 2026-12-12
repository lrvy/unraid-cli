//go:build linux && amd64

package adapters

import (
	"errors"
	"syscall"
)

type shareJobFD int

func openShareJobProcess(pid int) (shareJobProcess, error) {
	const pidfdOpen = 434
	fd, _, errno := syscall.Syscall(pidfdOpen, uintptr(pid), 0, 0)
	if errno != 0 {
		return nil, errno
	}
	return shareJobFD(fd), nil
}
func (fd shareJobFD) close() { _ = syscall.Close(int(fd)) }
func (fd shareJobFD) signal(sig syscall.Signal) error {
	const pidfdSendSignal = 424
	_, _, errno := syscall.Syscall6(pidfdSendSignal, uintptr(fd), uintptr(sig), 0, 0, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
func (fd shareJobFD) terminate() error { return fd.signal(syscall.SIGTERM) }
func (fd shareJobFD) exited() (bool, error) {
	err := fd.signal(0)
	if errors.Is(err, syscall.ESRCH) {
		return true, nil
	}
	return false, err
}
