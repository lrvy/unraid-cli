package adapters

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

const managedOfferFile = "offer"

var errManagedOfferUnwritten = errors.New("managed offer left the public queue unwritten")

func (d *durableQueuedMkdir) managedReceipt() (Reference, error) {
	m := d.j.rec
	if _, err := d.managedOfferRow(); err != nil {
		return Reference{}, err
	}
	if !jobDigest.MatchString(m.OfferReceiptGeneration) || m.Phase == "offering" {
		return Reference{}, errTarget
	}
	state := m.OfferReceiptState
	if state == "" {
		// Receipts written before the state field recorded "queued".
		state = "queued"
	}
	if state != "queued" && state != "accepted" {
		return Reference{}, errTarget
	}
	return queueDispatchReference(state, m.Job, m.OfferReceiptGeneration), nil
}

// The generation belongs to the public queue at readback. The stock consumer
// may already have moved on. Persist it separately from the consumer receipt.
func (d *durableQueuedMkdir) saveManagedReceipt(ctx context.Context) (Reference, error) {
	if err := d.managedGrant(ctx); err != nil {
		return Reference{}, err
	}
	j := d.j
	if j.rec.Phase != "offering" || j.rec.OfferReceiptGeneration != "" || j.rec.OfferObject == (mkdirObject{}) || j.rec.Job != j.rec.RowHash {
		return Reference{}, errTarget
	}
	generation, queued, err := d.managedReceiptSnapshot(ctx)
	if err != nil {
		return Reference{}, err
	}
	state := "accepted"
	if queued {
		state = "queued"
	}
	j.rec.OfferReceiptState, j.rec.OfferReceiptGeneration = state, generation
	j.rec.Phase = "queued"
	if err = j.save(); err != nil {
		return Reference{}, err
	}
	return d.managedReceipt()
}

// Accept is observation-only with respect to the public queue. A recovery
// attempt can save a proven receipt but can never retry a publication.
func (d *durableQueuedMkdir) acceptManagedOffer(ctx context.Context) (Reference, error) {
	if err := d.managedGrant(ctx); err != nil {
		return Reference{}, err
	}
	if d.j.rec.OfferReceiptGeneration != "" {
		return d.managedReceipt()
	}
	if d.j.rec.Phase != "offering" {
		return Reference{}, errTarget
	}
	state, err := d.managedOfferState(ctx)
	if err != nil || state != "queued" {
		return Reference{}, errors.Join(errTarget, err)
	}
	return d.saveManagedReceipt(ctx)
}

