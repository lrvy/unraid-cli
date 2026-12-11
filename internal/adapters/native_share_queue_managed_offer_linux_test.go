//go:build linux && amd64

package adapters

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
)

// Exercise the normal one-shot entry point with an actual isolated kernel
// mount and an actual write lease. Only the worker and journal markers use
// fixture probes. Stock PHP consumption is a separate guest acceptance test.
func TestManagedOfferKernelPublication(t *testing.T) {
	for _, existing := range []bool{false, true} {
		name := "absent"
		if existing {
			name = "existing empty inode"
		}
		t.Run(name, func(t *testing.T) {
			f := newMkdirCrashFixture(t)
			m := &f.d.j.rec
			if err := os.Remove(filepath.Join(f.stage, queuedMkdirLeaf)); err != nil {
				t.Fatal(err)
			}
			m.Leaf = mkdirObject{}
			base := f.r.anchors
			if err := syscall.Mount("tmpfs", base, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=0700,size=4m"); err != nil {
				if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
					t.Skip("CAP_SYS_ADMIN required for writable clone")
				}
				t.Fatal(err)
			}
			defer func() {
				if err := syscall.Unmount(base, 0); err != nil {
					t.Error(err)
				}
			}()
			if err := syscall.Mount("", base, "", syscall.MS_PRIVATE, ""); err != nil {
				t.Fatal(err)
			}
			job := filepath.Join(base, m.ID)
			anchor := filepath.Join(job, "work")
			m.AnchorJob = f.markedDir(t, job, 0700)
			m.AnchorWork = f.markedDir(t, anchor, 0700)
			source, err := os.Open(f.stage)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			m.MountID, err = mountQueuedMkdir(source, anchor)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := unmountQueuedMkdir(anchor, m.MountID); err != nil {
					t.Error(err)
				}
			}()
			m.Clone, err = mkdirPreparedClone(source, anchor, m.MountID)
			if err != nil {
				t.Fatal(err)
			}
			m.Phase, m.Purpose, m.Job = "staged", managedMkdirPurpose, m.RowHash
			public := filepath.Join(f.r.spool, queueFileName)
			var old mkdirObject
			if existing {
				fd, err := os.OpenFile(public, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				old, err = mkdirFileObject(fd)
				fd.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			q, err := readShareQueue(t.Context(), public)
			if err != nil {
				t.Fatal(err)
			}
			m.Generation, m.OfferGeneration = q.Generation, q.Generation
			if err = f.d.j.save(); err != nil {
				t.Fatal(err)
			}
			root, p, err := f.r.endpoints(f.n, m.Share, m.Relative)
			if err != nil {
				t.Fatal(err)
			}
			stage, err := f.d.stage(p)
			if err != nil {
				p.dir.Close()
				root.Close()
				t.Fatal(err)
			}
			f.d.tx = &mkdirBoundStage{n: f.n, share: m.Share, relative: m.Relative, version: m.Version, worker: m.Worker,
				runtime: f.r, shareRoot: root, target: p, stage: stage, anchor: anchor, mountID: m.MountID, row: mkdirCanonicalRow(anchor)}
			r := ShareQueueDispatch{Operation: "mkdir", Share: m.Share, Path: m.Relative, Generation: m.Generation, RunID: m.Run, StateDir: f.state}
			grant := WithGrant(t.Context(), enqueueSearch, []string{"host", "share:" + m.Share})
			ctx := managedMkdirContext(WithShareQueueDirectoryGrant(grant, m.Share), enqueueSearch, r)
			ref, err := f.d.offerManaged(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			if ref.Ref != m.Job || ref.Values["state"] != "queued" || m.Phase != "queued" || m.OfferEmpty != old {
				t.Fatal(ref, m.Phase, m.OfferEmpty)
			}
			if existing && m.OfferObject != old {
				t.Fatal("replaced original queue inode")
			}
			b, err := os.ReadFile(public)
			if err != nil || !bytes.Equal(b, mkdirCanonicalRow(anchor)) {
				t.Fatal("unexpected public queue", err)
			}
			if err = os.Remove(public); err != nil {
				t.Fatal(err)
			}
			f.reopen(t)
			recovered, err := f.d.offerManaged(ctx, r)
			if err != nil || !reflect.DeepEqual(ref, recovered) {
				t.Fatal("lost original receipt", err)
			}
			if _, err = os.Lstat(public); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("republished after consumption", err)
			}
		})
	}
}

func TestManagedOfferKernelLeaseReleasedBeforeReadback(t *testing.T) {
	public := filepath.Join(t.TempDir(), queueFileName)
	old, err := os.OpenFile(public, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	q, _, err := queueSnapshot(old, public)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := acquireShareQueueLease(old)
	if err != nil {
		if errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EPERM) {
			t.Skip("kernel file-lease fixture unavailable", err)
		}
		t.Fatal(err)
	}
	defer lease.close()
	row := mkdirCanonicalRow("/isolated/anchor/work")
	if err = managedFillEmpty(t.Context(), old, public, q.Generation, row, lease); err != nil {
		t.Fatal(err)
	}
	mode, err := queueFcntl(old, syscall.F_GETLEASE, 0)
	if err != nil || mode != syscall.F_UNLCK {
		t.Fatal("commit retained queue write lease", mode, err)
	}
	after, err := os.OpenFile(public, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal("independent queue reader blocked", err)
	}
	defer after.Close()
	_, data, err := queueSnapshot(after, public)
	if err != nil || !bytes.Equal(data, row) {
		t.Fatal("readback did not observe committed row", err)
	}
}
