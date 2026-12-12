package adapters

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestManagedFillEmptyPreservesNativeInode(t *testing.T) {
	for _, mode := range []string{"deliver", "append before lease", "replacement", "active"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), queueFileName)
			file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			q, _, err := queueSnapshot(file, path)
			if err != nil {
				t.Fatal(err)
			}
			want := mkdirCanonicalRow("/private/missing-job/work")
			other := searchQueueLine("/other", "*.txt")
			lease := fixtureQueueLease{before: func() {
				var e error
				switch mode {
				case "append before lease":
					_, e = file.WriteAt(other, 0)
				case "replacement":
					if e = os.Rename(path, path+".original"); e == nil {
						e = os.WriteFile(path, other, 0600)
					}
				case "active":
					e = os.WriteFile(filepath.Join(filepath.Dir(path), "file.manager.active"), other, 0600)
				}
				if e != nil {
					t.Fatal(e)
				}
			}}
			err = managedFillEmpty(t.Context(), file, path, q.Generation, want, lease)
			if (err == nil) != (mode == "deliver") {
				t.Fatal(mode, err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "deliver":
				original, err := file.Stat()
				if err != nil {
					t.Fatal(err)
				}
				current, err := os.Lstat(path)
				if err != nil || !os.SameFile(original, current) || !bytes.Equal(raw, want) {
					t.Fatal("empty inode was not filled in place", err)
				}
			case "append before lease", "replacement":
				if !bytes.Equal(raw, other) {
					t.Fatal("concurrent native queue was changed")
				}
			case "active":
				if len(raw) != 0 {
					t.Fatal("delivered into an active spool")
				}
			}
		})
	}
}

func TestManagedOfferShortWriteRollbackRequiresExactPrefix(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, queueFileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	prefix := []byte(`{"action":`)
	if _, err = f.WriteAt(prefix, 0); err != nil {
		t.Fatal(err)
	}
	if err = managedUndoPartial(f, path, prefix[:2]); err == nil {
		t.Fatal("removed foreign bytes")
	}
	if err = managedUndoPartial(f, path, prefix); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) != 0 {
		t.Fatal("left partial row", err)
	}
}

func TestManagedOfferRecoveryNeverRedelivers(t *testing.T) {
	f := newManagedOfferEvidenceFixture(t, false)
	ref, err := f.d.acceptManagedOffer(f.ctx)
	if err != nil || ref.Values["state"] != "queued" || ref.Ref != f.d.j.rec.Job {
		t.Fatal(ref, err)
	}
	if err = os.Remove(f.jobs); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	again, err := f.d.acceptManagedOffer(f.ctx)
	if err != nil || !reflect.DeepEqual(again, ref) {
		t.Fatal("lost original enqueue receipt", again, err)
	}
	if _, err = os.Lstat(f.jobs); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("republished consumed row", err)
	}
}

func TestManagedOfferCleanupDiscriminatesUndeliveredAndConsumed(t *testing.T) {
	for _, state := range []string{"private offer", "consumed", "existing empty", "foreign private offer", "revocation interrupted"} {
		t.Run(state, func(t *testing.T) {
			f := newManagedOfferEvidenceFixture(t, state == "existing empty")
			private := filepath.Join(f.spool, managedOfferFile)
			var err error
			switch state {
			case "private offer":
				err = os.Rename(f.jobs, private)
			case "foreign private offer":
				err = os.WriteFile(private, f.row, 0600)
			case "existing empty":
				err = os.Truncate(f.jobs, 0)
			case "revocation interrupted":
				f.d.j.rec.Phase = "revoking_offer"
				if err = f.d.j.save(); err != nil {
					t.Fatal(err)
				}
				fallthrough
			case "consumed":
				err = os.Remove(f.jobs)
			}
			if err != nil {
				t.Fatal(err)
			}
			f.reopen(t)
			err = f.d.cleanManagedOffer(f.ctx)
			if state == "private offer" || state == "revocation interrupted" {
				if err != nil || f.d.j.rec.Phase != "arming" {
					t.Fatal("did not revoke unoffered artifact", err)
				}
				if _, err = os.Lstat(private); !errors.Is(err, fs.ErrNotExist) {
					t.Fatal("private offer retained", err)
				}
			} else if err == nil || f.d.j.rec.Phase != "offering" {
				t.Fatal("ambiguous publication was cleaned", err)
			}
			if state == "foreign private offer" {
				if b, err := os.ReadFile(private); err != nil || !bytes.Equal(b, f.row) {
					t.Fatal("foreign private file changed", err)
				}
			}
			if state == "existing empty" {
				if b, err := os.ReadFile(f.jobs); err != nil || len(b) != 0 {
					t.Fatal("empty queue changed", err)
				}
			} else if state != "foreign private offer" {
				if _, err = os.Lstat(f.jobs); !errors.Is(err, fs.ErrNotExist) {
					t.Fatal("cleanup wrote a public queue", err)
				}
			}
		})
	}
}

