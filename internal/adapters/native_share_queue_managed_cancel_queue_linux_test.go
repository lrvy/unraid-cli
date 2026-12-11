//go:build linux && amd64

package adapters

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A post-crash consumer with the original grant may revoke the exact
// unchanged record. This fixture uses a real mount and Linux queue lease;
// no stock process is launched or needed for cancellation.
func TestManagedCancellationKernelReplay(t *testing.T) {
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
	for _, kind := range []string{"tail", "with successor", "already removed", "conflicting writer", "uncertain effect", "generation changed"} {
		t.Run(kind, func(t *testing.T) {
			f, req, job := managedPresenceFixture(t)
			m := &f.d.j.rec
			anchor := filepath.Join(f.r.anchors, m.ID, "work")
			original, err := os.Open(f.stage)
			if err != nil {
				t.Fatal(err)
			}
			defer original.Close()
			m.AnchorWork = m.Clone
			m.MountID, err = mountQueuedMkdir(original, anchor)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := unmountQueuedMkdir(anchor, m.MountID); err != nil {
					t.Error(err)
				}
			}()
			m.Clone, err = mkdirPreparedClone(original, anchor, m.MountID)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(job, "prepared")); err != nil {
				t.Fatal(err)
			}
			m.Prepared, m.Purpose = mkdirObject{}, managedMkdirPurpose
			m.OfferReceiptGeneration = req.Generation
			path := filepath.Join(f.r.spool, queueFileName)
			sibling := searchQueueLine(filepath.Join(f.parent, "other"), "*.txt")
			row := f.d.managedRow()
			if kind == "with successor" {
				if err := os.WriteFile(path, append(bytes.Clone(row), sibling...), 0600); err != nil {
					t.Fatal(err)
				}
			}
			q, err := readShareQueue(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			req.RunID, req.StateDir, req.Generation = strings.Repeat("f", 64), f.state, q.Generation
			grant := WithGrant(t.Context(), undoShareQueue, []string{"host", "share:" + req.Share})
			ctx := managedMkdirContext(WithShareQueueDirectoryGrant(grant, req.Share), undoShareQueue, req)
			if s, g, e := f.d.cancelQueueStatus(ctx, req); e != nil || s != "queued" || g != req.Generation {
				t.Fatalf("preflight %q, generation %q, error %v", s, g, e)
			}
			m.CancelRun, m.CancelGeneration, m.Phase = req.RunID, req.Generation, "canceling"
			if err := f.d.j.save(); err != nil {
				t.Fatal(err)
			}
			f.reopen(t)
			switch kind {
			case "already removed":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "conflicting writer":
				concurrent, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer concurrent.Close()
			case "uncertain effect":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(anchor, queuedMkdirLeaf), 0700); err != nil {
					t.Fatal(err)
				}
			case "generation changed":
				if err := os.WriteFile(path, append(bytes.Clone(row), sibling...), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := readShareQueue(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			result, err := f.d.cancelQueue(ctx, req, false)
			after, e := readShareQueue(ctx, path)
			if e != nil {
				t.Fatal(e)
			}
			switch kind {
			case "tail", "with successor":
				if err != nil || result != "canceled" || len(after.Items) != len(q.Items)-1 || q.Generation == after.Generation {
					t.Fatalf("replay removal returned %q, %v, after %+v", result, err, after)
				}
				if kind == "with successor" && after.Items[0] != q.Items[1] {
					t.Fatal("surviving stock row changed identity")
				}
				result, err = f.d.cancelQueue(ctx, req, false)
				if err != nil || result != "abandoned" {
					t.Fatalf("post-removal restart invented a deletion receipt: %q %v", result, err)
				}
			case "already removed":
				if err != nil || result != "abandoned" || after.Generation != before.Generation {
					t.Fatalf("missing row outcome: %q %v", result, err)
				}
			default:
				if err == nil || result != "" || after.Generation != before.Generation {
					t.Fatalf("conflict admitted mutation: %q, %v", result, err)
				}
			}
		})
	}
}
