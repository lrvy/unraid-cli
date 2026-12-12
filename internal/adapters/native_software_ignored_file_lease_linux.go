package adapters

import (
	"os"
	"syscall"
)

// PHP uses file_put_contents without taking our directory flock. A read lease
// refuses publication while another process has the existing inode open for
// writing, and detects pending opens for write across the atomic rename.
func guardIgnoredWriter(f *os.File) (func() bool, error) {
	// Poll the kernel lease state. Use a harmless ignored notification rather
	// than delivering the default asynchronous I/O signal to the daemon.
	if _, e := queueFcntl(f, syscall.F_SETSIG, int(syscall.SIGWINCH)); e != nil {
		return nil, e
	}
	if _, e := queueFcntl(f, syscall.F_SETLEASE, syscall.F_RDLCK); e != nil {
		return nil, e
	}
	return func() bool {
		mode, e := queueFcntl(f, syscall.F_GETLEASE, 0)
		return e == nil && mode == syscall.F_RDLCK
	}, nil
}
