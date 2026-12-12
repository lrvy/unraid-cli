package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type mkdirFixture struct {
	n              NativeShares
	r              queuedMkdirRuntime
	grant          context.Context
	target, parent string
}

func queuedMkdirFixture(t *testing.T) *mkdirFixture {
	t.Helper()
	n := shareConfigFixture(t)
	n.exclusiveChecks = fixtureExclusiveChecks()
	physical := filepath.Join(n.mountPath(), "cache", "Media")
	if err := os.MkdirAll(filepath.Join(physical, "album"), 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(n.mountDir, "user", "Media")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../cache/Media", link); err != nil {
		t.Fatal(err)
	}
	shareTable(t, n, "shares", "[Media]\nexclusive=1\n")
	shareTable(t, n, "disks", "[cache]\ntype=Cache\nfsStatus=Mounted\n")
	r := queuedMkdirRuntime{spool: t.TempDir(), anchors: filepath.Join(t.TempDir(), "anchors"), owner: os.Geteuid(), uid: os.Geteuid(), gid: os.Getegid(),
		worker:  func() (string, error) { return "same-proc", nil },
		mount:   func(*os.File, string) (string, error) { return "fixture", nil },
		unmount: func(string, string) error { return nil }}
	parent := filepath.Join(physical, "album")
	return &mkdirFixture{n, r, WithGrant(t.Context(), startSearch, []string{"host", "share:Media"}), filepath.Join(parent, "wanted"), parent}
}

func (f *mkdirFixture) prepare(t *testing.T) *queuedMkdir {
	t.Helper()
	version, err := f.r.version(f.n, "Media", "album/wanted")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.r.prepare(f.grant, f.n, "Media", "album/wanted", version)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tx.close)
	return tx
}

