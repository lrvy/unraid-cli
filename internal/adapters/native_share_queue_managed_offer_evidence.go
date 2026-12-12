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
)

// A managed offer either renames an unpublished inode into an absent jobs
// name, or writes under a kernel lease to the original empty jobs inode.
// Only the second form can have an OfferEmpty identity.
func (d *durableQueuedMkdir) managedOfferRow() ([]byte, error) {
	m := d.j.rec
	zero := mkdirObject{}
	row := d.managedRow()
	if m.Job != m.RowHash || m.RowHash != mkdirRowHash(row) || !jobDigest.MatchString(m.Generation) ||
		m.OfferGeneration != m.Generation || m.OfferObject.Ino == 0 || m.OfferObject.Mount == 0 ||
		m.SpoolJob.Ino == 0 || m.SpoolJob == m.OfferObject || m.SpoolJob.Mount != m.OfferObject.Mount || m.SpoolJob.Dev != m.OfferObject.Dev {
		return nil, errTarget
	}
	absent, err := parseShareQueue(nil, "absent")
	if err != nil || (m.OfferEmpty == zero) != (m.Generation == absent.Generation) {
		return nil, errTarget
	}
	if m.OfferEmpty != zero && m.OfferEmpty != m.OfferObject {
		return nil, errTarget
	}
	return row, nil
}

type managedOfferRows struct {
	d     *durableQueuedMkdir
	guard *mkdirQueueGuard
	row   []byte
}

// Names in other native rows may still alias the private stage, mount or
// spool job. Apply the same strict row and pathname checks as retirement.
func (s *managedOfferRows) other(raw []byte) error {
	r, err := mkdirQueueRow(raw, s.d.j.rec.ID)
	if err != nil {
		return err
	}
	if s.guard == nil {
		s.guard, err = s.d.queueGuard()
		if err != nil {
			return err
		}
	}
	return s.guard.checkRow(r)
}

func (s *managedOfferRows) jobs(ctx context.Context) (string, bool, error) {
	path := filepath.Join(s.d.r.spool, queueFileName)
	fd, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		q, err := parseShareQueue(nil, "absent")
		if err != nil {
			return "", false, err
		}
		// Missing jobs under a missing or inaccessible spool is not a queue snapshot.
		st, err := os.Stat(s.d.r.spool)
		if err != nil || !st.IsDir() {
			return "", false, errTarget
		}
		if _, err = os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return "", false, errTarget
		}
		return q.Generation, false, ctx.Err()
	}
	if err != nil {
		return "", false, err
	}
	defer fd.Close()
	before, err := fd.Stat()
	if err != nil {
		return "", false, err
	}
	obj, err := mkdirFileObject(fd)
	if err != nil {
		return "", false, err
	}
	q, raw, err := queueSnapshot(fd, path)
	if err != nil {
		return "", false, err
	}
	found := false
	if len(raw) != 0 {
		for line := range bytes.SplitSeq(raw[:len(raw)-1], []byte{'\n'}) {
			if err = ctx.Err(); err != nil {
				return "", false, err
			}
			if bytes.Equal(line, s.row[:len(s.row)-1]) {
				if found || obj != s.d.j.rec.OfferObject {
					return "", false, errTarget
				}
				found = true
			} else if err = s.other(line); err != nil {
				return "", false, err
			}
		}
	}
	now, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, now) || fileGeneration(before) != fileGeneration(now) {
		return "", false, errTarget
	}
	return q.Generation, found, ctx.Err()
}

// This readback describes present queue membership. Its caller must have
// independent proof that the publication succeeded before recording acceptance.
func (d *durableQueuedMkdir) managedReceiptSnapshot(ctx context.Context) (generation string, queued bool, err error) {
	if err = d.managedGrant(ctx); err != nil {
		return "", false, err
	}
	row, err := d.managedOfferRow()
	if err != nil {
		return "", false, err
	}
	scan := managedOfferRows{d: d, row: row}
	return scan.jobs(ctx)
}

