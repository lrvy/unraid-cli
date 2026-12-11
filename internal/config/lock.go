package config

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// WithLockedState serializes initialization and local administrative updates.
// The lock has its own stable inode because Save atomically replaces state.json.
// The callback must Save any changes before returning.
func WithLockedState(dir string, edit func(State) error) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "state.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close() // releases flock, including on callback failure
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return err
	}
	state, err := Load(dir)
	if errors.Is(err, os.ErrNotExist) {
		state = Default()
		err = Save(dir, state)
	}
	if err != nil {
		return err
	}
	return edit(state)
}
