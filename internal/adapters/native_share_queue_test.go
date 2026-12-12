package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const queueFirst = "{\"task\":\"copy\",\"action\":8,\"source\":\"/mnt/user/sample/hidden-name\"}\n"
const queueLast = "{\"task\":\"move\",\"action\":9,\"source\":\"/mnt/user/second/another\"}\n"

// Inject only the lease in host-independent filesystem tests. Linux-specific
// tests below use the actual lease and an independent process.
type fixtureQueueLease struct{ before func() }

func (l fixtureQueueLease) commit(apply func() error) error {
	if l.before != nil {
		l.before()
	}
	return apply()
}
func (fixtureQueueLease) close() {}

func TestShareQueueObservationAndTailUndo(t *testing.T) {
	path := filepath.Join(t.TempDir(), queueFileName)
	ctx := WithGrant(t.Context(), undoShareQueue, []string{"host"})
	guard := func(*os.File) (shareQueueLease, error) { return fixtureQueueLease{}, nil }
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	observe := func() ShareQueue {
		t.Helper()
		q, err := readShareQueue(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	empty := observe()
	if len(empty.Items) != 0 || len(empty.Generation) != 64 {
		t.Fatal("missing queue snapshot")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("observation created the queue")
	}
	write(queueFirst + queueLast)
	q := observe()
	if len(q.Items) != 2 || q.Generation == empty.Generation || q.Items[0].Operation != "copy" || q.Items[1].Operation != "move" {
		t.Fatal("wrong queue rows")
	}
	public, err := json.Marshal(q)
	if err != nil || bytes.Contains(public, []byte("hidden-name")) || bytes.Contains(public, []byte("/mnt/")) {
		t.Fatal("native pathname leaked")
	}
	r := ShareQueueChange{q.Generation, q.Items[1].ID}
	if _, err = changeNativeQueue(WithGrant(t.Context(), undoShareQueue, []string{"share:sample"}), path, undoShareQueue, r, guard); !errors.Is(err, ErrNotApplied) {
		t.Fatal("share-only grant accepted")
	}
	ref, err := changeNativeQueue(ctx, path, undoShareQueue, r, guard)
	if err != nil || ref.Ref != r.Job || ref.Values["position"] != "2" || ref.Values["state"] != "removed" {
		t.Fatalf("undo %#v %v", ref, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != queueFirst {
		t.Fatal("wrong row retained")
	}
	if ref.Values["generation"] != observe().Generation {
		t.Fatal("stale output generation")
	}
	if _, err = changeNativeQueue(ctx, path, undoShareQueue, r, guard); !errors.Is(err, ErrNotApplied) {
		t.Fatal("old plan reused")
	}
	write(queueFirst + queueFirst)
	q = observe()
	if _, err = changeNativeQueue(ctx, path, undoShareQueue, ShareQueueChange{q.Generation, q.Items[1].ID}, guard); !errors.Is(err, ErrNotApplied) {
		t.Fatal("duplicate job allowed")
	}
}

func TestShareQueueStaleAndUntrustedFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), queueFileName)
	if err := os.WriteFile(path, []byte(queueFirst), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := WithGrant(t.Context(), undoShareQueue, []string{"host"})
	q, err := readShareQueue(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	guard := func(*os.File) (shareQueueLease, error) {
		return fixtureQueueLease{func() {
			f, e := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if e != nil {
				t.Fatal(e)
			}
			defer f.Close()
			if _, e = f.WriteString(queueLast); e != nil {
				t.Fatal(e)
			}
		}}, nil
	}
	_, err = changeNativeQueue(ctx, path, undoShareQueue, ShareQueueChange{q.Generation, q.Items[0].ID}, guard)
	if !errors.Is(err, ErrNotApplied) {
		t.Fatal("ignored a changed queue", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != queueFirst+queueLast {
		t.Fatal("lost concurrently added job")
	}
	if err = os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err = readShareQueue(ctx, path); err == nil {
		t.Fatal("accepted untrusted writable queue")
	}
	link := path + ".link"
	if err = os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err = readShareQueue(context.Background(), link); err == nil {
		t.Fatal("followed queue symlink")
	}
	if _, err = parseShareQueue([]byte(queueFirst+"bad"), "r"); err == nil {
		t.Fatal("accepted incomplete record")
	}
}

func TestFakeShareQueueTailUndo(t *testing.T) {
	_, f := NewFake()
	f.Tasks[queueFileName] = queueFirst + queueLast
	s := FakeShares{f}
	ctx := WithGrant(t.Context(), undoShareQueue, []string{"host"})
	q, e := s.Queue(ctx)
	if e != nil {
		t.Fatal(e)
	}
	r := ShareQueueChange{q.Generation, q.Items[1].ID}
	if v, e := s.QueueVersion(ctx, undoShareQueue, r); e != nil || v != r.Generation {
		t.Fatal(v, e)
	}
	if _, e = s.ChangeQueue(ctx, undoShareQueue, r); e != nil || f.Tasks[queueFileName] != queueFirst {
		t.Fatal("undo", e)
	}
	if _, e = s.ChangeQueue(ctx, undoShareQueue, r); !errors.Is(e, ErrNotApplied) {
		t.Fatal("stale undo", e)
	}
}

func TestShareQueueMiddleUndoPositionsAndRetry(t *testing.T) {
	_, f := NewFake()
	const middle = "{\"action\":15,\"source\":\"/mnt/user/search\"}\n"
	f.Tasks[queueFileName] = queueFirst + middle + queueLast
	s := FakeShares{f}
	ctx := WithGrant(t.Context(), undoShareQueue, []string{"host"})
	original, err := s.Queue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, idx := range []int{1, 0} {
		q, err := s.Queue(ctx)
		if err != nil {
			t.Fatal(err)
		}
		r := ShareQueueChange{q.Generation, original.Items[idx].ID}
		if g, e := s.QueueVersion(ctx, undoShareQueue, r); e != nil || g != r.Generation {
			t.Fatal(g, e)
		}
		ref, err := s.ChangeQueue(ctx, undoShareQueue, r)
		if err != nil || ref.Ref != r.Job {
			t.Fatal(ref, err)
		}
		if _, err = s.ChangeQueue(ctx, undoShareQueue, r); !errors.Is(err, ErrNotApplied) {
			t.Fatal("replayed stale plan", err)
		}
	}
	want := strings.Repeat(" ", len(queueFirst)+len(middle)) + queueLast
	if f.Tasks[queueFileName] != want {
		t.Fatal("wrong remaining physical record")
	}
	q, err := s.Queue(ctx)
	if err != nil || len(q.Items) != 1 || q.Items[0] != original.Items[2] {
		t.Fatal("surviving job id or operation changed", q, err)
	}
	_, err = s.ChangeQueue(ctx, undoShareQueue, ShareQueueChange{q.Generation, q.Items[0].ID})
	if err != nil || f.Tasks[queueFileName] != "" {
		t.Fatal("tail undo did not reclaim leading padding", err)
	}

	// A row crossing a page cannot be masked in one destination-page write.
	f.Tasks[queueFileName] = strings.Replace(queueFirst, "hidden-name", strings.Repeat("x", os.Getpagesize()), 1) + queueLast
	q, err = s.Queue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := ShareQueueChange{q.Generation, q.Items[0].ID}
	if _, err = s.QueueVersion(ctx, undoShareQueue, r); err == nil {
		t.Fatal("preflight accepted cross-page edit")
	}
	if _, err = s.ChangeQueue(ctx, undoShareQueue, r); !errors.Is(err, ErrNotApplied) {
		t.Fatal("applied cross-page edit", err)
	}
	after, err := s.Queue(ctx)
	if err != nil || q.Generation != after.Generation {
		t.Fatal("changed rejected queue", err)
	}
}
