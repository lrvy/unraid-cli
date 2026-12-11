package adapters

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

type managedOfferEvidenceFixture struct {
	*mkdirCrashFixture
	ctx         context.Context
	jobs, spool string
	row         []byte
}

func newManagedOfferEvidenceFixture(t *testing.T, existing bool) *managedOfferEvidenceFixture {
	t.Helper()
	f := &managedOfferEvidenceFixture{mkdirCrashFixture: newMkdirCrashFixture(t)}
	j := f.d.j
	if err := os.Remove(filepath.Join(f.stage, queuedMkdirLeaf)); err != nil {
		t.Fatal(err)
	}
	j.rec.Leaf = mkdirObject{}
	j.rec.Purpose, j.rec.Phase = managedMkdirPurpose, "offering"
	f.jobs = filepath.Join(f.r.spool, queueFileName)
	if existing {
		if err := os.WriteFile(f.jobs, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	before, err := readShareQueue(t.Context(), f.jobs)
	if err != nil {
		t.Fatal(err)
	}
	j.rec.Job, j.rec.Generation, j.rec.OfferGeneration = j.rec.RowHash, before.Generation, before.Generation
	f.row = f.d.managedRow()
	job, err := f.d.spoolJob(true)
	if err != nil {
		t.Fatal(err)
	}
	f.spool = job.Name()
	job.Close()
	if err = os.WriteFile(f.jobs, f.row, 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := os.Open(f.jobs)
	if err != nil {
		t.Fatal(err)
	}
	j.rec.OfferObject, err = mkdirFileObject(fd)
	fd.Close()
	if err != nil {
		t.Fatal(err)
	}
	if existing {
		j.rec.OfferEmpty = j.rec.OfferObject
	}
	if err = j.save(); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	m := f.d.j.rec
	req := ShareQueueDispatch{Operation: "mkdir", RunID: m.Run, Share: m.Share, Path: m.Relative, Generation: m.Generation}
	grant := WithGrant(t.Context(), enqueueSearch, []string{"host", "share:" + m.Share})
	f.ctx = managedMkdirContext(WithShareQueueDirectoryGrant(grant, m.Share), enqueueSearch, req)
	return f
}

func (f *managedOfferEvidenceFixture) want(t *testing.T, live, historical string) {
	t.Helper()
	before, err := f.d.j.dir.ReadFile("intent")
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.d.managedOfferObservation(f.ctx)
	if got != live || (got != "uncertain" && err != nil) {
		t.Fatalf("public observation %q, error %v; want %q", got, err, live)
	}
	got, err = f.d.managedOfferState(f.ctx)
	if got != historical || (got != "uncertain" && err != nil) {
		t.Fatalf("delivery state %q, error %v; want %q", got, err, historical)
	}
	after, err := f.d.j.dir.ReadFile("intent")
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("observing delivery changed the durable intent", err)
	}
}

func TestManagedOfferEvidenceNativeTransitions(t *testing.T) {
	for _, kind := range []string{"absent jobs", "existing empty jobs"} {
		t.Run(kind, func(t *testing.T) {
			f := newManagedOfferEvidenceFixture(t, kind == "existing empty jobs")
			f.want(t, "queued", "queued")
			// Stock copies the first line, then removes it from the queue.
			active := filepath.Join(f.r.spool, "file.manager.active")
			if err := os.WriteFile(active, bytes.TrimSuffix(f.row, []byte{'\n'}), 0600); err != nil {
				t.Fatal(err)
			}
			f.want(t, "active", "queued")
			if err := os.Remove(f.jobs); err != nil {
				t.Fatal(err)
			}
			f.want(t, "active", "queued")
			if err := os.Remove(active); err != nil {
				t.Fatal(err)
			}
			// Missing volatile files and an empty stage alone prove nothing.
			f.want(t, "uncertain", "uncertain")
		})
	}
}

func TestManagedOfferEvidenceOtherPublicWork(t *testing.T) {
	f := newManagedOfferEvidenceFixture(t, false)
	other := searchQueueLine(filepath.Join(f.parent, "separate-folder"), "*.txt")
	if err := os.WriteFile(f.jobs, append(bytes.Clone(f.row), other...), 0600); err != nil {
		t.Fatal(err)
	}
	f.want(t, "queued", "queued")
	active := filepath.Join(f.r.spool, "file.manager.active")
	if err := os.WriteFile(active, bytes.TrimSuffix(other, []byte{'\n'}), 0600); err != nil {
		t.Fatal(err)
	}
	f.want(t, "busy", "queued")
	if err := os.Remove(f.jobs); err != nil {
		t.Fatal(err)
	}
	f.want(t, "uncertain", "uncertain")
}

func TestManagedOfferEvidenceRefusesConflicts(t *testing.T) {
	for _, conflict := range []string{"replacement queue", "duplicate row", "altered row", "private offer", "unrecorded claim", "bad active", "foreign OfferEmpty", "lost original empty identity", "stale generation", "wrong job", "foreign boot", "missing grant", "unmounted stage result"} {
		t.Run(conflict, func(t *testing.T) {
			f := newManagedOfferEvidenceFixture(t, true)
			j := f.d.j
			var err error
			switch conflict {
			case "replacement queue":
				if err = os.Rename(f.jobs, f.jobs+"-held"); err == nil {
					err = os.WriteFile(f.jobs, f.row, 0600)
				}
			case "duplicate row":
				err = os.WriteFile(f.jobs, bytes.Repeat(f.row, 2), 0600)
			case "altered row":
				err = os.WriteFile(f.jobs, append([]byte{' '}, f.row...), 0600)
			case "private offer", "unrecorded claim":
				name := "offer"
				if conflict == "unrecorded claim" {
					name = "queue-claim"
				}
				err = os.WriteFile(filepath.Join(f.spool, name), f.row, 0600)
			case "bad active":
				err = os.WriteFile(filepath.Join(f.r.spool, "file.manager.active"), []byte("{"), 0600)
			case "foreign OfferEmpty":
				j.rec.OfferEmpty.Ino++
			case "lost original empty identity":
				j.rec.OfferEmpty = mkdirObject{}
			case "stale generation":
				j.rec.OfferGeneration = strings.Repeat("9", 64)
			case "wrong job":
				j.rec.Job = strings.Repeat("9", 64)
			case "foreign boot":
				j.boot = func() (string, error) { return "other-boot", nil }
			case "missing grant":
				f.ctx = managedMkdirContext(t.Context(), enqueueSearch, ShareQueueDispatch{})
			case "unmounted stage result":
				if err = os.Remove(f.jobs); err == nil {
					path := filepath.Join(f.stage, queuedMkdirLeaf)
					if err = os.Mkdir(path, 0700); err == nil {
						err = os.Chmod(path, 0777)
					}
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			f.want(t, "uncertain", "uncertain")
		})
	}
}

func TestManagedOfferEvidenceDurableReceipt(t *testing.T) {
	f := newManagedOfferEvidenceFixture(t, false)
	j := f.d.j
	j.rec.Phase, j.rec.OfferReceiptGeneration = "queued", strings.Repeat("2", 64)
	if err := j.save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.jobs); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	f.want(t, "uncertain", "queued")
	j = f.d.j
	j.rec.OfferReceiptState = "queued"
	if err := j.save(); err != nil {
		t.Fatal(err)
	}
	f.want(t, "uncertain", "queued")
	j.rec.ConsumerRun, j.rec.ConsumerGeneration = strings.Repeat("4", 64), strings.Repeat("5", 64)
	j.rec.Phase, j.rec.OfferReceiptState = "committed", "accepted"
	if err := j.save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.spool); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	f.want(t, "uncertain", "accepted")
	m := f.d.j.rec
	req := ShareQueueDispatch{Operation: "mkdir", RunID: m.ConsumerRun, Share: m.Share, Path: m.Relative, Job: m.Job, Generation: m.ConsumerGeneration}
	start := WithShareQueueDirectoryGrant(WithGrant(t.Context(), startSearch, []string{"host", "share:" + m.Share}), m.Share)
	f.ctx = managedMkdirContext(start, startSearch, req)
	f.want(t, "uncertain", "accepted")
	req.RunID = strings.Repeat("6", 64)
	f.ctx = managedMkdirContext(start, startSearch, req)
	f.want(t, "uncertain", "uncertain")
}

// Real mount IDs and the original visible inode are needed to positively prove
// an already consumed stock row from its effect. The worker result is created
// at the same fixed private leaf as in the real file-manager transaction.
func TestManagedOfferEvidenceKernelCompleted(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" || os.Geteuid() != 0 {
		t.Skip("requires Linux/amd64 root in a private mount namespace")
	}
	f := newManagedOfferEvidenceFixture(t, false)
	j := f.d.j
	source, err := os.Open(f.stage)
	if err != nil {
		t.Fatal(err)
	}
	anchor := filepath.Join(f.r.anchors, j.rec.ID, "work")
	mountID, err := mountQueuedMkdir(source, anchor)
	source.Close()
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skip("scratch clone requires CAP_SYS_ADMIN")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unmountQueuedMkdir(anchor, mountID); err != nil {
			t.Error(err)
		}
	})
	fd, err := os.Open(anchor)
	if err != nil {
		t.Fatal(err)
	}
	j.rec.Clone, err = mkdirFileObject(fd)
	fd.Close()
	if err != nil {
		t.Fatal(err)
	}
	j.rec.MountID = mountID
	if err = j.save(); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(f.jobs); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(anchor, queuedMkdirLeaf)
	if err = os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(target, 0777); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	f.want(t, "completed", "queued")
	foreign := filepath.Join(target, "foreign")
	if err = os.WriteFile(foreign, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	f.want(t, "uncertain", "uncertain")
	if err = os.Remove(foreign); err != nil {
		t.Fatal(err)
	}
	f.want(t, "completed", "queued")
	public, err := readShareQueue(t.Context(), f.jobs)
	if err != nil || len(public.Items) != 0 {
		t.Fatal("expected consumed queue", err)
	}
	privateLeaf, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"accept", "replay after reopening"} {
		if step == "replay after reopening" {
			f.reopen(t)
		}
		receipt, err := f.d.acceptManagedOffer(f.ctx)
		if err != nil || receipt.Values["state"] != "accepted" || receipt.Values["generation"] != public.Generation || receipt.Ref != f.d.j.rec.Job {
			t.Fatalf("%s consumed effect receipt: %+v, error %v", step, receipt, err)
		}
		f.want(t, "completed", "accepted")
		for _, name := range []string{f.jobs, filepath.Join(f.r.spool, "file.manager.active"), filepath.Join(f.spool, "offer"), f.target} {
			if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s published %s: %v", step, name, err)
			}
		}
		now, err := os.Stat(target)
		if err != nil || !os.SameFile(now, privateLeaf) {
			t.Fatalf("%s changed private worker result: %v", step, err)
		}
	}
}

