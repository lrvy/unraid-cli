package adapters

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
)

// A missing jobs entry is useful for withdrawal only when the private work
// view still proves that no stage result would be discarded.
func (d *durableQueuedMkdir) cancelEmptyStage(ctx context.Context, r ShareQueueDispatch) error {
	m := d.j.rec
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.j.failed || d.j.lock == nil || m.Purpose != managedMkdirPurpose || m.ConsumerRun != "" ||
		r.Operation != "mkdir" || r.Source != "" || r.Pattern != "" || r.Job != m.Job || r.Share != m.Share || r.Path != m.Relative {
		return errTarget
	}
	if _, err := d.managedOfferRow(); err != nil {
		return err
	}
	boot, err := d.j.boot()
	if err != nil || boot != m.Boot {
		return errTarget
	}
	worker, err := d.r.worker()
	if err != nil || worker != m.Worker {
		return errTarget
	}
	if m.Clone.Dev != m.Stage.Dev || m.Clone.Ino != m.Stage.Ino || m.Clone.Mount == m.Stage.Mount {
		return errTarget
	}
	mounted, err := d.anchorState()
	if err != nil || mounted != "attached" {
		return errTarget
	}
	p, err := d.bound()
	if err != nil {
		return err
	}
	defer p.dir.Close()
	stage, err := d.stage(p)
	if err != nil {
		return err
	}
	defer stage.Close()
	tx := mkdirBoundStage{n: d.n, target: p, stage: stage, version: m.Version, share: m.Share,
		relative: m.Relative, worker: m.Worker, runtime: d.r}
	if err = tx.verifyBinding(); err != nil {
		return err
	}
	job, err := d.spoolJob(false)
	if err != nil {
		return err
	}
	defer job.Close()
	if err = mkdirCleanContents(job); err != nil {
		return err
	}
	if err = mkdirCleanContents(stage); err != nil {
		return err
	}
	return (shareSearchSpool{dir: d.r.spool}).idle()
}

// Reauthenticate the original inode and the exact singleton matching row at
// its actual physical location. Siblings were independently checked disjoint
// in the snapshot identified by generation.
func (d *durableQueuedMkdir) cancelSpan(f *os.File, path, generation string) (queueUndoSpan, []byte, error) {
	q, raw, err := queueSnapshot(f, path)
	if err != nil {
		return queueUndoSpan{}, nil, err
	}
	span, err := q.undoSpan(raw, ShareQueueChange{generation, d.j.rec.Job})
	if err != nil {
		return queueUndoSpan{}, nil, err
	}
	id, err := mkdirFileObject(f)
	if err != nil || id != d.j.rec.OfferObject || id.Ino == 0 || !bytes.Equal(raw[span.start:span.end], d.managedRow()) {
		return queueUndoSpan{}, nil, errTarget
	}
	if !span.tail {
		if err = canMaskQueueRow(f, span); err != nil {
			return queueUndoSpan{}, nil, err
		}
	}
	return span, raw, nil
}

func (d *durableQueuedMkdir) cancelQueueStatus(ctx context.Context, r ShareQueueDispatch) (string, string, error) {
	row, err := d.managedOfferRow()
	if err != nil {
		return "", "", err
	}
	if err = d.cancelEmptyStage(ctx, r); err != nil {
		return "", "", err
	}
	scan := managedOfferRows{d: d, row: row}
	gen, found, err := scan.jobs(ctx)
	if err != nil {
		return "", "", err
	}
	state := "missing"
	if found {
		path := filepath.Join(d.r.spool, queueFileName)
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return "", "", err
		}
		_, _, err = d.cancelSpan(f, path, gen)
		f.Close()
		if err != nil {
			return "", "", err
		}
		state = "queued"
	} else if err = d.publicQueueClear(ctx); err != nil {
		return "", "", err
	}
	if err = d.cancelEmptyStage(ctx, r); err != nil {
		return "", "", err
	}
	fresh, again, err := scan.jobs(ctx)
	if err != nil || fresh != gen || again != found || (shareSearchSpool{dir: d.r.spool}).idle() != nil {
		return "", "", errTarget
	}
	return state, gen, ctx.Err()
}

// Both the original caller and an authorized replay can remove a row which
// still has its original bytes, inode and planned generation. Neither path
// submits a worker. A replay after an unrecorded removal can prove only absence.
func (d *durableQueuedMkdir) cancelQueue(ctx context.Context, r ShareQueueDispatch, _ bool) (string, error) {
	if err := d.cancelGrant(ctx); err != nil {
		return "", err
	}
	if d.j.rec.Phase != "canceling" || r.RunID != d.j.rec.CancelRun || r.Generation != d.j.rec.CancelGeneration {
		return "", errTarget
	}
	state, generation, err := d.cancelQueueStatus(ctx, r)
	if err != nil {
		return "", err
	}
	if state == "missing" {
		return "abandoned", nil
	}
	if generation != r.Generation {
		return "", errTarget
	}
	path := filepath.Join(d.r.spool, queueFileName)
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	lease, err := acquireShareQueueLease(f)
	if err != nil {
		return "", err
	}
	defer lease.close()
	var after string
	err = lease.commit(func() error {
		if err := d.cancelGrant(ctx); err != nil {
			return err
		}
		span, raw, err := d.cancelSpan(f, path, generation)
		if err != nil || ctx.Err() != nil || (shareSearchSpool{dir: d.r.spool}).idle() != nil {
			return errTarget
		}
		after, err = cancelManagedSpan(f, path, raw, span)
		return err
	})
	if err != nil {
		return "", err
	}
	if err = f.Sync(); err != nil {
		return "", err
	}
	state, generation, err = d.cancelQueueStatus(ctx, r)
	if err != nil || state != "missing" || generation != after {
		return "", errTarget
	}
	return "canceled", nil
}

// Inside the inode's Linux write lease. A tail truncation leaves all earlier
// bytes intact. The stock queue's single-page mask retains each successor's
// raw record and its ID, with leading JSON whitespace replacing the removed row.
func cancelManagedSpan(f *os.File, path string, raw []byte, span queueUndoSpan) (string, error) {
	var err error
	if span.tail {
		err = f.Truncate(int64(span.start))
	} else {
		err = writeQueueSpan(f, span, bytes.Repeat([]byte(" "), span.end-span.start))
	}
	if err != nil {
		return "", err
	}
	q, actual, err := queueSnapshot(f, path)
	if err != nil || !bytes.Equal(actual, span.result(raw)) {
		return "", errTarget
	}
	return q.Generation, nil
}
