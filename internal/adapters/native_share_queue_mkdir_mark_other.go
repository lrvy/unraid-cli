//go:build !linux

package adapters

import (
	"os"
	"syscall"
)

func queuedMkdirMark(*os.File, string) error { return syscall.ENOTSUP }

func queuedMkdirHasMark(*os.File, string) (bool, error) { return false, syscall.ENOTSUP }
