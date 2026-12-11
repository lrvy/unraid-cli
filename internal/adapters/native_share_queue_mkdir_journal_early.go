package adapters

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

func mkdirEarlyPhase(phase string) bool {
	switch phase {
	case "planned", "preparing", "quarantined", "staged", "arming", "retiring_early":
		return true
	}
	return false
}

// Prepare records these five resources in order. Until Arm records "armed",
// there is no durable proof authorizing the removal of a prepared file.
func (m mkdirIntent) validEarlyResources() bool {
	zero := mkdirObject{}
	if m.Prepared != zero || m.Leaf != zero || m.Receipt.Ref != "" || len(m.Receipt.Values) != 0 {
		return false
	}
	gap := false
	for _, obj := range []mkdirObject{m.Stage, m.AnchorJob, m.AnchorWork, m.Clone, m.SpoolJob} {
		if obj == zero {
			gap = true
		} else if gap || obj.Ino == 0 || obj.Mount == 0 {
			return false
		}
	}
	if m.Clone != zero {
		if m.Clone.Dev != m.Stage.Dev || m.Clone.Ino != m.Stage.Ino || m.Clone.Mount == m.Stage.Mount ||
			m.MountID != storageDigest([]uint64{m.Clone.Mount, m.Clone.Dev, m.Clone.Ino}) {
			return false
		}
	} else if m.MountID != "" {
		return false
	}
	if m.Phase == "retiring_early" {
		return m.Outcome == "aborted"
	}
	if m.Outcome != "" {
		return false
	}
	switch m.Phase {
	case "planned":
		return m.Stage == zero
	case "preparing", "quarantined":
		return m.SpoolJob == zero
	case "staged":
		return m.Clone != zero && m.SpoolJob == zero
	case "arming":
		return m.Clone != zero
	}
	return false
}

// The shared bucket may never have been created. Its configured parent must
// still exist. An unexpected symlink, mount or inaccessible base is an error.
func mkdirEarlyBucket(parentPath, name string) (*os.Root, error) {
	named, err := os.Lstat(parentPath)
	if err != nil || !named.IsDir() {
		return nil, errTarget
	}
	parent, err := os.OpenRoot(parentPath)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	st, err := parent.Stat(".")
	if err != nil || !os.SameFile(st, named) {
		return nil, errTarget
	}
	base, err := mkdirPrivateChild(parent, name, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return base, err
}

func (d *durableQueuedMkdir) earlyChild(parent *os.Root, name string, id mkdirObject, resuming bool) (*os.Root, error) {
	optional := id == (mkdirObject{}) || resuming
	if parent == nil {
		if optional {
			return nil, nil
		}
		return nil, errTarget
	}
	// With a zero identity, even an empty directory with the run's marker
	// cannot match. Only a genuinely absent name is accepted.
	return d.markedChild(parent, name, id, optional)
}

// Inspect every deterministic name, including names with no recorded object.
// This inspection has no filesystem side effects.
func (d *durableQueuedMkdir) earlyPaths(ctx context.Context) (_ *mkdirRetirement, retErr error) {
	if err := d.j.check(ctx); err != nil {
		return nil, err
	}
	m := d.j.rec
	if !m.validEarlyResources() {
		return nil, errTarget
	}
	if err := d.publicQueueClear(ctx); err != nil {
		return nil, err
	}
	resuming := m.Phase == "retiring_early"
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
	t.stage, err = d.earlyChild(t.p.dir, ".unraid-cli-"+m.ID, m.Stage, resuming)
	if err != nil {
		return nil, err
	}
	if err = mkdirCleanContents(t.stage); err != nil {
		return nil, err
	}
	t.claims, err = mkdirEarlyBucket(d.r.spool, ".unraid-cli-mkdir-claims")
	if err != nil {
		return nil, err
	}
	t.spoolJob, err = d.earlyChild(t.claims, m.ID, m.SpoolJob, resuming)
	if err != nil {
		return nil, err
	}
	// An unrecorded prepared row or public queue-claim means publication
	// cannot be ruled out. Never revoke or remove either in an early phase.
	if err = mkdirCleanContents(t.spoolJob); err != nil {
		return nil, err
	}
	t.anchors, err = mkdirEarlyBucket(filepath.Dir(d.r.anchors), filepath.Base(d.r.anchors))
	if err != nil {
		return nil, err
	}
	t.job, err = d.earlyChild(t.anchors, m.ID, m.AnchorJob, resuming)
	if err != nil {
		return nil, err
	}
	if err = mkdirCleanContents(t.job, "work"); err != nil {
		return nil, err
	}
	if m.Clone != (mkdirObject{}) && !resuming {
		state, err := d.anchorState()
		if err != nil {
			return nil, err
		}
		if state == "attached" {
			// The verified mount holds the marked source already checked for
			// emptiness. The hidden placeholder is checked after unmount.
			return t, nil
		}
	}
	work, err := d.earlyChild(t.job, "work", m.AnchorWork, resuming)
	if err != nil {
		return nil, err
	}
	if work != nil {
		defer work.Close()
	}
	if err = mkdirCleanContents(work); err != nil {
		return nil, err
	}
	return t, nil
}

func (d *durableQueuedMkdir) cleanEarly(ctx context.Context) error {
	t, err := d.earlyPaths(ctx)
	if err != nil {
		return err
	}
	defer t.close()
	j := d.j
	if j.rec.Phase != "retiring_early" {
		if j.rec.Clone != (mkdirObject{}) {
			if err = d.retireUnmount(t.job); err != nil {
				return err
			}
			if err = mkdirSyncDir(t.job); err != nil {
				return err
			}
		}
		if err = mkdirCleanContents(t.stage); err != nil {
			return err
		}
		j.rec.Phase, j.rec.Outcome = "retiring_early", "aborted"
		if err = j.save(); err != nil {
			return err
		}
	}
	if err = d.publicQueueClear(ctx); err != nil {
		return err
	}
	if err = mkdirCleanContents(t.spoolJob); err != nil {
		return err
	}
	if err = d.removePrivateStage(t, true); err != nil {
		return err
	}
	if t.claims != nil {
		if err = mkdirRemoveHeld(t.claims, j.rec.ID, t.spoolJob); err != nil {
			return err
		}
	}
	// Reopen by name before recording completion. Even a newly appeared
	// object in a previously absent bucket must not be classified as gone.
	final, err := d.earlyPaths(ctx)
	if err != nil {
		return err
	}
	defer final.close()
	if final.stage != nil || final.job != nil || final.spoolJob != nil {
		return errTarget
	}
	j.rec.Phase = "aborted"
	return j.save()
}
