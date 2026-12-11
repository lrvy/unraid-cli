package adapters

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This observer fixture supplies an attached mount identity. The worker, boot
// and mount identity are fixture data; all queue files and mode checks are real.
func managedPresenceFixture(t *testing.T) (*mkdirCrashFixture, ShareQueueDispatch, string) {
	t.Helper()
	f, spoolJob := mkdirCleanFixture(t, true)
	m := &f.d.j.rec
	m.Phase, m.Job = "queued", m.RowHash
	anchor := filepath.Join(f.r.anchors, m.ID, "work")
	fd, err := os.Open(anchor)
	if err != nil {
		t.Fatal(err)
	}
	m.MountID, err = searchRootIdentity(fd)
	fd.Close()
	if err != nil {
		t.Fatal(err)
	}
	m.Clone, m.AnchorWork = m.AnchorWork, m.Clone
	qpath := filepath.Join(f.r.spool, queueFileName)
	if err := os.WriteFile(qpath, f.d.managedRow(), 0600); err != nil {
		t.Fatal(err)
	}
	offer, err := os.Open(qpath)
	if err != nil {
		t.Fatal(err)
	}
	defer offer.Close()
	m.OfferObject, err = mkdirFileObject(offer)
	if err != nil {
		t.Fatal(err)
	}
	q, _, err := queueSnapshot(offer, qpath)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := parseShareQueue(nil, "absent")
	if err != nil {
		t.Fatal(err)
	}
	m.OfferGeneration, m.Generation = empty.Generation, empty.Generation
	r := ShareQueueDispatch{Operation: "mkdir", Share: m.Share, Path: m.Relative, Job: m.Job, Generation: q.Generation}
	return f, r, spoolJob
}

func managedWantPresence(t *testing.T, f *mkdirCrashFixture, r ShareQueueDispatch, want string) {
	t.Helper()
	got, gen, err := f.d.managedPresence(t.Context(), r)
	q, qerr := readShareQueue(t.Context(), filepath.Join(f.r.spool, queueFileName))
	if err != nil || qerr != nil || got != want || gen != q.Generation {
		t.Fatalf("observer returned %q generation %q, err %v; expected %q generation %q, queue error %v", got, gen, err, want, q.Generation, qerr)
	}
}

