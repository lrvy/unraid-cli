package adapters

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// The journal, share, inodes, lock and exclusive rename use the local filesystem.
// Only the boot ID, worker and privileged trusted.* attributes are fixtures.
type mkdirCrashFixture struct {
	*mkdirFixture
	d            durableQueuedMkdir
	state, stage string
	marks        map[[2]uint64]string
}

func mkdirFixtureInode(fd *os.File) ([2]uint64, error) {
	st, err := fd.Stat()
	if err != nil {
		return [2]uint64{}, err
	}
	s := st.Sys().(*syscall.Stat_t)
	return [2]uint64{uint64(s.Dev), s.Ino}, nil
}

func (f *mkdirCrashFixture) attach(j *mkdirIntentJournal) {
	j.boot = func() (string, error) { return "fa516abf-4c4c-402b-b0de-a0a388430905", nil }
	j.has = func(fd *os.File, nonce string) (bool, error) {
		key, err := mkdirFixtureInode(fd)
		if err != nil {
			return false, err
		}
		stored, ok := f.marks[key]
		if ok && stored != nonce {
			return false, syscall.EEXIST
		}
		return ok, nil
	}
	j.mark = func(fd *os.File, nonce string) error {
		key, err := mkdirFixtureInode(fd)
		if err != nil {
			return err
		}
		if _, err = j.has(fd, nonce); err != nil {
			return err
		}
		f.marks[key] = nonce
		return nil
	}
	f.d = durableQueuedMkdir{j: j, n: f.n, r: f.r}
}

