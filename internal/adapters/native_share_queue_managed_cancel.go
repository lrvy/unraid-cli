package adapters

import (
	"context"
	"errors"
)

func (m mkdirIntent) validManagedCancel() bool {
	if m.CancelRun == "" {
		if m.Phase == "canceling" || m.Phase == "retiring_cancel" || m.Phase == "retired_cancel" {
			return false
		}
		return m.CancelGeneration == "" && m.CancelResult == "" && m.CancelReceiptGeneration == "" && m.Tombstone == (mkdirObject{})
	}
	if m.Purpose != managedMkdirPurpose || m.ConsumerRun != "" || m.CancelRun == m.Run ||
		!jobDigest.MatchString(m.CancelRun) || !jobDigest.MatchString(m.CancelGeneration) {
		return false
	}
	if m.Tombstone != (mkdirObject{}) && (m.Tombstone.Ino == 0 || m.Tombstone.Mount == 0) {
		return false
	}
	if m.CancelResult != "" && m.CancelResult != "canceled" && m.CancelResult != "abandoned" {
		return false
	}
	switch m.Phase {
	case "canceling":
		return m.CancelResult == "" && m.CancelReceiptGeneration == "" && m.Tombstone == (mkdirObject{})
	case "retiring_cancel":
		return m.CancelResult != "" && m.CancelReceiptGeneration == ""
	case "retired_cancel":
		return m.CancelResult != "" && jobDigest.MatchString(m.CancelReceiptGeneration) && m.Tombstone.Ino != 0 && m.Outcome == "aborted"
	}
	return false
}

func (d *durableQueuedMkdir) cancelGrant(ctx context.Context) error {
	return d.j.managedCheck(ctx, undoShareQueue)
}

func managedMkdirCancelVersion(ctx context.Context, state string, n NativeShares, r ShareQueueDispatch) (string, error) {
	if r.Operation != "mkdir" || !r.authorized(ctx, undoShareQueue) {
		return "", errTarget
	}
	d, err := openManagedMkdirJob(state, n, r)
	if err != nil {
		return "", err
	}
	defer d.Close()
	return d.cancelVersion(ctx, r)
}

func (d *durableQueuedMkdir) cancelVersion(ctx context.Context, r ShareQueueDispatch) (string, error) {
	m := d.j.rec
	if !r.authorized(ctx, undoShareQueue) || m.ConsumerRun != "" || m.CancelRun != "" || m.Outcome != "" || m.Prepared != (mkdirObject{}) || m.Leaf != (mkdirObject{}) || (m.Phase != "queued" && m.Phase != "offering") {
		return "", errTarget
	}
	where, gen, err := d.cancelQueueStatus(ctx, r)
	if err != nil || gen != r.Generation || (where != "queued" && where != "missing") {
		return "", errors.Join(errTarget, err)
	}
	return r.version(undoShareQueue, storageDigest([]string{m.Run, m.RowHash, m.Version, where}), m.Worker), nil
}

// The same journal that reserves the first start reserves cancellation. The
// gateway holds the spool lock across version verification and this write.
func (d *durableQueuedMkdir) reserveCancel(ctx context.Context, state string, r ShareQueueDispatch) error {
	m := &d.j.rec
	if !availableManagedRun(state, r.RunID) || r.Share != m.Share || r.Path != m.Relative || r.Job != m.Job {
		return ErrNotApplied
	}
	v, err := d.cancelVersion(ctx, r)
	if err != nil || v != r.ExpectedVersion {
		return errors.Join(ErrNotApplied, errTarget, err)
	}
	m.CancelRun, m.CancelGeneration, m.Phase = r.RunID, r.Generation, "canceling"
	if err = d.j.save(); err != nil {
		return err
	}
	return recordManagedMkdirLink(state, "cancel", r.RunID, m.managedLink())
}

func cancelManagedMkdir(ctx context.Context, state, run string, n NativeShares, r ShareQueueDispatch) (Reference, error) {
	if r.RunID != run || r.StateDir != state || !r.authorized(ctx, undoShareQueue) {
		return Reference{}, ErrNotApplied
	}
	d, err := openManagedMkdirJob(state, n, r)
	if err != nil {
		return Reference{}, err
	}
	defer d.Close()
	if err = d.reserveCancel(ctx, state, r); err != nil {
		return Reference{}, err
	}
	return d.completeCancel(managedMkdirContext(ctx, undoShareQueue, r), r, true)
}

func (d *durableQueuedMkdir) cancelReceipt() (Reference, error) {
	m := d.j.rec
	if m.Phase != "retired_cancel" || !m.validManagedCancel() {
		return Reference{}, errTarget
	}
	return queueDispatchReference(m.CancelResult, m.Job, m.CancelReceiptGeneration), nil
}

// Persist positive cancellation evidence before artifact retirement. A crash
// between the queue operation and this write can only downgrade the receipt
// to "abandoned". No recovery path starts a worker.
func (d *durableQueuedMkdir) completeCancel(ctx context.Context, r ShareQueueDispatch, first bool) (Reference, error) {
	if err := d.cancelGrant(ctx); err != nil {
		return Reference{}, err
	}
	j := d.j
	if j.rec.Phase == "retired_cancel" {
		return d.cancelReceipt()
	}
	if j.rec.Phase == "canceling" {
		outcome, err := d.cancelQueue(ctx, r, first)
		if err != nil {
			return Reference{}, err
		}
		if outcome != "canceled" && outcome != "abandoned" {
			return Reference{}, errTarget
		}
		j.rec.CancelResult, j.rec.Phase = outcome, "retiring_cancel"
		if err = j.save(); err != nil {
			return Reference{}, err
		}
	}
	if j.rec.Phase != "retiring_cancel" {
		return Reference{}, errTarget
	}
	if err := d.retireManagedCancel(ctx); err != nil {
		return Reference{}, err
	}
	if err := d.cancelGrant(ctx); err != nil {
		return Reference{}, err
	}
	if err := d.publicQueueClear(ctx); err != nil {
		return Reference{}, err
	}
	generation, queued, err := d.managedReceiptSnapshot(ctx)
	if err != nil || queued {
		return Reference{}, errors.Join(errTarget, err)
	}
	j.rec.Phase, j.rec.Outcome, j.rec.CancelReceiptGeneration = "retired_cancel", "aborted", generation
	if err = j.save(); err != nil {
		return Reference{}, err
	}
	return d.cancelReceipt()
}