// Stock Control.php copies the row into active and may strip its LF. It
// creates active before dropping the queue head. A different inode is normal.
func (s *managedOfferRows) active() (ours, busy bool, err error) {
	path := filepath.Join(s.d.r.spool, "file.manager.active")
	before, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	raw, err := jobRecord(path, queueReadLimit)
	if err != nil {
		return false, false, err
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) || fileGeneration(before) != fileGeneration(after) {
		return false, false, errTarget
	}
	line := bytes.TrimSuffix(raw, []byte{'\n'})
	if bytes.Equal(line, s.row[:len(s.row)-1]) {
		confirmed, err := s.d.managedActive()
		if err != nil || !confirmed {
			return false, false, errTarget
		}
		return true, true, nil
	}
	if !json.Valid(line) || bytes.ContainsRune(line, '\n') {
		return false, false, errTarget
	}
	return false, true, s.other(line)
}

func (d *durableQueuedMkdir) managedOfferResult() error {
	m := d.j.rec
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
	f, _, err := tx.resultFD()
	if err != nil {
		return err
	}
	return f.Close()
}

// This is a point-in-time observation, not a second delivery or authorization
// to dispatch. A consumer must still acquire the queue lease and recheck idle
// and the exact head. Stock can consume the head between any two observations.
func (d *durableQueuedMkdir) managedOfferObservation(ctx context.Context) (string, error) {
	if err := d.managedGrant(ctx); err != nil {
		return "uncertain", err
	}
	m := d.j.rec
	if m.Phase != "offering" && m.Phase != "queued" {
		return "uncertain", errTarget
	}
	row, err := d.managedOfferRow()
	if err != nil {
		return "uncertain", err
	}
	return d.readManagedOffer(ctx, row)
}

func (d *durableQueuedMkdir) readManagedOffer(ctx context.Context, row []byte) (string, error) {
	job, err := d.spoolJob(false)
	if err != nil {
		return "uncertain", err
	}
	defer job.Close()
	if err = mkdirCleanContents(job); err != nil {
		return "uncertain", err
	}
	scan := managedOfferRows{d: d, row: row}
	_, queued, err := scan.jobs(ctx)
	if err != nil {
		return "uncertain", err
	}
	active, busy, err := scan.active()
	if err != nil {
		return "uncertain", err
	}
	if active {
		return "active", nil
	}
	spool := shareSearchSpool{dir: d.r.spool}
	if busy || spool.idle() != nil {
		if queued {
			return "busy", nil
		}
		return "uncertain", errTarget
	}
	if queued {
		return "queued", nil
	}
	if err = d.managedOfferResult(); err != nil {
		return "uncertain", err
	}
	// The result must still have an idle worker, a disjoint public queue
	// and no runnable private record after its filesystem checks.
	if err = d.publicQueueClear(ctx); err != nil {
		return "uncertain", err
	}
	if err = mkdirCleanContents(job); err != nil {
		return "uncertain", err
	}
	return "completed", nil
}

// A saved receipt continues to prove historical delivery after a bound
// consumer advances the journal or removes the private spool job.
func (d *durableQueuedMkdir) managedOfferState(ctx context.Context) (string, error) {
	if err := d.managedGrant(ctx); err != nil {
		return "uncertain", err
	}
	m := d.j.rec
	if m.OfferReceiptGeneration != "" {
		receipt, err := d.managedReceipt()
		if err != nil {
			return "uncertain", err
		}
		return receipt.Values["state"], nil
	}
	row, err := d.managedOfferRow()
	if err != nil {
		return "uncertain", err
	}
	if m.Phase != "offering" {
		return "uncertain", errTarget
	}
	state, err := d.readManagedOffer(ctx, row)
	if err != nil || state == "uncertain" {
		return "uncertain", err
	}
	return "queued", nil
}
