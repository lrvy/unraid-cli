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

func (d *durableQueuedMkdir) managedRow() []byte {
	return mkdirCanonicalRow(filepath.Join(d.r.anchors, d.j.rec.ID, "work"))
}

// A public jobs file can have been consumed (PHP unlinks the last row) or
// emptied. An extant nonempty row must still occupy the actual offered inode.
func (d *durableQueuedMkdir) managedPublicQueue(f *os.File, path string) (bool, string, error) {
	if f == nil {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return false, "", errTarget
		}
		q, err := parseShareQueue(nil, "absent")
		return false, q.Generation, err
	}
	q, raw, err := queueSnapshot(f, path)
	if err != nil {
		return false, "", err
	}
	if len(raw) == 0 {
		return false, q.Generation, nil
	}
	m := d.j.rec
	id, err := mkdirFileObject(f)
	if err != nil || id == (mkdirObject{}) || id != m.OfferObject || m.Job != m.RowHash ||
		len(q.Items) != 1 || q.Items[0].ID != m.Job || !bytes.Equal(raw, d.managedRow()) {
		return false, "", errTarget
	}
	return true, q.Generation, nil
}

func (d *durableQueuedMkdir) managedQueueSnapshot() (bool, string, error) {
	path := filepath.Join(d.r.spool, queueFileName)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, "", err
	}
	if f != nil {
		defer f.Close()
	}
	return d.managedPublicQueue(f, path)
}

// Control.php copies the first row without its LF into a different inode.
// The CLI instead renames the exact recorded private prepared file, with LF.
func (d *durableQueuedMkdir) managedActive() (bool, error) {
	path := filepath.Join(d.r.spool, "file.manager.active")
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm()&0022 != 0 ||
		sharePermissionSnapshot(before).UID != d.r.owner || before.Sys().(*syscall.Stat_t).Nlink != 1 {
		return false, errTarget
	}
	want := d.managedRow()
	raw, err := io.ReadAll(io.NewSectionReader(f, 0, int64(len(want)+1)))
	if err != nil || int64(len(raw)) != before.Size() || mkdirRowHash(raw) != d.j.rec.RowHash {
		return false, errTarget
	}
	id, err := mkdirFileObject(f)
	if err != nil || id.Mount != d.j.rec.OfferObject.Mount || id.Dev != d.j.rec.OfferObject.Dev {
		return false, errTarget
	}
	if !bytes.Equal(raw, bytes.TrimSuffix(want, []byte{'\n'})) &&
		!(id == d.j.rec.Prepared && bytes.Equal(raw, want)) {
		return false, errTarget
	}
	now, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, now) || fileGeneration(before) != fileGeneration(now) {
		return false, errTarget
	}
	return true, nil
}

// Reopen all authorities when observing a WebGUI start, including a start
// that completed before our first read. A missing active file is insufficient.
func (d *durableQueuedMkdir) managedPresence(ctx context.Context, r ShareQueueDispatch) (string, string, error) {
	m := d.j.rec
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if d.j.failed || d.j.lock == nil || r.Operation != "mkdir" || r.Job != m.Job || r.Share != m.Share || r.Path != m.Relative {
		return "", "", errTarget
	}
	if _, err := d.managedOfferRow(); err != nil {
		return "", "", err
	}
	boot, err := d.j.boot()
	if err != nil || boot != m.Boot {
		return "", "", errTarget
	}
	worker, err := d.r.worker()
	if err != nil || worker != m.Worker {
		return "", "", errTarget
	}
	job, err := d.spoolJob(false)
	if err != nil {
		return "", "", err
	}
	defer job.Close()
	if err = mkdirCleanContents(job, "prepared"); err != nil {
		return "", "", err
	}
	queued, gen, err := d.managedQueueSnapshot()
	if err != nil {
		return "", "", err
	}
	s, err := d.anchorState()
	if err != nil || s != "attached" {
		return "", "", errTarget
	}
	p, err := d.bound()
	if err != nil {
		return "", "", err
	}
	defer p.dir.Close()
	stage, err := d.stage(p)
	if err != nil {
		return "", "", err
	}
	defer stage.Close()
	tx := mkdirBoundStage{n: d.n, target: p, stage: stage, version: m.Version, share: m.Share,
		relative: m.Relative, worker: m.Worker, runtime: d.r}
	if err = tx.verifyBinding(); err != nil {
		return "", "", err
	}
	active, err := d.managedActive()
	if err != nil {
		return "", "", err
	}
	state := "unknown"
	switch {
	case active:
		state = "active"
	case (shareSearchSpool{dir: d.r.spool}).idle() != nil:
		// A pid alone cannot identify this job.
	case queued:
		if mkdirCleanContents(stage) == nil {
			state = "queued"
		}
	default:
		if d.managedOfferResult() == nil {
			state = "effect"
		}
	}
	// Control.php publishes active before removing the queued row. A
	// transition during these checks invalidates this sample.
	again, gen2, err := d.managedQueueSnapshot()
	if err != nil {
		return "", "", err
	}
	if again != queued || gen2 != gen {
		return "unknown", gen2, nil
	}
	if !active && (shareSearchSpool{dir: d.r.spool}).idle() != nil {
		return "unknown", gen, nil
	}
	return state, gen, ctx.Err()
}