func TestManagedOfferStockConsumptionGetsStableAcceptedReceipt(t *testing.T) {
	f := newManagedOfferEvidenceFixture(t, false)
	active := filepath.Join(f.r.spool, "file.manager.active")
	if err := os.WriteFile(active, bytes.TrimSuffix(f.row, []byte{'\n'}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.jobs); err != nil {
		t.Fatal(err)
	}
	q, err := readShareQueue(t.Context(), f.jobs)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := f.d.acceptManagedOffer(f.ctx)
	if err != nil || ref.Values["state"] != "accepted" || ref.Values["generation"] != q.Generation || ref.Ref != f.d.j.rec.Job {
		t.Fatal(ref, err)
	}
	if err = os.Remove(active); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(f.jobs, searchQueueLine("/other-share", "*.txt"), 0600); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	recovered, err := f.d.acceptManagedOffer(f.ctx)
	if err != nil || !reflect.DeepEqual(ref, recovered) {
		t.Fatal("changed historical acceptance", err, recovered)
	}
}

func TestManagedOfferReceiptReadbackRejectsInconsistentQueue(t *testing.T) {
	for _, conflict := range []string{"other inode", "duplicate", "changed canonical"} {
		t.Run(conflict, func(t *testing.T) {
			f := newManagedOfferEvidenceFixture(t, false)
			row := bytes.Clone(f.row)
			switch conflict {
			case "other inode":
				if err := os.Rename(f.jobs, f.jobs+".original"); err != nil {
					t.Fatal(err)
				}
			case "duplicate":
				row = append(row, f.row...)
			case "changed canonical":
				row = bytes.Replace(row, []byte("Create directory"), []byte("Different title"), 1)
			}
			if err := os.WriteFile(f.jobs, row, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := f.d.saveManagedReceipt(f.ctx); err == nil {
				t.Fatal("accepted conflicting queue")
			}
			if f.d.j.rec.OfferReceiptGeneration != "" || f.d.j.rec.OfferReceiptState != "" || f.d.j.rec.Phase != "offering" {
				t.Fatal("persisted an unproven receipt")
			}
		})
	}
}

func TestManagedLegacyOfferReceiptDefaultsToQueued(t *testing.T) {
	f := newManagedOfferEvidenceFixture(t, false)
	m := &f.d.j.rec
	q, err := readShareQueue(t.Context(), f.jobs)
	if err != nil {
		t.Fatal(err)
	}
	m.Phase, m.OfferReceiptGeneration, m.OfferReceiptState = "queued", q.Generation, ""
	if err = f.d.j.save(); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if err = os.Remove(f.jobs); err != nil {
		t.Fatal(err)
	}
	ref, err := f.d.acceptManagedOffer(f.ctx)
	if err != nil || ref.Values["state"] != "queued" || ref.Values["generation"] != q.Generation {
		t.Fatal(ref, err)
	}
}

func TestManagedMoveToAbsentQueuePreservesCompetingWriter(t *testing.T) {
	f := newManagedOfferEvidenceFixture(t, false)
	private := filepath.Join(f.spool, managedOfferFile)
	if err := os.Rename(f.jobs, private); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(private)
	if err != nil {
		t.Fatal(err)
	}
	job, err := f.d.spoolJob(false)
	if err != nil {
		t.Fatal(err)
	}
	defer job.Close()
	spool, err := os.OpenRoot(f.r.spool)
	if err != nil {
		t.Fatal(err)
	}
	defer spool.Close()
	foreign := searchQueueLine("/another-share", "*.log")
	if err = os.WriteFile(f.jobs, foreign, 0600); err != nil {
		t.Fatal(err)
	}
	if err = f.d.moveManagedOffer(spool, job); !errors.Is(err, fs.ErrExist) {
		t.Fatal("failed to preserve competing queue", err)
	}
	b, err := os.ReadFile(f.jobs)
	if err != nil || !bytes.Equal(b, foreign) {
		t.Fatal("competing job changed", err)
	}
	if err = os.Remove(f.jobs); err != nil {
		t.Fatal(err)
	}
	if err = f.d.moveManagedOffer(spool, job); err != nil {
		t.Fatal(err)
	}
	after, err := os.Lstat(f.jobs)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("did not publish bound offer inode", err)
	}
	if _, err = os.Lstat(private); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("private offer remains", err)
	}
}
