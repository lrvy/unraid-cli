package adapters

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

type mkdirEarlyDepth int

const (
	mkdirEarlyPlanned mkdirEarlyDepth = iota
	mkdirEarlyStage
	mkdirEarlyJob
	mkdirEarlyWork
	mkdirEarlyClone
	mkdirEarlySpool
)

type mkdirEarlyFixture struct {
	*mkdirCrashFixture
	job, work, spool string
}

func mkdirFixtureRemove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

// Every recorded inode except the clone comes from a real fixture directory.
// The clone digest models the mount that has since been detached, exposing the
// recorded work mountpoint. This fixture does not exercise the mount syscall.
func newMkdirEarly(t *testing.T, phase string, depth mkdirEarlyDepth) *mkdirEarlyFixture {
	t.Helper()
	f := &mkdirEarlyFixture{mkdirCrashFixture: newMkdirCrashFixture(t)}
	f.r.unmount = func(string, string) error {
		t.Error("attempted to unmount a detached fixture or an unknown occupant")
		return errTarget
	}
	j := f.d.j
	m := &j.rec
	f.job = filepath.Join(f.r.anchors, m.ID)
	f.work = filepath.Join(f.job, "work")
	f.spool = filepath.Join(f.r.spool, ".unraid-cli-mkdir-claims", m.ID)
	mkdirFixtureRemove(t, filepath.Join(f.stage, queuedMkdirLeaf))
	m.Leaf = mkdirObject{}
	m.Phase = phase
	if depth < mkdirEarlyClone {
		m.Clone, m.MountID = mkdirObject{}, ""
	} else {
		m.MountID = storageDigest([]uint64{m.Clone.Mount, m.Clone.Dev, m.Clone.Ino})
	}
	if depth < mkdirEarlyWork {
		mkdirFixtureRemove(t, f.work)
		m.AnchorWork = mkdirObject{}
	}
	if depth < mkdirEarlyJob {
		mkdirFixtureRemove(t, f.job)
		mkdirFixtureRemove(t, f.r.anchors)
		m.AnchorJob = mkdirObject{}
	}
	if depth < mkdirEarlyStage {
		mkdirFixtureRemove(t, f.stage)
		m.Stage = mkdirObject{}
	}
	if depth == mkdirEarlySpool {
		job, err := f.d.spoolJob(true)
		if err != nil {
			t.Fatal(err)
		}
		job.Close()
	}
	if err := j.save(); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	return f
}

func (f *mkdirEarlyFixture) wantAborted(t *testing.T) {
	t.Helper()
	if err := f.d.clean(f.grant); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if m := f.d.j.rec; m.Phase != "aborted" || m.Outcome != "aborted" {
		t.Fatalf("reopened phase %q, outcome %q", m.Phase, m.Outcome)
	}
	for _, p := range []string{f.stage, f.job, f.spool, f.target} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("expected absence of %s, got %v", p, err)
		}
	}
}

func TestMkdirJournalEarlyRecordedPrefixes(t *testing.T) {
	for _, tc := range []struct {
		name, phase string
		depth       mkdirEarlyDepth
	}{
		{"planned without artifacts", "planned", mkdirEarlyPlanned},
		{"entered preparation", "preparing", mkdirEarlyPlanned},
		{"only marked stage", "preparing", mkdirEarlyStage},
		{"only marked stage and job", "quarantined", mkdirEarlyJob},
		{"detached placeholder", "preparing", mkdirEarlyWork},
		{"quarantine after verified clone", "quarantined", mkdirEarlyClone},
		{"durably staged", "staged", mkdirEarlyClone},
		{"arming before spool job", "arming", mkdirEarlyClone},
		{"empty marked spool job", "arming", mkdirEarlySpool},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMkdirEarly(t, tc.phase, tc.depth)
			neighbor := filepath.Join(f.parent, "other-client-data")
			if err := os.WriteFile(neighbor, []byte("preserve"), 0600); err != nil {
				t.Fatal(err)
			}
			f.wantAborted(t)
			if data, err := os.ReadFile(neighbor); err != nil || string(data) != "preserve" {
				t.Fatalf("unrelated client file: %q, %v", data, err)
			}
		})
	}
}

