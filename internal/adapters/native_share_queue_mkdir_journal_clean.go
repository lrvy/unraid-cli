package adapters

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// A retiring intent has already revoked its prepared row, if any, and verified
// the underlying work mountpoint after ordinary unmount. Only from this point
// may a restart interpret an absent private child as completed cleanup.
type mkdirRetirement struct {
	p                                     fileEndpoint
	stage, anchors, job, claims, spoolJob *os.Root
}

func (t *mkdirRetirement) close() {
	for _, d := range []*os.Root{t.stage, t.job, t.anchors, t.spoolJob, t.claims, t.p.dir} {
		if d != nil {
			d.Close()
		}
	}
}

func mkdirCleanBase(parentPath, name string) (*os.Root, error) {
	parent, err := os.OpenRoot(parentPath)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	return mkdirPrivateChild(parent, name, false)
}

func (d *durableQueuedMkdir) markedChild(parent *os.Root, name string, id mkdirObject, partial bool) (*os.Root, error) {
	dir, err := mkdirPrivateChild(parent, name, false)
	if errors.Is(err, fs.ErrNotExist) && partial {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	fd, err := dir.Open(".")
	if err != nil {
		dir.Close()
		return nil, err
	}
	defer fd.Close()
	got, err := mkdirFileObject(fd)
	if err != nil || got != id || id == (mkdirObject{}) {
		dir.Close()
		return nil, errTarget
	}
	ok, err := d.j.has(fd, d.j.rec.Nonce)
	if err != nil || !ok {
		dir.Close()
		return nil, errTarget
	}
	return dir, nil
}

// Reject extra names, including the queue coordinator's queue-claim. Never
// unlink unknown entries, even in a verified private directory.
func mkdirCleanContents(r *os.Root, allowed ...string) error {
	if r == nil {
		return nil
	}
	fd, err := r.Open(".")
	if err != nil {
		return err
	}
	defer fd.Close()
	names, err := fd.Readdirnames(len(allowed) + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	for _, name := range names {
		if !slices.Contains(allowed, name) {
			return errTarget
		}
	}
	return nil
}

func (d *durableQueuedMkdir) retirementPaths(partial bool) (_ *mkdirRetirement, retErr error) {
	m := d.j.rec
	t := &mkdirRetirement{}
	defer func() {
		if retErr != nil {
			t.close()
		}
	}()
	var err error
	t.p, err = d.bound()
	if err != nil {
		return nil, err
	}
	t.stage, err = d.markedChild(t.p.dir, ".unraid-cli-"+m.ID, m.Stage, partial)
	if err != nil {
		return nil, err
	}
	if err = mkdirCleanContents(t.stage); err != nil {
		return nil, err
	}
	t.anchors, err = mkdirCleanBase(filepath.Dir(d.r.anchors), filepath.Base(d.r.anchors))
	if err != nil {
		return nil, err
	}
	t.job, err = d.markedChild(t.anchors, m.ID, m.AnchorJob, partial)
	if err != nil {
		return nil, err
	}
	if err = mkdirCleanContents(t.job, "work"); err != nil {
		return nil, err
	}
	t.claims, err = mkdirCleanBase(d.r.spool, ".unraid-cli-mkdir-claims")
	if err != nil {
		return nil, err
	}
	t.spoolJob, err = d.markedChild(t.claims, m.ID, m.SpoolJob, partial)
	if err != nil {
		return nil, err
	}
	if err = mkdirCleanContents(t.spoolJob, "prepared", "revoked"); err != nil {
		return nil, err
	}
	return t, nil
}

func (d *durableQueuedMkdir) retireRows(job *os.Root) (bool, bool, error) {
	if job == nil {
		return false, false, nil
	}
	p, err := d.hasPrepared(job, "prepared")
	if err != nil {
		return false, false, err
	}
	r, err := d.hasPrepared(job, "revoked")
	if err != nil || p && r {
		return false, false, errTarget
	}
	return p, r, nil
}

// The caller has the per-run lock. The coordinator's concurrent attempt to
// claim this particular prepared inode can only win or lose the same rename.
func (d *durableQueuedMkdir) revokePrepared(job *os.Root) error {
	prepared, revoked, err := d.retireRows(job)
	if err != nil || (!prepared && !revoked) {
		return errTarget
	}
	if prepared {
		if err = renameShareFile(fileEndpoint{job, "prepared"}, fileEndpoint{job, "revoked"}, true); err != nil {
			return err
		}
	}
	if err = mkdirSyncDir(job); err != nil {
		return err
	}
	prepared, revoked, err = d.retireRows(job)
	if err != nil || prepared || !revoked {
		return errTarget
	}
	return nil
}

func (d *durableQueuedMkdir) retireUnmount(job *os.Root) error {
	m := d.j.rec
	// Pin the visible object to verify its nonce as well as its mount and
	// inode. Close this descriptor before requesting a non-lazy unmount.
	f, err := job.OpenFile("work", os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	id, e := mkdirFileObject(f)
	ok, markErr := d.j.has(f, m.Nonce)
	closeErr := f.Close()
	if e != nil || markErr != nil || !ok || closeErr != nil || (id != m.Clone && id != m.AnchorWork) {
		return errTarget
	}
	if err = d.detach(); err != nil {
		return err
	}
	work, err := d.markedChild(job, "work", m.AnchorWork, false)
	if err != nil {
		return err
	}
	defer work.Close()
	return mkdirCleanContents(work)
}

// Only callers holding the named, root-private directory may unlink it.
// The held descriptor prevents inode reuse between identity verification
// and the final named check. Filesystem rmdir also requires emptiness.
func mkdirRemoveHeld(parent *os.Root, name string, child *os.Root) error {
	if child == nil {
		if _, err := parent.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
			return errTarget
		}
		return mkdirSyncDir(parent)
	}
	st, err := child.Stat(".")
	if err != nil {
		return err
	}
	named, err := parent.Lstat(name)
	if err != nil || !named.IsDir() || !os.SameFile(st, named) {
		return errTarget
	}
	if err = parent.Remove(name); err != nil {
		return err
	}
	return mkdirSyncDir(parent)
}

func cleanDurableQueuedMkdir(ctx context.Context, state, run string, n NativeShares) error {
	d, err := reopenDurableQueuedMkdir(state, run, n)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.clean(ctx)
}

func (d *durableQueuedMkdir) clean(ctx context.Context) error {
	j := d.j
	if err := j.check(ctx); err != nil {
		return err
	}
	if (j.rec.Phase == "committed" || j.rec.Phase == "aborted") && j.rec.Outcome == j.rec.Phase {
		return nil
	}
	if mkdirEarlyPhase(j.rec.Phase) {
		return d.cleanEarly(ctx)
	}
	partial := j.rec.Phase == "retiring"
	outcome := j.rec.Outcome
	if partial {
		if outcome != "committed" && outcome != "aborted" {
			return errTarget
		}
	} else {
		ev, err := d.evidence(ctx)
		if err != nil {
			return err
		}
		switch {
		case j.rec.Phase == "committed" && ev.State == "committed" && outcome == "":
			outcome = "committed"
		case j.rec.Phase == "armed" && ev.State == "restore_eligible" && outcome == "":
			outcome = "aborted"
		case j.rec.Phase == "aborting" && ev.State == "restore_eligible" && outcome == "aborted":
		default:
			return errTarget
		}
	}
	if err := d.publicQueueClear(ctx); err != nil {
		return err
	}
	t, err := d.retirementPaths(partial)
	if err != nil {
		return err
	}
	defer t.close()
	if outcome == "committed" {
		if j.rec.Receipt.Ref == "" {
			return errTarget
		}
		fd, _, err := d.leafAt(t.p)
		if err != nil {
			return err
		}
		fd.Close()
	}
	prepared, revoked, err := d.retireRows(t.spoolJob)
	if err != nil || (outcome == "committed" && (prepared || revoked)) || (partial && prepared) {
		return errTarget
	}
	if !partial {
		if outcome == "aborted" {
			if j.rec.Phase == "armed" {
				if !prepared || revoked {
					return errTarget
				}
				j.rec.Outcome, j.rec.Phase = outcome, "aborting"
				if err = j.save(); err != nil {
					return err
				}
			}
			if err = d.revokePrepared(t.spoolJob); err != nil {
				return err
			}
		}
		if err = d.publicQueueClear(ctx); err != nil {
			return err
		}
		if err = d.retireUnmount(t.job); err != nil {
			return err
		}
		if err = mkdirCleanContents(t.stage); err != nil {
			return err
		}
		j.rec.Outcome, j.rec.Phase = outcome, "retiring"
		if err = j.save(); err != nil {
			return err
		}
	}
	if err = d.publicQueueClear(ctx); err != nil {
		return err
	}
	if err = mkdirCleanContents(t.spoolJob, "revoked"); err != nil {
		return err
	}
	if err = d.removePrivateStage(t, partial); err != nil {
		return err
	}
	if t.spoolJob != nil {
		if err = mkdirCleanContents(t.spoolJob, "revoked"); err != nil {
			return err
		}
		has, err := d.hasPrepared(t.spoolJob, "revoked")
		if err != nil {
			return err
		}
		if has {
			if outcome != "aborted" {
				return errTarget
			}
			if err = t.spoolJob.Remove("revoked"); err != nil {
				return err
			}
		}
		if err = mkdirSyncDir(t.spoolJob); err != nil {
			return err
		}
	}
	if err = mkdirRemoveHeld(t.claims, j.rec.ID, t.spoolJob); err != nil {
		return err
	}
	j.rec.Phase = outcome
	return j.save()
}

func (d *durableQueuedMkdir) removePrivateStage(t *mkdirRetirement, partial bool) error {
	if t.job != nil {
		work, err := d.markedChild(t.job, "work", d.j.rec.AnchorWork, partial)
		if err != nil {
			return err
		}
		if work != nil {
			defer work.Close()
		}
		if err = mkdirRemoveHeld(t.job, "work", work); err != nil {
			return err
		}
	}
	if t.anchors != nil {
		if err := mkdirRemoveHeld(t.anchors, d.j.rec.ID, t.job); err != nil {
			return err
		}
	}
	return mkdirRemoveHeld(t.p.dir, ".unraid-cli-"+d.j.rec.ID, t.stage)
}
