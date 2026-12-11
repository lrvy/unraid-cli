package runs

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// The lock inode stays beside the durable receipt. Atomic replacement of the
// receipt cannot release another agent's lock. Process exit releases flock.
func (s Store) TryLease(id string) (*os.File, error) {
	dir := filepath.Join(s.Dir, "runs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, disk.Hash([]byte(id))+".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, err
	}
	return f, nil
}