func TestMkdirJournalEarlyRefusesUnprovenObjects(t *testing.T) {
	for _, tc := range []struct {
		name, phase string
		depth       mkdirEarlyDepth
	}{
		{"unrecorded stage", "planned", mkdirEarlyPlanned},
		{"unrecorded job", "preparing", mkdirEarlyStage},
		{"unrecorded work", "preparing", mkdirEarlyJob},
		{"unrecorded spool job", "arming", mkdirEarlyClone},
		{"unrecorded prepared", "arming", mkdirEarlySpool},
		{"active worker", "staged", mkdirEarlyClone},
		{"wrong nonce", "quarantined", mkdirEarlyJob},
		{"unknown visible mountpoint", "preparing", mkdirEarlyWork},
		{"wrong clone inode", "staged", mkdirEarlyClone},
		{"wrong mount digest", "staged", mkdirEarlyClone},
		{"same mount as stage", "staged", mkdirEarlyClone},
		{"missing before retirement", "preparing", mkdirEarlyStage},
		{"unexpected contents", "staged", mkdirEarlyClone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMkdirEarly(t, tc.phase, tc.depth)
			m := &f.d.j.rec
			var foreign string
			switch tc.name {
			case "unrecorded stage":
				f.markedDir(t, f.stage, 0700)
			case "unrecorded job":
				if err := os.Mkdir(f.r.anchors, 0700); err != nil {
					t.Fatal(err)
				}
				f.markedDir(t, f.job, 0700)
			case "unrecorded work":
				f.markedDir(t, f.work, 0700)
			case "unrecorded spool job":
				if err := os.Mkdir(filepath.Dir(f.spool), 0700); err != nil {
					t.Fatal(err)
				}
				f.markedDir(t, f.spool, 0700)
			case "unrecorded prepared":
				foreign = filepath.Join(f.spool, "prepared")
				if err := os.WriteFile(foreign, mkdirCanonicalRow(f.work), 0600); err != nil {
					t.Fatal(err)
				}
			case "active worker":
				foreign = filepath.Join(f.r.spool, "file.manager.active")
				if err := os.WriteFile(foreign, mkdirCanonicalRow(f.work), 0600); err != nil {
					t.Fatal(err)
				}
			case "wrong nonce":
				f.marks[[2]uint64{m.AnchorJob.Dev, m.AnchorJob.Ino}] = "other-intent"
			case "unknown visible mountpoint":
				foreign = filepath.Join(f.r.anchors, "held-work")
				if err := os.Rename(f.work, foreign); err != nil {
					t.Fatal(err)
				}
				f.markedDir(t, f.work, 0700)
			case "wrong clone inode":
				m.Clone.Ino++
				m.MountID = storageDigest([]uint64{m.Clone.Mount, m.Clone.Dev, m.Clone.Ino})
			case "wrong mount digest":
				m.MountID = storageDigest([]string{"different clone"})
			case "same mount as stage":
				m.Clone = m.Stage
				m.MountID = storageDigest([]uint64{m.Clone.Mount, m.Clone.Dev, m.Clone.Ino})
			case "missing before retirement":
				mkdirFixtureRemove(t, f.stage)
			case "unexpected contents":
				foreign = filepath.Join(f.stage, "unowned")
				if err := os.WriteFile(foreign, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.d.j.save(); err != nil {
				t.Fatal(err)
			}
			f.reopen(t)
			before := map[string]fs.FileInfo{}
			dataBefore := map[string][]byte{}
			for _, p := range []string{f.stage, f.job, f.work, f.spool, foreign} {
				if p != "" {
					info, err := os.Lstat(p)
					if err == nil {
						before[p] = info
						if info.Mode().IsRegular() {
							dataBefore[p], err = os.ReadFile(p)
							if err != nil {
								t.Fatal(err)
							}
						}
					} else if !errors.Is(err, fs.ErrNotExist) {
						t.Fatal(err)
					}
				}
			}
			if err := f.d.clean(f.grant); err == nil {
				t.Fatal("cleaned an unproven early transaction")
			}
			for p, want := range before {
				got, err := os.Lstat(p)
				if err != nil || !os.SameFile(got, want) || got.Size() != want.Size() {
					t.Fatalf("lost or changed %s: %v", p, err)
				}
			}
			for p, want := range dataBefore {
				got, err := os.ReadFile(p)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("changed contents of %s: %v", p, err)
				}
			}
			if _, err := os.Lstat(f.target); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("published destination: %v", err)
			}
		})
	}
}

func TestMkdirJournalEarlyRetirementResumes(t *testing.T) {
	for _, removed := range []string{"none", "work", "stage and anchors", "all"} {
		t.Run(removed, func(t *testing.T) {
			f := newMkdirEarly(t, "arming", mkdirEarlySpool)
			f.d.j.rec.Phase, f.d.j.rec.Outcome = "retiring_early", "aborted"
			if err := f.d.j.save(); err != nil {
				t.Fatal(err)
			}
			if removed != "none" {
				mkdirFixtureRemove(t, f.work)
			}
			if removed == "stage and anchors" || removed == "all" {
				mkdirFixtureRemove(t, f.job)
				mkdirFixtureRemove(t, f.stage)
			}
			if removed == "all" {
				mkdirFixtureRemove(t, f.spool)
			}
			f.reopen(t)
			f.wantAborted(t)
		})
	}
}
