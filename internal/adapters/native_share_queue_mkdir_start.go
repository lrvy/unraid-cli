package adapters

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// A completed mutation prompts the WebGUI to start the next job. A solitary
// queue row is required so this request cannot dispatch a pre-existing sibling.
func (s shareSearchSpool) mkdirHead(n NativeShares, q ShareQueue, raw []byte, r ShareQueueDispatch) bool {
	return q.Generation == r.Generation && len(q.Items) == 1 && q.Items[0].ID == r.Job &&
		q.Items[0].Operation == "mkdir" && r.nativeMkdir(raw, r.sourcePath(n.mountPath(), s.flash))
}

func (s shareSearchSpool) mkdirVersion(ctx context.Context, n NativeShares, action string, r ShareQueueDispatch) (string, error) {
	if action != startSearch || ctx.Err() != nil {
		return "", errTarget
	}
	f, err := os.OpenFile(filepath.Join(s.dir, queueFileName), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	q, raw, err := queueSnapshot(f, filepath.Join(s.dir, queueFileName))
	if err != nil || !s.mkdirHead(n, q, raw, r) {
		return "", errTarget
	}
	target, err := queuedMkdirVersion(n, r.Share, r.Path)
	if err != nil {
		return "", err
	}
	// The target version already includes the live stock worker's identity.
	return r.version(action, target, ""), nil
}

// The shared-spool lock stays held until the worker releases the canonical
// record. The only candidate for rollback is the original, still-pinned
// native queue inode; never submit its contents to the worker.
func (s shareSearchSpool) startQueuedMkdir(ctx context.Context, n NativeShares, r ShareQueueDispatch) (Reference, error) {
	if !r.authorized(ctx, startSearch) || !jobDigest.MatchString(r.RunID) || !filepath.IsAbs(r.StateDir) {
		return Reference{}, ErrNotApplied
	}
	qpath := filepath.Join(s.dir, queueFileName)
	f, err := os.OpenFile(qpath, os.O_RDWR|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer f.Close()
	q, raw, err := queueSnapshot(f, qpath)
	if err != nil || !s.mkdirHead(n, q, raw, r) {
		return Reference{}, errors.Join(ErrNotApplied, errTarget, err)
	}
	target, err := queuedMkdirVersion(n, r.Share, r.Path)
	if err != nil || r.version(startSearch, target, "") != r.ExpectedVersion {
		return Reference{}, errors.Join(ErrNotApplied, errTarget, err)
	}
	d, err := beginDurableQueuedMkdir(ctx, r.StateDir, r.RunID, r.Generation, r.Job, n, r.Share, r.Path, target)
	if err != nil {
		return Reference{}, err
	}
	defer d.Close()
	prepared, err := d.Arm(ctx)
	if err != nil {
		return Reference{}, err
	}
	if err = d.BindOriginalQueue(f); err != nil {
		return Reference{}, err
	}
	claim := filepath.Join(filepath.Dir(prepared), "queue-claim")
	published, err := s.publishMkdir(ctx, f, n, r, raw, qpath, claim, prepared)
	if err != nil {
		// A claimed row must outlive the prepared record until it is either
		// restored or proven published. A later replay can reconcile both.
		d.Close()
		if errors.Is(err, ErrNotApplied) && !published {
			if recovery := cleanDurableQueuedMkdir(ctx, r.StateDir, r.RunID, n); recovery != nil {
				return Reference{}, recovery
			}
		}
		return Reference{}, err
	}
	if err = d.ObservePublished(ctx); err != nil {
		return Reference{}, err
	}
	if err = os.Remove(claim); err != nil {
		return Reference{}, err
	}
	// ObservePublished also handles a worker which consumed our row before
	// the first poll. Finish separately verifies its output and unmounts.
	deadline, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for s.idle() != nil {
		select {
		case <-deadline.Done():
			return Reference{}, deadline.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	result, err := d.Finish(ctx)
	if err != nil {
		return Reference{}, err
	}
	d.Close()
	if err = cleanDurableQueuedMkdir(ctx, r.StateDir, r.RunID, n); err != nil {
		return Reference{}, err
	}
	return s.mkdirReceipt(ctx, r.Job, result)
}

func (s shareSearchSpool) publishMkdir(ctx context.Context, f *os.File, n NativeShares, r ShareQueueDispatch, raw []byte, qpath, claim, prepared string) (bool, error) {
	lease, err := s.lease(f)
	if err != nil {
		return false, errors.Join(ErrNotApplied, err)
	}
	defer lease.close()
	claimed, published := false, false
	err = lease.commit(func() error {
		q, line, err := queueSnapshot(f, qpath)
		if err != nil || !bytes.Equal(raw, line) || !s.mkdirHead(n, q, line, r) || ctx.Err() != nil || s.idle() != nil {
			return ErrNotApplied
		}
		if err = queueRelocate(qpath, claim); err != nil {
			return errors.Join(ErrNotApplied, err)
		}
		claimed = true
		// Rename may change ctime. Compare the held inode, the original
		// authorized bytes and the sole row again under its protected name.
		_, line, err = queueSnapshot(f, claim)
		if err != nil || !bytes.Equal(raw, line) || s.idle() != nil || ctx.Err() != nil {
			return errTarget
		}
		if _, err = os.Lstat(qpath); !errors.Is(err, fs.ErrNotExist) {
			return errTarget
		}
		if err = queueRelocate(prepared, filepath.Join(s.dir, "file.manager.active")); err != nil {
			return err
		}
		published = true
		return nil
	})
	if err == nil || !claimed {
		return published, err
	}
	if !published && s.idle() == nil {
		if rollback := queueRelocate(claim, qpath); rollback == nil {
			return false, errors.Join(ErrNotApplied, err)
		}
	}
	return published, errors.Join(err, errors.New("queued directory claim retained for reconciliation"))
}

func (s shareSearchSpool) mkdirReceipt(ctx context.Context, job string, dir Reference) (Reference, error) {
	q, err := readShareQueue(ctx, filepath.Join(s.dir, queueFileName))
	if err != nil {
		return Reference{}, err
	}
	if dir.Ref == "" || dir.Values["state"] != "created" {
		return Reference{}, errTarget
	}
	out := queueDispatchReference("created", job, q.Generation)
	for _, key := range []string{"mode", "uid", "gid"} {
		out.Values[key] = dir.Values[key]
	}
	return out, nil
}
