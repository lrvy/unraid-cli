package adapters

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// The claim and the submit are one attempt even across a daemon restart.
// Persist dispatching before creating any additional native delivery material.
func (d *durableQueuedMkdir) submitManagedStart(ctx context.Context, r ShareQueueDispatch) error {
	j := d.j
	if j.rec.Phase != "claimed" || j.rec.Prepared != (mkdirObject{}) {
		return errTarget
	}
	if err := d.checkManagedStart(ctx, r); err != nil {
		return err
	}
	j.rec.Phase = "dispatching"
	if err := j.save(); err != nil {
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
	f, err := job.OpenFile("prepared", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Write(d.managedRow()); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = mkdirSyncDir(job); err != nil {
		return err
	}
	j.rec.Prepared, err = mkdirFileObject(f)
	if err != nil {
		return err
	}
	if err = d.checkPrepared(f); err != nil {
		return err
	}
	if err = j.save(); err != nil {
		return err
	}
	// Check the original mount, worker, empty stage and the native offer again
	// after fsync and before acquiring the kernel lease on the queued inode.
	state, gen, err := d.managedPresence(ctx, r)
	if err != nil || state != "queued" || gen != r.Generation {
		return errTarget
	}
	if err = d.checkManagedStart(ctx, r); err != nil {
		return err
	}
	spool, err := os.OpenRoot(d.r.spool)
	if err != nil {
		return err
	}
	defer spool.Close()
	qpath := filepath.Join(d.r.spool, queueFileName)
	qf, err := spool.OpenFile(queueFileName, os.O_RDWR|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer qf.Close()
	lease, err := acquireShareQueueLease(qf)
	if err != nil {
		return err
	}
	defer lease.close()
	s := shareSearchSpool{dir: d.r.spool}
	return lease.commit(func() error {
		queued, gen, err := d.managedPublicQueue(qf, qpath)
		if err != nil || !queued || gen != r.Generation || ctx.Err() != nil || s.idle() != nil {
			return errTarget
		}
		// Leave the original public inode in place for blocked PHP appenders.
		// A crash in the gap leaves an empty queue and retained evidence.
		// Recovery never moves the material in prepared to active a second time.
		if err = qf.Truncate(0); err != nil {
			return err
		}
		queued, _, err = d.managedPublicQueue(qf, qpath)
		if err != nil || queued || ctx.Err() != nil || s.idle() != nil {
			return errTarget
		}
		if ok, err := d.hasPrepared(job, "prepared"); err != nil || !ok {
			return errTarget
		}
		return renameShareFile(fileEndpoint{job, "prepared"}, fileEndpoint{spool, "file.manager.active"}, true)
	})
}

func (d *durableQueuedMkdir) acceptManagedEffect(ctx context.Context, r ShareQueueDispatch) error {
	if err := d.checkManagedStart(ctx, r); err != nil {
		return err
	}
	state, _, err := d.managedPresence(ctx, r)
	if err != nil || state != "effect" {
		return errTarget
	}
	if d.j.rec.Phase != "dispatching" && d.j.rec.Phase != "claimed" {
		return errTarget
	}
	job, err := d.spoolJob(false)
	if err != nil {
		return err
	}
	defer job.Close()
	if err = mkdirCleanContents(job, "prepared"); err != nil {
		return err
	}
	// If stock won between preparing and claiming, our unused private row
	// can be retired only by its original inode, mode and canonical bytes.
	prepared, err := d.hasPrepared(job, "prepared")
	if err != nil {
		return err
	}
	if prepared {
		if err = job.Remove("prepared"); err != nil {
			return err
		}
		if err = mkdirSyncDir(job); err != nil {
			return err
		}
	}
	d.j.rec.Phase = "published"
	return d.j.save()
}

func (d *durableQueuedMkdir) finishManagedStart(ctx context.Context, r ShareQueueDispatch) (Reference, error) {
	if err := d.checkManagedStart(ctx, r); err != nil {
		return Reference{}, err
	}
	j := d.j
	if j.rec.Phase == "retiring" {
		if j.rec.Outcome != "committed" {
			return Reference{}, errTarget
		}
		if err := d.clean(ctx); err != nil {
			return Reference{}, err
		}
	}
	if j.rec.Phase != "committed" {
		queued, _, err := d.managedQueueSnapshot()
		if err != nil || queued || (shareSearchSpool{dir: d.r.spool}).idle() != nil {
			return Reference{}, errTarget
		}
	}
	ref, err := d.Finish(ctx)
	if err != nil {
		return Reference{}, err
	}
	if j.rec.Outcome != "committed" {
		if err = d.cleanManagedOffer(ctx); err != nil {
			return Reference{}, err
		}
		if err = d.clean(ctx); err != nil {
			return Reference{}, err
		}
	}
	return d.managedCompletionReference(ctx, r, ref)
}

func (d *durableQueuedMkdir) advanceManagedStart(ctx context.Context, r ShareQueueDispatch, first bool) (Reference, error) {
	if err := d.checkManagedStart(ctx, r); err != nil {
		return Reference{}, err
	}
	switch d.j.rec.Phase {
	case "published", "sealing", "sealed", "committed", "retiring":
		return d.finishManagedStart(ctx, r)
	case "claimed", "dispatching":
	default:
		return Reference{}, errTarget
	}
	state, gen, err := d.managedPresence(ctx, r)
	if err != nil {
		return Reference{}, err
	}
	if first && state == "queued" && r.Generation == gen && d.j.rec.Phase == "claimed" {
		if err = d.submitManagedStart(ctx, r); err != nil && (d.j.failed || ctx.Err() != nil) {
			return Reference{}, err
		}
		// A stock start can race the claim. Reinspect even when our native
		// submission failed, including conflicts on the active pathname.
		state, gen, err = d.managedPresence(ctx, r)
		if err != nil {
			return Reference{}, err
		}
	}
	// Wait for a synchronous receipt on the initiating request. A replay
	// only samples live evidence and can finish later without resubmission.
	if first && state == "active" {
		wait, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		tick := time.NewTicker(150 * time.Millisecond)
		defer tick.Stop()
	waiting:
		for state == "active" {
			select {
			case <-wait.Done():
				break waiting
			case <-tick.C:
				state, gen, err = d.managedPresence(ctx, r)
				if err != nil {
					return Reference{}, err
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return Reference{}, err
	}
	switch state {
	case "active":
		return queueDispatchReference("running", r.Job, gen), nil
	case "effect":
		if err := d.acceptManagedEffect(ctx, r); err != nil {
			return Reference{}, err
		}
		return d.finishManagedStart(ctx, r)
	default:
		return queueDispatchReference("unknown", r.Job, gen), nil
	}
}
