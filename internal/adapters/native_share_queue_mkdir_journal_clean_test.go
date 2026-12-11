package adapters

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Use actual private directories and a canonical prepared inode. This fixture
// starts from a detached work mountpoint, as verified by the journal fixture.
func mkdirCleanFixture(t *testing.T, abort bool) (*mkdirCrashFixture, string) {
	t.Helper()
	f := newMkdirCrashFixture(t)
	j := f.d.j
	job, err := f.d.spoolJob(true)
	if err != nil {
		t.Fatal(err)
	}
	defer job.Close()
	canonical := mkdirCanonicalRow(filepath.Join(f.r.anchors, j.rec.ID, "work"))
	if err := job.WriteFile("prepared", canonical, 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := job.Open("prepared")
	if err != nil {
		t.Fatal(err)
	}
	j.rec.Prepared, err = mkdirFileObject(fd)
	fd.Close()
	if err != nil {
		t.Fatal(err)
	}
	if abort {
		if err := os.Remove(filepath.Join(f.stage, queuedMkdirLeaf)); err != nil {
			t.Fatal(err)
		}
		j.rec.Leaf, j.rec.Phase = mkdirObject{}, "armed"
	} else {
		if err := job.Remove("prepared"); err != nil {
			t.Fatal(err)
		}
	}
	if err = j.save(); err != nil {
		t.Fatal(err)
	}
	if !abort {
		if _, err = f.d.Finish(f.grant); err != nil {
			t.Fatal(err)
		}
	}
	f.reopen(t)
	return f, job.Name()
}

func TestMkdirJournalRetiresRecordedPrivateObjects(t *testing.T) {
	for _, outcome := range []string{"committed", "aborted"} {
		t.Run(outcome, func(t *testing.T) {
			f, spool := mkdirCleanFixture(t, outcome == "aborted")
			record := f.d.j.rec
			if outcome == "committed" {
				if err := os.WriteFile(filepath.Join(f.target, "client"), []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.d.clean(f.grant); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{f.stage, filepath.Join(f.r.anchors, record.ID), spool} {
				if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("private object retained at %q: %v", path, err)
				}
			}
			f.reopen(t)
			f.wantEvidence(t, outcome)
			if !reflect.DeepEqual(record.Receipt, f.d.j.rec.Receipt) || f.d.j.rec.Outcome != outcome {
				t.Fatal("lost recorded outcome or receipt")
			}
			if outcome == "committed" {
				f.wantObject(t, f.target, record.Leaf)
				if data, err := os.ReadFile(filepath.Join(f.target, "client")); err != nil || string(data) != "keep" {
					t.Fatal("client content changed", err)
				}
			} else if _, err := os.Lstat(f.target); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("aborted transaction published a target", err)
			}
			if err := os.Mkdir(f.stage, 0700); err != nil {
				t.Fatal(err)
			}
			if err := f.d.clean(f.grant); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(f.stage); err != nil {
				t.Fatal("completed cleanup revisited a reused name", err)
			}
		})
	}
}

func TestMkdirJournalRetirementPreconditions(t *testing.T) {
	for _, failure := range []string{"queue-claim", "wrong mark", "foreign content", "wrong spool inode", "active"} {
		t.Run(failure, func(t *testing.T) {
			f, spool := mkdirCleanFixture(t, true)
			j := f.d.j
			var err error
			switch failure {
			case "queue-claim":
				err = os.WriteFile(filepath.Join(spool, "queue-claim"), []byte("public head"), 0600)
			case "wrong mark":
				delete(f.marks, [2]uint64{j.rec.Stage.Dev, j.rec.Stage.Ino})
			case "foreign content":
				err = os.WriteFile(filepath.Join(f.stage, "unrelated"), []byte("keep"), 0600)
			case "wrong spool inode":
				if err = os.Rename(spool, spool+"-held"); err != nil {
					t.Fatal(err)
				}
				err = os.Mkdir(spool, 0700)
				spool += "-held"
			case "active":
				err = os.WriteFile(filepath.Join(f.r.spool, "file.manager.active"), []byte("busy"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := f.d.clean(f.grant); err == nil {
				t.Fatal("cleanup accepted ambiguous state")
			}
			f.wantObject(t, f.stage, j.rec.Stage)
			f.wantObject(t, filepath.Join(spool, "prepared"), j.rec.Prepared)
			if j.rec.Phase != "armed" {
				t.Fatal("cleanup advanced before checking preconditions", j.rec.Phase)
			}
		})
	}
}

func TestMkdirJournalResumesAfterRevocationAndPartialRemoval(t *testing.T) {
	for _, step := range []string{"revoked", "removed work", "removed revoked"} {
		t.Run(step, func(t *testing.T) {
			f, spool := mkdirCleanFixture(t, true)
			j := f.d.j
			j.rec.Phase, j.rec.Outcome = "aborting", "aborted"
			if err := j.save(); err != nil {
				t.Fatal(err)
			}
			job, err := f.d.spoolJob(false)
			if err != nil {
				t.Fatal(err)
			}
			err = f.d.revokePrepared(job)
			job.Close()
			if err != nil {
				t.Fatal(err)
			}
			id := j.rec.ID
			if step != "revoked" {
				j.rec.Phase = "retiring"
				if err = j.save(); err != nil {
					t.Fatal(err)
				}
				if err = os.Remove(filepath.Join(f.r.anchors, id, "work")); err != nil {
					t.Fatal(err)
				}
			}
			if step == "removed revoked" {
				for _, p := range []string{filepath.Join(f.r.anchors, id), f.stage, filepath.Join(spool, "revoked")} {
					if err = os.Remove(p); err != nil {
						t.Fatal(err)
					}
				}
			}
			f.reopen(t)
			if err := f.d.clean(f.grant); err != nil {
				t.Fatal(err)
			}
			f.reopen(t)
			f.wantEvidence(t, "aborted")
			if _, err := os.Lstat(spool); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("spool job retained", err)
			}
		})
	}
}

func TestMkdirJournalPreservesRevokedRowAfterDetachConflict(t *testing.T) {
	f, spool := mkdirCleanFixture(t, true)
	j := f.d.j
	work := filepath.Join(f.r.anchors, j.rec.ID, "work")
	if err := os.WriteFile(filepath.Join(work, "foreign"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.d.clean(f.grant); err == nil {
		t.Fatal("accepted a nonempty detached mountpoint")
	}
	if _, err := os.Lstat(filepath.Join(spool, "prepared")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("prepared remains claimable", err)
	}
	f.wantObject(t, filepath.Join(spool, "revoked"), j.rec.Prepared)
	f.wantObject(t, f.stage, j.rec.Stage)
	f.reopen(t)
	if err := f.d.clean(f.grant); err == nil {
		t.Fatal("restart skipped the conflicting mountpoint")
	}
	if data, err := os.ReadFile(filepath.Join(work, "foreign")); err != nil || string(data) != "keep" {
		t.Fatal("cleanup changed foreign data", err)
	}
}
