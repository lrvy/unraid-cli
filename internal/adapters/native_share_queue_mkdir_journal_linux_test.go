//go:build linux && amd64

package adapters

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// Native kernel fixture with actual mounts, xattrs, ownership, fsync and agent
// close/reopen. The slot standing in for PHP creates only the fixed new leaf.
// Guest stock Control.php/nchan execution is verified by a separate fixture.
func TestMkdirJournalKernelDeliveryCrash(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root and CAP_SYS_ADMIN")
	}
	d := t.TempDir()
	if err := syscall.Mount("tmpfs", d, "tmpfs", syscall.MS_NODEV|syscall.MS_NOSUID, "size=4m,mode=0700"); err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			t.Skip("requires CAP_SYS_ADMIN")
		}
		t.Fatal(err)
	}
	defer func() {
		if e := syscall.Unmount(d, 0); e != nil {
			t.Error("fixture backing unmount", e)
		}
	}()
	if e := syscall.Mount("", d, "", syscall.MS_PRIVATE, ""); e != nil {
		t.Fatal(e)
	}
	state := filepath.Join(d, "state")
	if e := os.Mkdir(state, 0700); e != nil {
		t.Fatal(e)
	}
	markFD, e := os.Open(state)
	if e != nil {
		t.Fatal(e)
	}
	e = queuedMkdirMark(markFD, disk.ID())
	markFD.Close()
	if errors.Is(e, syscall.ENOTSUP) || errors.Is(e, syscall.EPERM) {
		t.Skip("scratch filesystem does not support trusted xattrs")
	}
	if e != nil {
		t.Fatal(e)
	}
	f := queuedMkdirFixture(t)
	f.n.mountDir = filepath.Join(d, "mount")
	poolShare := filepath.Join(f.n.mountDir, "cache", "Media")
	for _, dir := range []string{filepath.Join(f.n.mountDir, "user"), filepath.Join(poolShare, "album")} {
		if e = os.MkdirAll(dir, 0700); e != nil {
			t.Fatal(e)
		}
	}
	if e = os.Symlink("../cache/Media", filepath.Join(f.n.mountDir, "user", "Media")); e != nil {
		t.Fatal(e)
	}
	r := nativeQueuedMkdir()
	r.anchors = filepath.Join(d, "anchors")
	r.spool = filepath.Join(d, "spool")
	if e = os.Mkdir(r.spool, 0700); e != nil {
		t.Fatal(e)
	}
	r.worker = func() (string, error) { return disk.Hash([]byte("fixture-booted-worker")), nil }
	ctx := f.grant
	v, e := r.version(f.n, "Media", "album/wanted")
	if e != nil {
		t.Fatal(e)
	}
	run := strings.Repeat("5", 64)
	tx, e := beginMkdirRuntime(ctx, state, run, strings.Repeat("6", 64), strings.Repeat("7", 64), f.n, "Media", "album/wanted", v, r)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Close()
	anchor := tx.tx.anchor
	// If an assertion fails, release only this fixture's authenticated mount.
	mountID := tx.j.rec.MountID
	defer func() { _ = unmountQueuedMkdir(anchor, mountID) }()
	prepared, e := tx.Arm(ctx)
	if e != nil {
		t.Fatal(e)
	}
	active := filepath.Join(r.spool, "file.manager.active")
	if e = queueRelocate(prepared, active); e != nil {
		t.Fatal(e)
	}
	result := filepath.Join(anchor, queuedMkdirLeaf)
	if e = os.Mkdir(result, 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.Chown(result, r.uid, r.gid); e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(result, 0777); e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(active); e != nil {
		t.Fatal(e)
	}
	tx.Close() // no original active FD or publication receipt survives.
	j, e := mkdirOpenJournal(state, run, false)
	if e != nil {
		t.Fatal(e)
	}
	recovered := durableQueuedMkdir{j: j, r: r, n: f.n}
	defer recovered.Close()
	ev, e := recovered.evidence(ctx)
	if e != nil || ev.State != "finalizable" {
		t.Fatalf("lost activation evidence: %#v %v", ev, e)
	}
	ref, e := recovered.Finish(ctx)
	if e != nil || ref.Values["uid"] != "99" || ref.Values["gid"] != "100" {
		t.Fatalf("failed recovered publication: %#v %v", ref, e)
	}
	if e = recovered.clean(ctx); e != nil {
		t.Fatal("private cleanup", e)
	}
	if _, e = os.Lstat(filepath.Dir(anchor)); !errors.Is(e, fs.ErrNotExist) {
		t.Fatal("private anchor remains", e)
	}
	out, e := os.Stat(filepath.Join(poolShare, "album", "wanted"))
	if e != nil || out.Mode().Perm() != 0777 {
		t.Fatal("published directory lost", e)
	}
	ev, e = recovered.evidence(ctx)
	if e != nil || ev.State != "committed" || ev.Reference.Ref != ref.Ref {
		t.Fatal("commit receipt lost after cleanup", e)
	}
}
