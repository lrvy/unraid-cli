//go:build !linux || !amd64

package adapters

import "syscall"

func openShareJobProcess(int) (shareJobProcess, error) { return nil, syscall.ENOTSUP }
