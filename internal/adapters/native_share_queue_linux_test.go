package adapters

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLinuxShareQueueKernelLease(t *testing.T) {
	path := filepath.Join(t.TempDir(), queueFileName)
	if err := os.WriteFile(path, []byte(queueFirst+queueLast), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := WithGrant(t.Context(), undoShareQueue, []string{"host"})
	q, err := readShareQueue(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	r := ShareQueueChange{q.Generation, q.Items[1].ID}
	conflicting, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = changeNativeQueue(ctx, path, undoShareQueue, r, acquireShareQueueLease); !errors.Is(err, ErrNotApplied) {
		t.Fatal("accepted existing reader", err)
	}
	conflicting.Close()
	ref, err := changeNativeQueue(ctx, path, undoShareQueue, r, acquireShareQueueLease)
	if err != nil || ref.Values["position"] != "2" {
		t.Fatalf("kernel-guarded undo %#v %v", ref, err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	l, err := acquireShareQueueLease(f)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	// A native client's open must break the lease promptly; it must not wait
	// for the kernel's lease timeout or for our next commit attempt.
	deadline, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err = exec.CommandContext(deadline, "/bin/cat", path).Run(); err != nil {
		t.Fatal("lease did not yield to native reader", err)
	}
	if e := l.commit(func() error { t.Fatal("commit after lease break"); return nil }); !errors.Is(e, ErrNotApplied) {
		t.Fatal(e)
	}
}

func TestLinuxShareQueueMiddleUndoTmpfs(t *testing.T) {
	base, err := os.MkdirTemp("/dev/shm", "unraid-queue-")
	if err != nil {
		t.Skipf("tmpfs unavailable: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	path := filepath.Join(base, queueFileName)
	const middle = "{\"action\":15,\"source\":\"/mnt/user/search\"}\n"
	original := queueFirst + middle + queueLast
	if err = os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := WithGrant(t.Context(), undoShareQueue, []string{"host"})
	q, err := readShareQueue(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	r := ShareQueueChange{q.Generation, q.Items[1].ID}
	held, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = changeNativeQueue(ctx, path, undoShareQueue, r, acquireShareQueueLease)
	held.Close()
	if !errors.Is(err, ErrNotApplied) {
		t.Fatal("existing appender must block undo", err)
	}
	ref, err := changeNativeQueue(ctx, path, undoShareQueue, r, acquireShareQueueLease)
	if err != nil || ref.Values["position"] != "2" {
		t.Fatal("tmpfs undo", ref, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, []byte(queueFirst+strings.Repeat(" ", len(middle))+queueLast)) {
		t.Fatal("wrong retained native records", err)
	}
	after, err := readShareQueue(ctx, path)
	if err != nil || after.Generation != ref.Values["generation"] || len(after.Items) != 2 || after.Items[0] != q.Items[0] || after.Items[1] != q.Items[2] {
		t.Fatal("unstable survivor id", after, err)
	}
	if _, err = changeNativeQueue(ctx, path, undoShareQueue, r, acquireShareQueueLease); !errors.Is(err, ErrNotApplied) {
		t.Fatal("replayed old change", err)
	}
	// Exercise an interval crossing a page solely because of its position;
	// both records individually fit in a page.
	first := strings.Replace(queueFirst, "hidden-name", strings.Repeat("x", os.Getpagesize()-len(queueFirst)+len("hidden-name")-1), 1)
	two := first + middle + queueLast
	if err = os.WriteFile(path, []byte(two), 0600); err != nil {
		t.Fatal(err)
	}
	q, err = readShareQueue(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = changeNativeQueue(ctx, path, undoShareQueue, ShareQueueChange{q.Generation, q.Items[1].ID}, acquireShareQueueLease); !errors.Is(err, ErrNotApplied) {
		t.Fatal("applied cross-page change", err)
	}
	raw, err = os.ReadFile(path)
	if err != nil || string(raw) != two {
		t.Fatal("cross-page refusal altered queue", err)
	}
}

func TestLinuxShareQueueRejectsDiskMiddleUndo(t *testing.T) {
	path := filepath.Join(t.TempDir(), queueFileName)
	var fs syscall.Statfs_t
	if err := syscall.Statfs(filepath.Dir(path), &fs); err != nil {
		t.Fatal(err)
	}
	if fs.Type == 0x01021994 {
		t.Skip("test directory on tmpfs")
	}
	if err := os.WriteFile(path, []byte(queueFirst+queueLast), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := WithGrant(t.Context(), undoShareQueue, []string{"host"})
	q, err := readShareQueue(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = changeNativeQueue(ctx, path, undoShareQueue, ShareQueueChange{q.Generation, q.Items[0].ID}, acquireShareQueueLease); !errors.Is(err, ErrNotApplied) {
		t.Fatal("disk non-tail accepted", err)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != queueFirst+queueLast {
		t.Fatal("disk changed", err)
	}
}

// The child exits while it still owns the kernel lease. One exit is before
// the masking syscall, the other just after it and before fsync or readback.
type exitingQueueLease struct {
	shareQueueLease
	phase string
}

func (l exitingQueueLease) commit(fn func() error) error {
	return l.shareQueueLease.commit(func() error {
		if l.phase == "before" {
			os.Exit(91)
		}
		if err := fn(); err != nil {
			return err
		}
		os.Exit(91)
		return nil
	})
}

func TestLinuxShareQueueMiddleUndoProcessExit(t *testing.T) {
	const childVar = "UNRAID_TEST_QUEUE_UNDO_EXIT"
	if phase := os.Getenv(childVar); phase == "before" || phase == "after" {
		path := os.Getenv("UNRAID_TEST_QUEUE_UNDO_PATH")
		ctx := WithGrant(t.Context(), undoShareQueue, []string{"host"})
		q, err := readShareQueue(ctx, path)
		if err != nil || len(q.Items) != 2 {
			t.Fatal(q, err)
		}
		acquire := func(f *os.File) (shareQueueLease, error) {
			l, err := acquireShareQueueLease(f)
			if err != nil {
				return nil, err
			}
			return exitingQueueLease{l, phase}, nil
		}
		_, err = changeNativeQueue(ctx, path, undoShareQueue, ShareQueueChange{q.Generation, q.Items[0].ID}, acquire)
		t.Fatal("child did not reach exit boundary", err)
	}
	base, err := os.MkdirTemp("/dev/shm", "unraid-queue-exit-")
	if err != nil {
		t.Skipf("tmpfs unavailable: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	path := filepath.Join(base, queueFileName)
	for _, phase := range []string{"before", "after"} {
		t.Run(phase, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(queueFirst+queueLast), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLinuxShareQueueMiddleUndoProcessExit$")
			cmd.Env = append(os.Environ(), childVar+"="+phase, "UNRAID_TEST_QUEUE_UNDO_PATH="+path)
			out, err := cmd.CombinedOutput()
			var e *exec.ExitError
			if !errors.As(err, &e) || e.ExitCode() != 91 {
				t.Fatalf("child missed boundary: %v %s", err, out)
			}
			want := queueFirst + queueLast
			if phase == "after" {
				want = strings.Repeat(" ", len(queueFirst)) + queueLast
			}
			b, err := os.ReadFile(path)
			if err != nil || string(b) != want {
				t.Fatalf("queue after child exit: %q %v", b, err)
			}
			if _, err := readShareQueue(t.Context(), path); err != nil {
				t.Fatal(err)
			}
		})
	}
}
