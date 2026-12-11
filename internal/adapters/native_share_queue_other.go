//go:build !linux

package adapters

import (
	"errors"
	"os"
)

func acquireShareQueueLease(*os.File) (shareQueueLease, error) {
	return nil, errors.New("native queue mutation requires a Linux kernel write lease")
}

func canMaskQueueRow(*os.File, queueUndoSpan) error {
	return errors.New("middle queue removal requires Linux tmpfs")
}
func maskQueueRow(*os.File, *os.File, queueUndoSpan) error { return errTarget }
