package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func lockSearchSpool(dir string) (func(), error) {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

// ResumeQueuedSearches restarts anchor cleanup for existing jobs after an
// agent restart. Nothing is re-dispatched. The native worker owns execution.
func ResumeQueuedSearches(ctx context.Context) {
	go func() {
		s := nativeSearchSpool()
		quiet := map[string]bool{}
		for {
			s.sweep(ctx, quiet)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	}()
}
func (s shareSearchSpool) sweep(ctx context.Context, quiet map[string]bool) {
	if trustedSearchDir(s.base()) != nil {
		return
	}
	unlock, err := lockSearchSpool(s.base())
	if err != nil {
		return
	}
	defer unlock()
	// The native reader needs no cooperating lock. Observe its queue before
	// its active record (Control.php writes active before deleting the head).
	live := map[string]bool{}
	for _, file := range []string{queueFileName, "file.manager.active"} {
		b, err := searchSafeRead(filepath.Join(s.dir, file), queueReadLimit)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return
		}
		for raw := range bytes.SplitSeq(b, []byte("\n")) {
			var row searchQueueRow
			if json.Unmarshal(raw, &row) == nil && row.Action == 15 {
				live[row.Source] = true
			}
		}
	}
	jobs, err := os.ReadDir(s.base())
	if err != nil {
		return
	}
	for _, entry := range jobs {
		if ctx.Err() != nil {
			return
		}
		job := filepath.Join(s.base(), entry.Name())
		root := filepath.Join(job, "root")
		if _, err := s.jobDir(root); err != nil {
			continue
		}
		if _, err = os.Lstat(filepath.Join(job, "head-journal")); !errors.Is(err, fs.ErrNotExist) {
			if err == nil && s.recoverMulti(job) == nil {
				delete(quiet, job)
			}
			continue // refresh the public queue before any later cleanup
		}
		claim := filepath.Join(job, "claim")
		prepared := filepath.Join(job, "prepared")
		if _, err = os.Lstat(claim); err == nil {
			if _, err = os.Lstat(prepared); err == nil {
				// The activation rename never happened. Restore the claimed
				// queue only when no newer queue will be overwritten.
				if s.restoreClaim(claim) != nil {
					continue
				}
				_ = os.Remove(prepared)
				delete(quiet, job)
				continue
			}
			if !errors.Is(err, fs.ErrNotExist) {
				continue
			}
			// The atomic publication consumed prepared; never replay claim.
			if err = os.Remove(claim); err != nil {
				continue
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if live[root] {
			delete(quiet, job)
			continue
		}
		if !quiet[job] {
			quiet[job] = true
			continue
		}
		s.clean(job)
		delete(quiet, job)
	}
}

// Native undo may leave an existing empty jobs inode. Recover under the same
// kernel guard as enqueue. If a previous recovery already copied the record,
// only remove the redundant private claim.
func (s shareSearchSpool) restoreClaim(claim string) error {
	path := filepath.Join(s.dir, queueFileName)
	if err := queueRelocate(claim, path); !errors.Is(err, fs.ErrExist) {
		return err
	}
	recovery, err := searchSafeRead(claim, queueReadLimit)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	lease, err := s.lease(f)
	if err != nil {
		return err
	}
	defer lease.close()
	_, raw, err := queueSnapshot(f, path)
	if err != nil {
		return err
	}
	if len(raw) != 0 && !bytes.Equal(raw, recovery) {
		return fs.ErrExist
	}
	if len(raw) == 0 {
		if err = lease.commit(func() error {
			n, err := f.WriteAt(recovery, 0)
			if err != nil || n != len(recovery) {
				if rollback := f.Truncate(0); rollback != nil {
					return rollback
				}
				return errors.Join(err, errTarget)
			}
			return nil
		}); err != nil {
			return err
		}
		if err = f.Sync(); err != nil {
			return err
		}
	}
	_, observed, err := queueSnapshot(f, path)
	if err != nil || !bytes.Equal(observed, recovery) {
		return errTarget
	}
	return os.Remove(claim)
}
