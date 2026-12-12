package adapters

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func newCancelRetireFixture(t *testing.T) *mkdirCrashFixture {
	t.Helper()
	f := newMkdirCrashFixture(t)
	m := &f.d.j.rec
	m.Purpose, m.Job, m.OfferGeneration = managedMkdirPurpose, m.RowHash, m.Generation
	m.Phase, m.CancelResult = "retiring_cancel", "abandoned"
	m.CancelRun, m.CancelGeneration = strings.Repeat("9", 64), m.Generation
	m.MountID = storageDigest([]uint64{m.Clone.Mount, m.Clone.Dev, m.Clone.Ino})
	job, err := f.d.spoolJob(true)
	if err != nil {
		t.Fatal(err)
	}
	job.Close()
	if err := f.d.j.save(); err != nil {
		t.Fatal(err)
	}
	return f
}

func cancelFixtureBase(t *testing.T, f *mkdirCrashFixture) *os.Root {
	t.Helper()
	b, err := os.OpenRoot(f.r.anchors)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return b
}

func TestManagedMkdirCancelBarrier(t *testing.T) {
	f := newCancelRetireFixture(t)
	b := cancelFixtureBase(t, f)
	m := f.d.j.rec
	oldPath := filepath.Join(f.r.anchors, m.ID)
	latePath := filepath.Join(oldPath, "work", queuedMkdirLeaf)
	oldWork, err := os.Stat(filepath.Dir(latePath))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.d.installCancelBarrier(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(latePath, 0777); err == nil {
		t.Fatal("stock recursive mkdir traversed the cancellation barrier")
	}
	st, err := os.Lstat(oldPath)
	if err != nil || st.Mode() != 0600 {
		t.Fatalf("expected regular private barrier: %v, %v", st, err)
	}
	now, err := os.Stat(filepath.Join(f.r.anchors, ".retire-"+m.ID, "work"))
	if err != nil || !os.SameFile(oldWork, now) {
		t.Fatalf("original work was lost: %v, %v", now, err)
	}
	f.reopen(t)
	if err := f.d.installCancelBarrier(t.Context(), b); err != nil {
		t.Fatalf("reopened cancellation barrier: %v", err)
	}
	after, err := os.Stat(oldPath)
	if err != nil || !os.SameFile(st, after) {
		t.Fatalf("replay changed the barrier: %v", err)
	}
}

func TestManagedMkdirCancelBarrierRefusesUnboundObjects(t *testing.T) {
	for _, fault := range []string{"parked symlink", "wrong existing marker", "replacement work", "lost source mark", "substituted barrier"} {
		t.Run(fault, func(t *testing.T) {
			f := newCancelRetireFixture(t)
			b := cancelFixtureBase(t, f)
			m := f.d.j.rec
			id := filepath.Join(f.r.anchors, m.ID)
			parked := filepath.Join(f.r.anchors, ".retire-"+m.ID)
			switch fault {
			case "parked symlink":
				if err := os.Symlink(id, parked); err != nil {
					t.Fatal(err)
				}
			case "wrong existing marker":
				if err := os.WriteFile(parked, []byte("not this journal"), 0600); err != nil {
					t.Fatal(err)
				}
			case "replacement work":
				work := filepath.Join(id, "work")
				if err := os.Rename(work, work+"-keep"); err != nil {
					t.Fatal(err)
				}
				f.markedDir(t, work, 0700)
			case "lost source mark":
				delete(f.marks, [2]uint64{m.AnchorWork.Dev, m.AnchorWork.Ino})
			case "substituted barrier":
				if err := f.d.installCancelBarrier(t.Context(), b); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(id, id+"-keep"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(id, f.d.cancelMarkerBytes(), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Stat(id)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.d.installCancelBarrier(t.Context(), b); err == nil {
				t.Fatal("accepted unbound cancellation state")
			}
			after, err := os.Stat(id)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("unauthenticated anchor replaced: %v", err)
			}
		})
	}
}

func TestManagedMkdirCancelReapStage(t *testing.T) {
	for _, fault := range []string{"certified empty leaf", "other nonce", "other inode", "contents", "sibling", "unknown leaf"} {
		t.Run(fault, func(t *testing.T) {
			f := newCancelRetireFixture(t)
			leaf := filepath.Join(f.stage, queuedMkdirLeaf)
			m := &f.d.j.rec
			switch fault {
			case "other nonce":
				f.marks[[2]uint64{m.Leaf.Dev, m.Leaf.Ino}] = m.ID
			case "other inode":
				if err := os.Rename(leaf, filepath.Join(f.parent, "preserve")); err != nil {
					t.Fatal(err)
				}
				f.markedDir(t, leaf, 0777)
			case "contents":
				if err := os.WriteFile(filepath.Join(leaf, "preserve"), []byte("client data"), 0600); err != nil {
					t.Fatal(err)
				}
			case "sibling":
				if err := os.WriteFile(filepath.Join(f.stage, "preserve"), []byte("client data"), 0600); err != nil {
					t.Fatal(err)
				}
			case "unknown leaf":
				m.Leaf = mkdirObject{}
			}
			// An unrelated occupant at the public target must survive private retirement.
			if err := os.WriteFile(f.target, []byte("existing destination"), 0600); err != nil {
				t.Fatal(err)
			}
			p, err := f.d.bound()
			if err != nil {
				t.Fatal(err)
			}
			defer p.dir.Close()
			before, err := os.Stat(leaf)
			if err != nil {
				t.Fatal(err)
			}
			err = f.d.cancelReapStage(p)
			if fault == "certified empty leaf" {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(f.stage); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("stage still present: %v", err)
				}
				if err := f.d.cancelReapStage(p); err != nil {
					t.Fatalf("replay: %v", err)
				}
			} else {
				if err == nil {
					t.Fatal("reaped unproven stage")
				}
				after, err := os.Stat(leaf)
				if err != nil || !os.SameFile(before, after) {
					t.Fatalf("original leaf changed: %v", err)
				}
			}
			if raw, err := os.ReadFile(f.target); err != nil || string(raw) != "existing destination" {
				t.Fatalf("public destination changed: %v", err)
			}
		})
	}
}

func TestManagedMkdirCancelResumeBeforeExchange(t *testing.T) {
	f := newCancelRetireFixture(t)
	base := cancelFixtureBase(t, f)
	m := f.d.j.rec
	parked := ".retire-" + m.ID
	if err := f.d.prepareCancelMarker(base, parked); err != nil {
		t.Fatal(err)
	}
	first, err := base.Stat(parked)
	if err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if err := f.d.installCancelBarrier(t.Context(), base); err != nil {
		t.Fatal(err)
	}
	now, err := base.Stat(m.ID)
	if err != nil || !os.SameFile(first, now) {
		t.Fatal("did not publish saved barrier", err)
	}
}

func TestManagedMkdirCancelRetirement(t *testing.T) {
	f := newCancelRetireFixture(t)
	m := &f.d.j.rec
	req := ShareQueueDispatch{RunID: m.CancelRun, Generation: m.CancelGeneration, Job: m.Job, Share: m.Share, Path: m.Relative, Operation: "mkdir", StateDir: f.state}
	queueGrant := WithGrant(t.Context(), undoShareQueue, []string{"host", "share:" + m.Share})
	if err := f.d.retireManagedCancel(managedMkdirContext(queueGrant, undoShareQueue, req)); err == nil {
		t.Fatal("retired without independent directory permission")
	}
	ctx := managedMkdirContext(WithShareQueueDirectoryGrant(queueGrant, m.Share), undoShareQueue, req)
	if err := os.WriteFile(filepath.Join(f.r.spool, "file.manager.active"), []byte("active"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.d.retireManagedCancel(ctx); err == nil {
		t.Fatal("retired an active spool")
	}
	if m.Tombstone != (mkdirObject{}) {
		t.Fatal("blocked attempts allocated a tombstone")
	}
	if err := os.Remove(filepath.Join(f.r.spool, "file.manager.active")); err != nil {
		t.Fatal(err)
	}
	if err := f.d.retireManagedCancel(ctx); err != nil {
		t.Fatalf("private retirement: %v", err)
	}
	for _, path := range []string{f.stage, filepath.Join(f.r.anchors, ".retire-"+m.ID), filepath.Join(f.r.spool, ".unraid-cli-mkdir-claims", m.ID), f.target} {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected absence of %s: %v", path, err)
		}
	}
	f.reopen(t)
	if err := f.d.retireManagedCancel(ctx); err != nil {
		t.Fatalf("retirement replay: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(f.r.anchors, m.ID, "work", queuedMkdirLeaf), 0777); err == nil {
		t.Fatal("late native mkdir -p succeeded after retirement")
	}
}

func TestManagedMkdirCancelBusyClone(t *testing.T) {
	f := newCancelRetireFixture(t)
	b := cancelFixtureBase(t, f)
	m := &f.d.j.rec
	work := filepath.Join(f.r.anchors, m.ID, "work")
	source, err := os.Open(work)
	if err != nil {
		t.Fatal(err)
	}
	m.MountID, err = searchRootIdentity(source)
	source.Close()
	if err != nil {
		t.Fatal(err)
	}
	// Model the attached mount as the current work inode and force the
	// ordinary unmount to report a still-open worker descriptor.
	m.Clone, m.AnchorWork = m.AnchorWork, m.Clone
	attempts := 0
	f.d.r.unmount = func(path, mount string) error {
		if path != work || mount != m.MountID {
			t.Fatal("unmount targeted a different object")
		}
		attempts++
		return syscall.EBUSY
	}
	if err := f.d.installCancelBarrier(t.Context(), b); !errors.Is(err, syscall.EBUSY) || attempts != 1 {
		t.Fatalf("busy clone: attempts %d, error %v", attempts, err)
	}
	if st, err := b.Lstat(m.ID); err != nil || !st.IsDir() {
		t.Fatalf("busy anchor was exchanged: %v, %v", st, err)
	}
	f.wantObject(t, f.stage, m.Stage)
}

func TestManagedMkdirCancelDuplicateBarrier(t *testing.T) {
	f := newCancelRetireFixture(t)
	b := cancelFixtureBase(t, f)
	if err := f.d.installCancelBarrier(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	m := f.d.j.rec
	id := filepath.Join(f.r.anchors, m.ID)
	if err := os.Link(id, id+"-link"); err != nil {
		t.Fatal(err)
	}
	if err := f.d.installCancelBarrier(t.Context(), b); err == nil {
		t.Fatal("accepted multiply-linked tombstone")
	}
	f.wantObject(t, f.stage, m.Stage)
}

func TestManagedMkdirCancelLateActive(t *testing.T) {
	f := newCancelRetireFixture(t)
	m := f.d.j.rec
	request := ShareQueueDispatch{RunID: m.CancelRun, StateDir: f.state, Generation: m.CancelGeneration, Job: m.Job, Operation: "mkdir", Share: m.Share, Path: m.Relative}
	ctx := managedMkdirContext(WithShareQueueDirectoryGrant(WithGrant(t.Context(), undoShareQueue, []string{"host", "share:" + m.Share}), m.Share), undoShareQueue, request)
	public := filepath.Join(f.r.anchors, m.ID)
	active := filepath.Join(f.r.spool, "file.manager.active")
	wroteLateRow := false
	has := f.d.j.has
	f.d.j.has = func(fd *os.File, nonce string) (bool, error) {
		key, err := mkdirFixtureInode(fd)
		if err != nil {
			return false, err
		}
		// A stock reader retained the row in memory and writes active only
		// after the tombstone is visible and the old job is authenticated.
		if key == [2]uint64{m.AnchorJob.Dev, m.AnchorJob.Ino} && !wroteLateRow {
			st, err := os.Lstat(public)
			if err != nil {
				t.Fatal(err)
			}
			if st.Mode().IsRegular() {
				wroteLateRow = true
				if err := os.WriteFile(active, mkdirCanonicalRow(filepath.Join(public, "work")), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		return has(fd, nonce)
	}
	if err := f.d.retireManagedCancel(ctx); err == nil || !wroteLateRow {
		t.Fatalf("late active row: injected %v, err %v", wroteLateRow, err)
	}
	f.wantObject(t, f.stage, m.Stage)
	if err := os.MkdirAll(filepath.Join(public, "work", queuedMkdirLeaf), 0777); err == nil {
		t.Fatal("late stock row reached retired anchor")
	}
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	if err := f.d.retireManagedCancel(ctx); err != nil {
		t.Fatalf("retry after late active row: %v", err)
	}
}