func (f *mkdirCrashFixture) markedDir(t *testing.T, path string, perm fs.FileMode) mkdirObject {
	t.Helper()
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
	fd, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	if err := f.d.j.mark(fd, f.d.j.rec.Nonce); err != nil {
		t.Fatal(err)
	}
	obj, err := mkdirFileObject(fd)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func newMkdirCrashFixture(t *testing.T) *mkdirCrashFixture {
	t.Helper()
	f := &mkdirCrashFixture{mkdirFixture: queuedMkdirFixture(t), state: t.TempDir(), marks: make(map[[2]uint64]string)}
	if err := os.Chmod(f.state, 0700); err != nil {
		t.Fatal(err)
	}
	worker := strings.Repeat("b", 64)
	f.r.worker = func() (string, error) { return worker, nil }
	const share, relative = "Media", "album/wanted"
	root, dst, err := f.r.endpoints(f.n, share, relative)
	if err != nil {
		t.Fatalf("pin endpoints: %v", err)
	}
	defer root.Close()
	defer dst.dir.Close()
	run := strings.Repeat("a", 64)
	j, err := mkdirOpenJournal(f.state, run, true)
	if err != nil {
		t.Fatalf("create journal: %v", err)
	}
	f.attach(j)
	t.Cleanup(func() { f.d.Close() })
	id := disk.ID()
	anchor := filepath.Join(f.r.anchors, id, "work")
	j.rec = mkdirIntent{Run: run, ID: id, Nonce: disk.ID(), Share: share, Relative: relative, Worker: worker,
		Generation: strings.Repeat("c", 64), Job: strings.Repeat("d", 64), Phase: "sealed", RowHash: mkdirRowHash(mkdirCanonicalRow(anchor))}
	j.rec.Boot, _ = j.boot()
	if j.rec.Root, err = mkdirRootObject(root); err != nil {
		t.Fatalf("read root identity: %v", err)
	}
	if j.rec.Parent, err = mkdirRootObject(dst.dir); err != nil {
		t.Fatalf("read parent identity: %v", err)
	}
	if j.rec.Version, err = queuedMkdirFingerprint(share, relative, worker, root, dst); err != nil {
		t.Fatalf("fingerprint target: %v", err)
	}
	f.stage = filepath.Join(f.parent, ".unraid-cli-"+id)
	j.rec.Stage = f.markedDir(t, f.stage, 0700)
	j.rec.Leaf = f.markedDir(t, filepath.Join(f.stage, queuedMkdirLeaf), 0777)
	if err = os.Mkdir(f.r.anchors, 0700); err != nil {
		t.Fatalf("create anchors: %v", err)
	}
	j.rec.AnchorJob = f.markedDir(t, filepath.Dir(anchor), 0700)
	j.rec.AnchorWork = f.markedDir(t, anchor, 0700)
	j.rec.Clone = mkdirObject{Mount: j.rec.Stage.Mount + 1, Dev: j.rec.Stage.Dev, Ino: j.rec.Stage.Ino}
	j.rec.MountID = strings.Repeat("e", 64)
	if err = j.save(); err != nil {
		t.Fatalf("persist sealed journal: %v", err)
	}
	f.reopen(t)
	return f
}

func (f *mkdirCrashFixture) reopen(t *testing.T) {
	t.Helper()
	run := f.d.j.rec.Run
	f.d.Close()
	j, err := mkdirOpenJournal(f.state, run, false)
	if err != nil {
		t.Fatalf("reopen journal: %v", err)
	}
	f.attach(j)
}

func (f *mkdirCrashFixture) wantEvidence(t *testing.T, state string) {
	t.Helper()
	e, err := f.d.evidence(f.grant)
	if e.State != state || (err != nil && state != "uncertain") {
		t.Fatalf("recovery evidence: state %q, error %v, want %q", e.State, err, state)
	}
}

func (f *mkdirCrashFixture) wantObject(t *testing.T, path string, want mkdirObject) {
	t.Helper()
	fd, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	got, err := mkdirFileObject(fd)
	if err != nil || got != want {
		t.Fatalf("unexpected inode for %s: %+v, %v, want %+v", path, got, err, want)
	}
}

func TestMkdirJournalSealedCrashRecovery(t *testing.T) {
	for _, crash := range []string{"before rename", "after rename"} {
		t.Run(crash, func(t *testing.T) {
			f := newMkdirCrashFixture(t)
			leaf := f.d.j.rec.Leaf
			if crash == "after rename" {
				if err := os.Rename(filepath.Join(f.stage, queuedMkdirLeaf), f.target); err != nil {
					t.Fatal(err)
				}
				f.reopen(t)
				f.wantEvidence(t, "committed")
			} else {
				f.wantEvidence(t, "finalizable")
				if _, err := os.Lstat(f.target); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("observation published or lost target: %v", err)
				}
			}
			ref, err := f.d.Finish(f.grant)
			if err != nil || ref.Ref == "" || ref.Values["state"] != "created" {
				t.Fatalf("finish: receipt %+v, error %v", ref, err)
			}
			f.wantObject(t, f.target, leaf)
			f.reopen(t)
			f.wantEvidence(t, "committed")
			if f.d.j.rec.Phase != "committed" || !reflect.DeepEqual(f.d.j.rec.Receipt, ref) {
				t.Fatalf("reopened journal: phase %q, receipt %+v", f.d.j.rec.Phase, f.d.j.rec.Receipt)
			}
		})
	}
}

func TestMkdirJournalRefusesConflictingDestination(t *testing.T) {
	for _, change := range []string{"occupied name", "different inode with same nonce", "matching inode with other nonce", "matching inode with missing nonce"} {
		t.Run(change, func(t *testing.T) {
			f := newMkdirCrashFixture(t)
			f.wantEvidence(t, "finalizable")
			leafPath := filepath.Join(f.stage, queuedMkdirLeaf)
			want := f.d.j.rec.Leaf
			switch change {
			case "occupied name":
				want = f.markedDir(t, f.target, 0777)
			case "different inode with same nonce":
				if err := os.Rename(leafPath, filepath.Join(f.parent, "moved-by-admin")); err != nil {
					t.Fatal(err)
				}
				want = f.markedDir(t, f.target, 0777)
			default:
				if err := os.Rename(leafPath, f.target); err != nil {
					t.Fatal(err)
				}
				key := [2]uint64{want.Dev, want.Ino}
				if change == "matching inode with other nonce" {
					f.marks[key] = disk.ID()
				} else {
					delete(f.marks, key)
				}
			}
			f.reopen(t)
			marksBefore := maps.Clone(f.marks)
			f.wantEvidence(t, "uncertain")
			if _, err := f.d.Finish(f.grant); err == nil {
				t.Fatal("published or adopted a conflicting destination")
			}
			f.wantObject(t, f.target, want)
			st, err := os.Stat(f.target)
			if err != nil || st.Mode() != os.ModeDir|0777 || !maps.Equal(marksBefore, f.marks) {
				t.Fatalf("recovery altered conflicting destination attributes: info %v, error %v", st, err)
			}
			entries, err := os.ReadDir(f.target)
			if err != nil || len(entries) != 0 {
				t.Fatalf("recovery altered conflicting destination contents: %v, %v", entries, err)
			}
			if change == "occupied name" {
				f.wantObject(t, leafPath, f.d.j.rec.Leaf)
			}
		})
	}
}