func (d *durableQueuedMkdir) readyManagedOffer(ctx context.Context) error {
	if err := d.checkManagedEnqueue(ctx, d.j.rec.Run); err != nil {
		return err
	}
	if d.tx == nil {
		return errTarget
	}
	w, err := d.r.worker()
	if err != nil || w != d.j.rec.Worker || d.tx.worker != w {
		return errTarget
	}
	mounted, err := d.anchorState()
	if err != nil || mounted != "attached" {
		return errTarget
	}
	if err = d.tx.verifyBinding(); err != nil {
		return err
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
	if err = mkdirCleanContents(stage); err != nil {
		return err
	}
	return (shareSearchSpool{dir: d.r.spool}).idle()
}

// offerManaged is called with the coordinator's spool lock and the journal
// lock. Only a live stage can begin the one-way transition to "offering".
func (d *durableQueuedMkdir) offerManaged(ctx context.Context, r ShareQueueDispatch) (Reference, error) {
	j := d.j
	if err := d.checkManagedEnqueue(ctx, r.RunID); err != nil {
		return Reference{}, err
	}
	m := j.rec
	if r.Operation != "mkdir" || r.Source != "" || r.Pattern != "" || r.Job != "" || r.Share != m.Share || r.Path != m.Relative || r.RunID != m.Run ||
		!filepath.IsAbs(r.StateDir) || filepath.Clean(r.StateDir) != r.StateDir || filepath.Join(r.StateDir, "queue-mkdir-v1", m.Run) != j.dir.Name() ||
		m.RowHash != m.Job || (m.OfferGeneration != "" && r.Generation != m.OfferGeneration) {
		return Reference{}, errTarget
	}
	if m.Phase != "staged" {
		return d.acceptManagedOffer(ctx)
	}
	if r.Generation != m.Generation || m.SpoolJob != (mkdirObject{}) || m.OfferObject != (mkdirObject{}) || m.OfferEmpty != (mkdirObject{}) || m.OfferReceiptGeneration != "" || m.OfferReceiptState != "" {
		return Reference{}, errTarget
	}
	if err := d.readyManagedOffer(ctx); err != nil {
		return Reference{}, err
	}
	row := mkdirCanonicalRow(filepath.Join(d.r.anchors, m.ID, "work"))
	if !bytes.Equal(row, d.tx.Row()) || mkdirRowHash(row) != m.Job {
		return Reference{}, errTarget
	}
	spool, err := os.OpenRoot(d.r.spool)
	if err != nil {
		return Reference{}, err
	}
	defer spool.Close()
	path := filepath.Join(d.r.spool, queueFileName)
	old, err := spool.OpenFile(queueFileName, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		absent, err := parseShareQueue(nil, "absent")
		if err != nil || absent.Generation != m.Generation {
			return Reference{}, errTarget
		}
	} else if err != nil {
		return Reference{}, err
	} else {
		defer old.Close()
		q, raw, err := queueSnapshot(old, path)
		if err != nil || len(raw) != 0 || q.Generation != m.Generation {
			return Reference{}, errTarget
		}
		j.rec.OfferEmpty, err = mkdirFileObject(old)
		if err != nil {
			return Reference{}, err
		}
	}
	j.rec.Phase, j.rec.OfferGeneration = "offering", m.Generation
	if err = j.save(); err != nil {
		return Reference{}, err
	}
	job, err := d.spoolJob(true)
	if err != nil {
		return Reference{}, err
	}
	defer job.Close()
	if err = mkdirCleanContents(job); err != nil {
		return Reference{}, err
	}

	if old == nil {
		return d.offerAbsent(ctx, spool, job, row)
	}
	// Keep the original inode for stock appenders that may already be
	// resolving its pathname. All public bytes are written under its lease.
	if j.rec.SpoolJob.Mount != j.rec.OfferEmpty.Mount || j.rec.SpoolJob.Dev != j.rec.OfferEmpty.Dev {
		return Reference{}, errTarget
	}
	if err = d.readyManagedOffer(ctx); err != nil {
		return Reference{}, err
	}
	if err = d.fillManagedExisting(ctx, old, path, m.Generation, row); err != nil {
		return Reference{}, err
	}
	return d.saveManagedReceipt(ctx)
}

// Keep the whole lease lifetime inside this function. Receipt classification
// opens a separate file description, after the native writer is unblocked.
func (d *durableQueuedMkdir) fillManagedExisting(ctx context.Context, old *os.File, path, generation string, row []byte) error {
	lease, err := acquireShareQueueLease(old)
	if err != nil {
		return err
	}
	defer lease.close()
	j := d.j
	j.rec.OfferObject = j.rec.OfferEmpty
	if err = j.save(); err != nil {
		return err
	}
	if err = managedFillEmpty(ctx, old, path, generation, row, lease); err != nil {
		if errors.Is(err, errManagedOfferUnwritten) {
			// Only this live caller can prove that no write happened, or
			// that it restored the exact prefix before releasing the lease.
			j.rec.Phase = "revoking_offer"
			err = errors.Join(err, j.save())
		}
		return err
	}
	return old.Sync()
}

func (d *durableQueuedMkdir) offerAbsent(ctx context.Context, spool, job *os.Root, row []byte) (Reference, error) {
	f, err := job.OpenFile(managedOfferFile, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return Reference{}, err
	}
	defer f.Close()
	n, err := f.Write(row)
	if err != nil || n != len(row) {
		return Reference{}, errors.Join(io.ErrShortWrite, err)
	}
	if err = f.Sync(); err != nil {
		return Reference{}, err
	}
	if err = mkdirSyncDir(job); err != nil {
		return Reference{}, err
	}
	d.j.rec.OfferObject, err = mkdirFileObject(f)
	if err != nil {
		return Reference{}, err
	}
	if err = d.j.save(); err != nil {
		return Reference{}, err
	}
	if err = d.readyManagedOffer(ctx); err != nil {
		return Reference{}, err
	}
	if err = d.moveManagedOffer(spool, job); err != nil {
		return Reference{}, err
	}
	// The successful no-replace rename of the checked inode is direct
	// evidence of delivery even if the WebGUI consumed and unlinked it.
	return d.saveManagedReceipt(ctx)
}

func (d *durableQueuedMkdir) moveManagedOffer(spool, job *os.Root) error {
	if ok, err := d.privateManagedOffer(job); err != nil || !ok {
		return errors.Join(errTarget, err)
	}
	// Even a newly appeared empty file belongs to its native producer.
	if err := renameShareFile(fileEndpoint{job, managedOfferFile}, fileEndpoint{spool, queueFileName}, true); err != nil {
		return err
	}
	if err := mkdirSyncDir(job); err != nil {
		return err
	}
	return mkdirSyncDir(spool)
}

func managedFillEmpty(ctx context.Context, file *os.File, path, generation string, row []byte, lease shareQueueLease) error {
	mayHaveWritten := false
	err := lease.commit(func() error {
		q, raw, err := queueSnapshot(file, path)
		if err != nil || q.Generation != generation || len(raw) != 0 {
			return errTarget
		}
		if err = (shareSearchSpool{dir: filepath.Dir(path)}).idle(); err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		n, err := file.WriteAt(row, 0)
		mayHaveWritten = n > 0
		if n == len(row) {
			if err != nil {
				return err
			}
			// A read through the held descriptor and a check of the public
			// name establish delivery before stock opens are released.
			_, observed, err := queueSnapshot(file, path)
			if err != nil || !bytes.Equal(observed, row) {
				return errors.Join(errTarget, err)
			}
			return nil
		}
		if err == nil {
			err = io.ErrShortWrite
		}
		if n == 0 {
			return err
		}
		// A crash before rollback leaves "offering" and uncertain bytes.
		// No recovery path truncates an unleased or unverified public file.
		rollback := managedUndoPartial(file, path, row[:n])
		mayHaveWritten = rollback != nil
		return errors.Join(err, rollback)
	})
	if err != nil && !mayHaveWritten {
		return errors.Join(errManagedOfferUnwritten, err)
	}
	return err
}

func managedUndoPartial(file *os.File, path string, prefix []byte) error {
	st, err := file.Stat()
	if err != nil {
		return err
	}
	named, err := os.Lstat(path)
	if err != nil || !os.SameFile(named, st) || st.Size() != int64(len(prefix)) {
		return errTarget
	}
	got, err := io.ReadAll(io.NewSectionReader(file, 0, int64(len(prefix))+1))
	if err != nil || !bytes.Equal(got, prefix) {
		return errTarget
	}
	if err = file.Truncate(0); err != nil {
		return err
	}
	return file.Sync()
}

// A candidate must be the exact pending inode in its marked private spool
// directory. A copied row and an inode with extra links are both ambiguous.
func (d *durableQueuedMkdir) privateManagedOffer(job *os.Root) (bool, error) {
	f, err := job.OpenFile(managedOfferFile, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Mode() != 0600 || sharePermissionSnapshot(st).UID != d.r.owner || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		return false, errTarget
	}
	m := d.j.rec
	obj, err := mkdirFileObject(f)
	if err != nil || m.OfferEmpty != (mkdirObject{}) || obj != m.OfferObject {
		return false, errTarget
	}
	want := mkdirCanonicalRow(filepath.Join(d.r.anchors, m.ID, "work"))
	b, err := io.ReadAll(io.NewSectionReader(f, 0, int64(len(want))+1))
	if err != nil || !bytes.Equal(b, want) || mkdirRowHash(b) != m.Job {
		return false, errTarget
	}
	return true, nil
}
