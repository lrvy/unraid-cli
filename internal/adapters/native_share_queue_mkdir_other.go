//go:build !linux || !amd64

package adapters

import (
	"os"
	"syscall"
)

func mountQueuedMkdir(*os.File, string) (string, error) { return "", syscall.ENOTSUP }
func unmountQueuedMkdir(string, string) error           { return syscall.ENOTSUP }

func queuedMkdirWorker() (string, error) { return "", syscall.ENOTSUP }