func TestManagedOfferReceiptSnapshot(t *testing.T) {
	f := newManagedOfferEvidenceFixture(t, false)
	read := func(queued bool) {
		t.Helper()
		public, err := readShareQueue(t.Context(), f.jobs)
		if err != nil {
			t.Fatal(err)
		}
		gen, got, err := f.d.managedReceiptSnapshot(f.ctx)
		if err != nil || gen != public.Generation || got != queued {
			t.Fatalf("receipt snapshot: queued %v, generation %q, error %v; want %v, %q", got, gen, err, queued, public.Generation)
		}
	}
	read(true)
	other := searchQueueLine(filepath.Join(f.parent, "separate-folder"), "*.txt")
	if err := os.WriteFile(f.jobs, append(bytes.Clone(f.row), other...), 0600); err != nil {
		t.Fatal(err)
	}
	read(true)
	if err := os.WriteFile(f.jobs, other, 0600); err != nil {
		t.Fatal(err)
	}
	read(false)
	if err := os.Truncate(f.jobs, 0); err != nil {
		t.Fatal(err)
	}
	read(false)
	if err := os.Rename(f.jobs, f.jobs+"-held"); err != nil {
		t.Fatal(err)
	}
	read(false)
	if err := os.WriteFile(f.jobs, f.row, 0600); err != nil {
		t.Fatal(err)
	}
	if gen, _, err := f.d.managedReceiptSnapshot(f.ctx); err == nil || gen != "" {
		t.Fatal("treated a replacement queue containing the managed job as a valid receipt")
	}
}