func TestMkdirJournalRecoveryBoundaries(t *testing.T) {
	f := newMkdirCrashFixture(t)
	if j, err := mkdirOpenJournal(f.state, f.d.j.rec.Run, false); !errors.Is(err, syscall.EWOULDBLOCK) {
		if j != nil {
			j.close()
		}
		t.Fatalf("concurrent recovery lock: %v", err)
	}
	boot := f.d.j.boot
	for _, which := range []string{"missing host grant", "wrong share grant", "different boot", "unavailable boot"} {
		t.Run(which, func(t *testing.T) {
			ctx := f.grant
			f.d.j.boot = boot
			switch which {
			case "missing host grant":
				ctx = WithGrant(t.Context(), startSearch, []string{"share:Media"})
			case "wrong share grant":
				ctx = WithGrant(t.Context(), startSearch, []string{"host", "share:Other"})
			case "different boot":
				f.d.j.boot = func() (string, error) { return disk.ID(), nil }
			case "unavailable boot":
				f.d.j.boot = func() (string, error) { return "", fs.ErrNotExist }
			}
			if e, err := f.d.evidence(ctx); err == nil && e.State != "uncertain" {
				t.Fatalf("reported %q with invalid recovery context", e.State)
			}
			if _, err := f.d.Finish(ctx); err == nil {
				t.Fatal("accepted invalid recovery context")
			}
			if _, err := os.Lstat(f.target); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("unverified publication: %v", err)
			}
			f.wantObject(t, filepath.Join(f.stage, queuedMkdirLeaf), f.d.j.rec.Leaf)
		})
	}
}

// Introduce a new empty directory after Finish checked destination absence
// and while it is authenticating the staged leaf. Ordinary rename could
// replace this inode. Only a non-replacing publication preserves both names.
func TestMkdirJournalPublishCollision(t *testing.T) {
	f := newMkdirCrashFixture(t)
	j := f.d.j
	leaf := j.rec.Leaf
	has := j.has
	var inserted fs.FileInfo
	j.has = func(fd *os.File, nonce string) (bool, error) {
		obj, err := mkdirFileObject(fd)
		if err != nil {
			return false, err
		}
		if obj == leaf && inserted == nil {
			if err := os.Mkdir(f.target, 0700); err != nil {
				t.Fatal(err)
			}
			inserted, err = os.Stat(f.target)
			if err != nil {
				t.Fatal(err)
			}
		}
		return has(fd, nonce)
	}
	if _, err := f.d.Finish(f.grant); err == nil {
		t.Fatal("published over concurrent directory")
	}
	current, err := os.Stat(f.target)
	if err != nil || inserted == nil || !os.SameFile(current, inserted) {
		t.Fatalf("concurrent directory did not survive: %v", err)
	}
	f.wantObject(t, filepath.Join(f.stage, queuedMkdirLeaf), leaf)
}

func TestMkdirJournalRefusesReplacedAnchor(t *testing.T) {
	f := newMkdirCrashFixture(t)
	work := filepath.Join(f.r.anchors, f.d.j.rec.ID, "work")
	if err := os.Rename(work, work+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Finish(f.grant); err == nil {
		t.Fatal("published without authenticating the detached anchor")
	}
	if _, err := os.Lstat(f.target); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("published target with replaced anchor: %v", err)
	}
	f.wantObject(t, filepath.Join(f.stage, queuedMkdirLeaf), f.d.j.rec.Leaf)
}