func (f *mkdirFixture) active(t *testing.T, tx *queuedMkdir) {
	t.Helper()
	active := filepath.Join(f.r.spool, "file.manager.active")
	if err := os.WriteFile(active, tx.Row(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := tx.ObserveActive(f.grant); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
}

// This fixture creates the worker result locally. The Linux mount test below
// exercises real kernel calls; neither test attests the native PHP workload.
func fixtureMkdirResult(t *testing.T, tx *queuedMkdir) {
	t.Helper()
	if err := tx.stage.Mkdir(queuedMkdirLeaf, 0700); err != nil {
		t.Fatal(err)
	}
	if err := tx.stage.Chmod(queuedMkdirLeaf, 0777); err != nil {
		t.Fatal(err)
	}
}

func TestQueuedMkdirReceiptAndPublication(t *testing.T) {
	f := queuedMkdirFixture(t)
	tx := f.prepare(t)
	var row searchQueueRow
	if err := json.Unmarshal(tx.Row(), &row); err != nil {
		t.Fatal(err)
	}
	if row.Action != 0 || row.Source != tx.anchor || row.Target != queuedMkdirLeaf || row.ZFS != "" || !strings.HasPrefix(row.Source, f.r.anchors+"/") || strings.Contains(string(tx.Row()), "wanted") {
		t.Fatal("worker did not receive the controlled root and leaf")
	}
	wrong := WithGrant(t.Context(), startSearch, []string{"share:Media"})
	if _, err := tx.Finish(wrong); err == nil {
		t.Fatal("share-only grant accepted")
	}
	fixtureMkdirResult(t, tx)
	if _, err := tx.Finish(f.grant); err == nil {
		t.Fatal("unobserved work accepted")
	}
	f.active(t, tx)
	finished, err := tx.Finish(f.grant)
	if err != nil || finished.Values["mode"] != "777" || finished.Values["state"] != "created" {
		t.Fatalf("wrong result %v %v", finished, err)
	}
	st, err := os.Stat(f.target)
	if err != nil || st.Mode() != os.ModeDir|0777 {
		t.Fatal("publication missing", err)
	}
	entries, err := os.ReadDir(f.parent)
	if err != nil || len(entries) != 1 || entries[0].Name() != "wanted" {
		t.Fatal("staging residue", err)
	}
	if _, err = os.Lstat(filepath.Dir(tx.anchor)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("anchor residue", err)
	}
}

func TestQueuedMkdirPreflight(t *testing.T) {
	f := queuedMkdirFixture(t)
	version, err := f.r.version(f.n, "Media", "album/wanted")
	if err != nil {
		t.Fatal(err)
	}
	for _, grant := range [][]string{nil, {"host"}, {"share:Media"}, {"host", "share:Other"}} {
		if _, err = f.r.prepare(WithGrant(t.Context(), startSearch, grant), f.n, "Media", "album/wanted", version); !errors.Is(err, ErrNotApplied) {
			t.Fatal("bad grant", grant, err)
		}
	}
	if _, err = f.r.prepare(f.grant, f.n, "Media", "album/wanted", "stale"); err == nil {
		t.Fatal("stale plan")
	}
	if _, err = os.Lstat(f.r.anchors); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("unauthorized preparation created an anchor")
	}
	for _, name := range []string{"file.manager.active", "file.manager.pid"} {
		p := filepath.Join(f.r.spool, name)
		if err = os.WriteFile(p, []byte("existing"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = f.r.prepare(f.grant, f.n, "Media", "album/wanted", version); err == nil {
			t.Fatal("concurrent work accepted")
		}
		if err = os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Chmod(f.parent, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err = f.r.version(f.n, "Media", "album/wanted"); err == nil {
		t.Fatal("stage could be replaced before open")
	}
}

func TestQueuedMkdirRejectsUnprovenResult(t *testing.T) {
	for _, failure := range []string{"wrong row", "wrong worker", "still active", "busy mount", "existing target", "contents", "sibling", "symlink", "wrong mode", "wrong owner", "replaced parent", "post-unmount replacement"} {
		t.Run(failure, func(t *testing.T) {
			f := queuedMkdirFixture(t)
			tx := f.prepare(t)
			fixtureMkdirResult(t, tx)
			f.active(t, tx)
			var err error
			switch failure {
			case "wrong row":
				tx.observed = false
				err = os.WriteFile(filepath.Join(f.r.spool, "file.manager.active"), []byte("{\"action\":0}"), 0600)
				if e := tx.ObserveActive(f.grant); e == nil {
					t.Fatal("different active row accepted")
				}
			case "wrong worker":
				tx.runtime.worker = func() (string, error) { return "replacement", nil }
			case "still active":
				err = os.WriteFile(filepath.Join(f.r.spool, "file.manager.pid"), []byte("99"), 0600)
			case "busy mount":
				tx.runtime.unmount = func(string, string) error { return syscall.EBUSY }
			case "existing target":
				err = os.WriteFile(f.target, []byte("keep"), 0600)
			case "contents":
				err = tx.stage.WriteFile(queuedMkdirLeaf+"/private", []byte("leave"), 0600)
			case "sibling":
				err = tx.stage.WriteFile("unexpected", []byte("leave"), 0600)
			case "symlink":
				if err = tx.stage.Remove(queuedMkdirLeaf); err != nil {
					t.Fatal(err)
				}
				err = tx.stage.Symlink(f.parent, queuedMkdirLeaf)
			case "wrong mode":
				err = tx.stage.Chmod(queuedMkdirLeaf, 0700)
			case "wrong owner":
				tx.runtime.uid++
			case "replaced parent":
				if err = os.Rename(f.parent, f.parent+"-moved"); err != nil {
					t.Fatal(err)
				}
				err = os.Mkdir(f.parent, 0700)
			case "post-unmount replacement":
				tx.runtime.unmount = func(string, string) error {
					if e := tx.stage.Rename(queuedMkdirLeaf, "saved"); e != nil {
						return e
					}
					fixtureMkdirResult(t, tx)
					return nil
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Finish(f.grant); err == nil {
				t.Fatal("accepted", failure)
			}
			if failure == "existing target" {
				b, e := os.ReadFile(f.target)
				if e != nil || string(b) != "keep" {
					t.Fatal("replaced destination")
				}
			} else if _, e := os.Lstat(f.target); !errors.Is(e, fs.ErrNotExist) {
				t.Fatal("unexpected publication", e)
			}
		})
	}
}

func TestQueuedMkdirRequiresVerifiedPhysicalShare(t *testing.T) {
	f := queuedMkdirFixture(t)
	link := filepath.Join(f.n.mountDir, "user", "Media")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(link, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.version(f.n, "Media", "wanted"); err == nil {
		t.Fatal("accepted an aggregate share without verified physical backing")
	}
}

func TestQueuedMkdirStockActiveFraming(t *testing.T) {
	f := queuedMkdirFixture(t)
	tx := f.prepare(t)
	active := filepath.Join(f.r.spool, "file.manager.active")
	canonical := tx.Row()
	for _, raw := range [][]byte{append(bytes.Clone(canonical), '\n'), append([]byte{' '}, canonical...), append(bytes.TrimSuffix(bytes.Clone(canonical), []byte{'\n'}), '\r', '\n')} {
		if err := os.WriteFile(active, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err := tx.ObserveActive(f.grant); err == nil {
			t.Fatal("noncanonical row accepted")
		}
	}
	if err := os.WriteFile(active, bytes.TrimSuffix(canonical, []byte{'\n'}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := tx.ObserveActive(f.grant); err != nil {
		t.Fatal("stock framing rejected", err)
	}
}