func TestManagedMkdirStockQueueLifecycle(t *testing.T) {
	f, r, _ := managedPresenceFixture(t)
	managedWantPresence(t, f, r, "queued")
	qpath := filepath.Join(f.r.spool, queueFileName)
	active := filepath.Join(f.r.spool, "file.manager.active")
	if err := os.WriteFile(active, bytes.TrimSuffix(f.d.managedRow(), []byte{'\n'}), 0644); err != nil {
		t.Fatal(err)
	}
	managedWantPresence(t, f, r, "active")
	if err := os.Remove(qpath); err != nil {
		t.Fatal(err)
	}
	managedWantPresence(t, f, r, "active")
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	managedWantPresence(t, f, r, "unknown")
	leaf := filepath.Join(f.stage, queuedMkdirLeaf)
	if err := os.Mkdir(leaf, 0700); err != nil {
		t.Fatal(err)
	}
	managedWantPresence(t, f, r, "unknown")
	if err := os.Chmod(leaf, 0777); err != nil {
		t.Fatal(err)
	}
	// A synthetic mount still cannot establish the kernel clone relation.
	managedWantPresence(t, f, r, "unknown")
	if err := os.WriteFile(filepath.Join(leaf, "data"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	managedWantPresence(t, f, r, "unknown")
}

func TestManagedMkdirRejectsReplacedQueueAndConflictingActive(t *testing.T) {
	for _, tc := range []string{"copied queue", "additional queue row", "unrecorded active with LF", "different active", "extra newline", "writable active", "active hardlink", "wrong target", "wrong worker", "wrong boot", "detached", "unmarked stage", "existing destination"} {
		t.Run(tc, func(t *testing.T) {
			f, r, _ := managedPresenceFixture(t)
			m := &f.d.j.rec
			qpath := filepath.Join(f.r.spool, queueFileName)
			active := filepath.Join(f.r.spool, "file.manager.active")
			row := f.d.managedRow()
			stock := bytes.TrimSuffix(row, []byte{'\n'})
			var err error
			switch tc {
			case "copied queue":
				if err = os.Rename(qpath, qpath+".saved"); err == nil {
					err = os.WriteFile(qpath, row, 0600)
				}
			case "additional queue row":
				err = os.WriteFile(qpath, bytes.Repeat(row, 2), 0600)
			case "unrecorded active with LF":
				err = os.WriteFile(active, row, 0644)
			case "different active":
				err = os.WriteFile(active, []byte("{}"), 0644)
			case "extra newline":
				err = os.WriteFile(active, append(row, '\n'), 0644)
			case "writable active":
				if err = os.WriteFile(active, stock, 0600); err == nil {
					err = os.Chmod(active, 0666)
				}
			case "active hardlink":
				if err = os.WriteFile(active, stock, 0644); err == nil {
					err = os.Link(active, active+".second")
				}
			case "wrong target":
				r.Path += "-different"
			case "wrong worker":
				m.Worker += "-changed"
			case "wrong boot":
				m.Boot += "-changed"
			case "detached":
				m.Clone, m.AnchorWork = m.AnchorWork, m.Clone
			case "unmarked stage":
				delete(f.marks, [2]uint64{m.Stage.Dev, m.Stage.Ino})
			case "existing destination":
				err = os.Mkdir(f.target, 0700)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, _, err := f.d.managedPresence(t.Context(), r); err == nil {
				t.Fatalf("conflict accepted as %q", got)
			}
		})
	}
}

func TestManagedMkdirObservesPreparedActiveAndIsolatedPID(t *testing.T) {
	f, r, job := managedPresenceFixture(t)
	if err := os.Truncate(filepath.Join(f.r.spool, queueFileName), 0); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(f.r.spool, "file.manager.active")
	if err := queueRelocate(filepath.Join(job, "prepared"), active); err != nil {
		t.Fatal(err)
	}
	managedWantPresence(t, f, r, "active")
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.r.spool, "file.manager.pid"), []byte("9"), 0600); err != nil {
		t.Fatal(err)
	}
	managedWantPresence(t, f, r, "unknown")
}

func TestManagedMkdirReplayPreservesUnconsumedOffer(t *testing.T) {
	for _, phase := range []string{"claimed", "dispatching"} {
		t.Run(phase, func(t *testing.T) {
			f, r, job := managedPresenceFixture(t)
			if err := os.Remove(filepath.Join(job, "prepared")); err != nil {
				t.Fatal(err)
			}
			m := &f.d.j.rec
			m.Prepared = mkdirObject{}
			m.Purpose, m.Phase = managedMkdirPurpose, phase
			r.RunID, r.StateDir = strings.Repeat("f", 64), f.state
			m.ConsumerRun, m.ConsumerGeneration = r.RunID, r.Generation
			m.OfferReceiptGeneration = r.Generation
			if err := f.d.j.save(); err != nil {
				t.Fatal(err)
			}
			f.reopen(t)
			ctx := managedMkdirContext(WithShareQueueDirectoryGrant(f.grant, r.Share), startSearch, r)
			ref, err := f.d.advanceManagedStart(ctx, r, false)
			if err != nil || ref.Values["state"] != "unknown" || f.d.j.rec.Phase != phase {
				t.Fatalf("replay advanced an unconsumed offer: %v %v phase %q", ref, err, f.d.j.rec.Phase)
			}
			queued, gen, err := f.d.managedQueueSnapshot()
			if err != nil || !queued || gen != r.Generation {
				t.Fatalf("original offered row changed on replay: %v %v %v", queued, gen, err)
			}
			for _, name := range []string{filepath.Join(job, "prepared"), filepath.Join(f.r.spool, "file.manager.active")} {
				if _, err := os.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("unexpected native delivery during replay: %v", err)
				}
			}
		})
	}
}
