//go:build linux && amd64

package adapters

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Exercise write leases, a real attached clone and ordinary unmount on an
// isolated scratch mount. The stock-specific branch reproduces Control.php's
// row copy, while the actual PHP worker is covered by the guest E2E test.
func TestManagedMkdirKernelHandoff(t *testing.T) {
	base := t.TempDir()
	if err := syscall.Mount("tmpfs", base, "tmpfs", syscall.MS_NODEV|syscall.MS_NOSUID, "mode=0700,size=16m"); err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			t.Skip("requires CAP_SYS_ADMIN")
		}
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := syscall.Unmount(base, 0); err != nil {
			t.Fatal(err)
		}
	})
	if err := syscall.Mount("", base, "", syscall.MS_PRIVATE, ""); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", base)
	for _, delivery := range []string{"cli", "stock"} {
		t.Run(delivery, func(t *testing.T) {
			f, r, job := managedPresenceFixture(t)
			m := &f.d.j.rec
			anchor := filepath.Join(f.r.anchors, m.ID, "work")
			stage, err := os.Open(f.stage)
			if err != nil {
				t.Fatal(err)
			}
			defer stage.Close()
			m.AnchorWork = m.Clone // restore the fixture's underlying mountpoint
			m.MountID, err = mountQueuedMkdir(stage, anchor)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := os.Lstat(anchor); err == nil {
					_ = unmountQueuedMkdir(anchor, m.MountID)
				}
			}()
			m.Clone, err = mkdirPreparedClone(stage, anchor, m.MountID)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(filepath.Join(job, "prepared")); err != nil {
				t.Fatal(err)
			}
			m.Prepared = mkdirObject{}
			m.Purpose = managedMkdirPurpose
			m.OfferReceiptGeneration = r.Generation
			r.RunID = strings.Repeat("f", 64)
			m.ConsumerRun, m.ConsumerGeneration, m.Phase = r.RunID, r.Generation, "claimed"
			f.r.uid, f.r.gid, f.r.unmount = 99, 100, unmountQueuedMkdir
			f.d.r = f.r
			if err = f.d.j.save(); err != nil {
				t.Fatal(err)
			}
			ctx := managedMkdirContext(WithShareQueueDirectoryGrant(f.grant, r.Share), startSearch, r)
			active := filepath.Join(f.r.spool, "file.manager.active")
			jobs := filepath.Join(f.r.spool, queueFileName)
			if delivery == "cli" {
				if err = f.d.submitManagedStart(ctx, r); err != nil {
					t.Fatal(err)
				}
				row := f.d.managedRow()
				got, err := os.ReadFile(active)
				if err != nil || !bytes.Equal(got, row) {
					t.Fatalf("active record differs from private canonical row: %v", err)
				}
				original, err := os.Open(jobs)
				if err != nil {
					t.Fatal(err)
				}
				id, err := mkdirFileObject(original)
				original.Close()
				if err != nil || id != m.OfferObject {
					t.Fatalf("public jobs inode changed: %v", err)
				}
			} else {
				if err = os.WriteFile(active, bytes.TrimSuffix(f.d.managedRow(), []byte{'\n'}), 0644); err != nil {
					t.Fatal(err)
				}
				if err = os.Remove(jobs); err != nil {
					t.Fatal(err)
				}
			}
			f.reopen(t)
			ref, err := f.d.advanceManagedStart(ctx, r, false)
			if err != nil || ref.Values["state"] != "running" {
				t.Fatalf("failed to observe original active row: %v %v", ref, err)
			}
			if err = os.Remove(active); err != nil {
				t.Fatal(err)
			}
			ref, err = f.d.advanceManagedStart(ctx, r, false)
			if err != nil || ref.Values["state"] != "unknown" {
				t.Fatalf("disappearance assigned an outcome: %v %v", ref, err)
			}
			if _, err := os.Lstat(active); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("replay dispatched a worker: %v", err)
			}
			out := filepath.Join(anchor, queuedMkdirLeaf)
			if err = os.Mkdir(out, 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.Chmod(out, 0777); err != nil {
				t.Fatal(err)
			}
			if err = os.Chown(out, 99, 100); err != nil {
				t.Fatal(err)
			}
			managedWantPresence(t, f, r, "effect")
			ref, err = f.d.advanceManagedStart(ctx, r, false)
			if err != nil || ref.Values["state"] != "created" || ref.Values["uid"] != "99" || ref.Values["gid"] != "100" {
				t.Fatalf("valid result missing after replay: %v %v", ref, err)
			}
			for _, private := range []string{f.stage, filepath.Dir(anchor), job} {
				if _, err = os.Lstat(private); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("private object survives cleanup: %v", err)
				}
			}
		})
	}
}
