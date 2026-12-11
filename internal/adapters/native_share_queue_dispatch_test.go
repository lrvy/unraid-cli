package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func searchSpoolFixture(t *testing.T) (shareSearchSpool, NativeShares, ShareQueueDispatch) {
	t.Helper()
	n := shareConfigFixture(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	flash := filepath.Join(dir, "flash")
	if err = os.Mkdir(flash, 0700); err != nil {
		t.Fatal(err)
	}
	s := shareSearchSpool{dir: dir, flash: flash,
		mount:   func(_ *os.File, _ string) error { return nil },
		unmount: func(_ string) error { return nil },
		lease:   func(*os.File) (shareQueueLease, error) { return fixtureQueueLease{}, nil },
		worker:  func() (string, error) { return "synthetic-worker", nil },
	}
	q, err := readShareQueue(t.Context(), filepath.Join(dir, queueFileName))
	if err != nil {
		t.Fatal(err)
	}
	return s, n, ShareQueueDispatch{Source: "flash_config", Operation: "search", Pattern: "*.cfg", Generation: q.Generation}
}
func searchFixtureApply(t *testing.T, s shareSearchSpool, n NativeShares, action string, r ShareQueueDispatch) Reference {
	t.Helper()
	version, e := s.preflight(t.Context(), n, action, r)
	if e != nil {
		t.Fatal(e)
	}
	r.ExpectedVersion = version
	keys, e := r.keys()
	if e != nil {
		t.Fatal(e)
	}
	ref, e := s.dispatch(WithGrant(t.Context(), action, keys), n, action, r)
	if e != nil {
		t.Fatal(e)
	}
	return ref
}
func TestQueueDispatchPublishesOnlyValidatedSearch(t *testing.T) {
	s, n, r := searchSpoolFixture(t)
	r.Source = ""
	r.Share = "Media"
	version, e := s.preflight(t.Context(), n, enqueueSearch, r)
	if e != nil {
		t.Fatal(e)
	}
	r.ExpectedVersion = version
	for _, keys := range [][]string{{"host"}, {"share:Media"}, {"host", "share:Other"}} {
		if _, e = s.dispatch(WithGrant(t.Context(), enqueueSearch, keys), n, enqueueSearch, r); !errors.Is(e, ErrNotApplied) {
			t.Fatal("enqueued with insufficient grant")
		}
	}
	queued := searchFixtureApply(t, s, n, enqueueSearch, r)
	if queued.Values["state"] != "queued" {
		t.Fatal("missing queue receipt")
	}
	r.Generation = queued.Values["generation"]
	r.Job = queued.Ref
	raw, e := os.ReadFile(filepath.Join(s.dir, queueFileName))
	if e != nil {
		t.Fatal(e)
	}
	var job searchQueueRow
	if json.Unmarshal(raw, &job) != nil || job.Action != 15 || job.Target != r.Pattern || job.ZFS != "" || filepath.Dir(filepath.Dir(job.Source)) != s.base() {
		t.Fatalf("unexpected worker record %q", raw)
	}
	if bytes.Contains(raw, []byte(n.mountPath())) {
		t.Fatal("worker reopens original mutable path")
	}
	other := r
	other.Share = "Other"
	if _, e = s.preflight(t.Context(), n, startSearch, other); e == nil {
		t.Fatal("rebound search to sibling")
	}
	badPattern := r
	badPattern.Pattern = "*"
	if _, e = s.preflight(t.Context(), n, startSearch, badPattern); e == nil {
		t.Fatal("rebound search pattern")
	}
	dead := s
	dead.worker = func() (string, error) { return "", errors.New("missing consumer") }
	if _, e = dead.preflight(t.Context(), n, startSearch, r); e == nil {
		t.Fatal("accepted missing consumer")
	}
	version, e = s.preflight(t.Context(), n, startSearch, r)
	if e != nil {
		t.Fatal(e)
	}
	stale := s
	stale.worker = func() (string, error) { return "restarted-worker", nil }
	r.ExpectedVersion = version
	if _, e = stale.dispatch(WithGrant(t.Context(), startSearch, []string{"host", "share:Media"}), n, startSearch, r); !errors.Is(e, ErrNotApplied) {
		t.Fatal("accepted restarted worker generation")
	}
	active := filepath.Join(s.dir, "file.manager.active")
	fixtureFile(t, active, "other")
	if _, e = s.preflight(t.Context(), n, startSearch, r); e == nil {
		t.Fatal("would replace live worker")
	}
	if e = os.Remove(active); e != nil {
		t.Fatal(e)
	}
	started := searchFixtureApply(t, s, n, startSearch, r)
	if started.Values["state"] != "published" || started.Ref != r.Job {
		t.Fatal("bad publication receipt")
	}
	got, e := os.ReadFile(active)
	if e != nil || !bytes.Equal(got, raw) {
		t.Fatal("active record is not the claimed job")
	}
	quiet := map[string]bool{}
	s.sweep(t.Context(), quiet)
	s.sweep(t.Context(), quiet)
	if _, e = os.Stat(job.Source); e != nil {
		t.Fatal("live anchor cleaned")
	}
	if e = os.Remove(active); e != nil {
		t.Fatal(e)
	}
	s.sweep(t.Context(), quiet)
	s.sweep(t.Context(), quiet)
	if _, e = os.Lstat(job.Source); !os.IsNotExist(e) {
		t.Fatal("finished anchor retained")
	}
}

func TestQueueDispatchRejectsStaleOrInjectedQueue(t *testing.T) {
	s, n, r := searchSpoolFixture(t)
	q := searchFixtureApply(t, s, n, enqueueSearch, r)
	qpath := filepath.Join(s.dir, queueFileName)
	old, err := os.ReadFile(qpath)
	if err != nil {
		t.Fatal(err)
	}
	r.Job = q.Ref
	r.Generation = q.Values["generation"]
	altered := bytes.ReplaceAll(old, []byte(`"zfs":""`), []byte(`"zfs":"test"`))
	if bytes.Equal(old, altered) {
		t.Fatal("missing test field")
	}
	fixtureFile(t, qpath, string(altered))
	changed, err := readShareQueue(t.Context(), qpath)
	if err != nil {
		t.Fatal(err)
	}
	r.Job = changed.Items[0].ID
	r.Generation = changed.Generation
	if _, err = s.preflight(t.Context(), n, startSearch, r); err == nil {
		t.Fatal("accepted unsigned additional behavior")
	}
	if _, err = os.Lstat(filepath.Join(s.dir, "file.manager.active")); !os.IsNotExist(err) {
		t.Fatal("unexpected activation")
	}
	r.Job = ""
	r.Pattern = "duplicate"
	q = searchFixtureApply(t, s, n, enqueueSearch, r)
	r.Generation = q.Values["generation"]
	r.Job = q.Ref
	if _, err = s.preflight(t.Context(), n, startSearch, r); err == nil {
		t.Fatal("would activate another row")
	}
}
func TestQueueDispatchRecoveryRestoresOnlyUnpublishedClaims(t *testing.T) {
	s, n, r := searchSpoolFixture(t)
	queued := searchFixtureApply(t, s, n, enqueueSearch, r)
	qpath := filepath.Join(s.dir, queueFileName)
	line, err := os.ReadFile(qpath)
	if err != nil {
		t.Fatal(err)
	}
	var row searchQueueRow
	if err = json.Unmarshal(line, &row); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(row.Source)
	if err = queueRelocate(qpath, filepath.Join(dir, "claim")); err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, filepath.Join(dir, "prepared"), string(line))
	quiet := map[string]bool{}
	s.sweep(t.Context(), quiet)
	restored, err := readShareQueue(t.Context(), qpath)
	if err != nil || len(restored.Items) != 1 || restored.Items[0].ID != queued.Ref {
		t.Fatal("lost unpublished claim")
	}
	if err = queueRelocate(qpath, filepath.Join(dir, "claim")); err != nil {
		t.Fatal(err)
	}
	s.sweep(context.Background(), quiet)
	if _, err = os.Lstat(qpath); !os.IsNotExist(err) {
		t.Fatal("replayed a published claim")
	}
}

func TestQueueDispatchAfterPrecedingNativeUndo(t *testing.T) {
	s, n, r := searchSpoolFixture(t)
	queued := searchFixtureApply(t, s, n, enqueueSearch, r)
	path := filepath.Join(s.dir, queueFileName)
	row, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	// The native non-tail undo preserves the next item's inode/row bytes
	// by turning the removed span into JSON's permitted leading whitespace.
	fixtureFile(t, path, "      "+string(row))
	q, e := readShareQueue(t.Context(), path)
	if e != nil {
		t.Fatal(e)
	}
	if len(q.Items) != 1 || q.Items[0].ID != queued.Ref {
		t.Fatal("padding changed job identifier")
	}
	r.Generation = q.Generation
	r.Job = q.Items[0].ID
	published := searchFixtureApply(t, s, n, startSearch, r)
	if published.Ref != queued.Ref {
		t.Fatal("activated wrong padded job")
	}
	b, e := os.ReadFile(filepath.Join(s.dir, "file.manager.active"))
	if e != nil || !bytes.Equal(b, row) {
		t.Fatal("noncanonical active record")
	}
}

func TestQueueDispatchRestoreEmptyNativeQueue(t *testing.T) {
	s, n, r := searchSpoolFixture(t)
	original := searchFixtureApply(t, s, n, enqueueSearch, r)
	path := filepath.Join(s.dir, queueFileName)
	b, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	var row searchQueueRow
	if e = json.Unmarshal(b, &row); e != nil {
		t.Fatal(e)
	}
	dir := filepath.Dir(row.Source)
	if e = queueRelocate(path, filepath.Join(dir, "claim")); e != nil {
		t.Fatal(e)
	}
	fixtureFile(t, filepath.Join(dir, "prepared"), string(b))
	fixtureFile(t, path, "")
	s.sweep(t.Context(), map[string]bool{})
	q, e := readShareQueue(t.Context(), path)
	if e != nil || len(q.Items) != 1 || q.Items[0].ID != original.Ref {
		t.Fatal("recovery failed on existing empty queue")
	}
	if _, e = os.Stat(filepath.Join(dir, "claim")); !os.IsNotExist(e) {
		t.Fatal("restored claim retained")
	}
}

func TestQueueDispatchImportsStockSearchOnPinnedSource(t *testing.T) {
	s, n, r := searchSpoolFixture(t)
	r.Share, r.Source = "Media", ""
	row := searchQueueRow{Action: 15, Source: r.sourcePath(n.mountPath(), s.flash), Target: r.Pattern, Title: "查找", Task: "查找", Exist: "--ignore-existing"}
	qpath := filepath.Join(s.dir, queueFileName)
	setQueue := func(row searchQueueRow) {
		t.Helper()
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		// PHP's json_encode escapes slashes by default.
		raw = bytes.ReplaceAll(raw, []byte("/"), []byte(`\/`))
		fixtureFile(t, qpath, string(raw)+"\n")
		q, err := readShareQueue(t.Context(), qpath)
		if err != nil || len(q.Items) != 1 {
			t.Fatal(q, err)
		}
		r.Generation, r.Job = q.Generation, q.Items[0].ID
	}
	for _, change := range []func(*searchQueueRow){
		func(v *searchQueueRow) { v.Source = filepath.Join(n.mountPath(), "user", "Other") },
		func(v *searchQueueRow) { v.Target = "different" },
		func(v *searchQueueRow) { v.ZFS = "cache" },
		func(v *searchQueueRow) { v.Action = 8 },
	} {
		other := row
		change(&other)
		setQueue(other)
		if _, err := s.preflight(t.Context(), n, startSearch, r); err == nil {
			t.Fatal("accepted a different queued operation or target")
		}
	}
	setQueue(row)
	shareTable(t, n, "shares", "[Other]\nname=Other\n")
	if _, err := s.preflight(t.Context(), n, startSearch, r); err == nil {
		t.Fatal("accepted a directory after emhttp removed the share")
	}
	shareTable(t, n, "shares", "[Media]\nname=Media\n")
	version, err := s.preflight(t.Context(), n, startSearch, r)
	if err != nil {
		t.Fatal(err)
	}
	r.ExpectedVersion = version
	if _, err := s.dispatch(WithGrant(t.Context(), startSearch, []string{"host"}), n, startSearch, r); !errors.Is(err, ErrNotApplied) {
		t.Fatal("accepted a host-only grant for share search")
	}
	// A replacement at the same share name needs a fresh plan.
	original := r.sourcePath(n.mountPath(), s.flash)
	moved := original + ".previous"
	if err := os.Rename(original, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(original, 0700); err != nil {
		t.Fatal(err)
	}
	grant := WithGrant(t.Context(), startSearch, []string{"host", "share:Media"})
	if _, err := s.dispatch(grant, n, startSearch, r); !errors.Is(err, ErrNotApplied) {
		t.Fatal("stale plan accepted a replacement source")
	}
	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, original); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.base()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("planning created a search mount")
	}
	ref := searchFixtureApply(t, s, n, startSearch, r)
	if ref.Ref != r.Job || ref.Values["state"] != "published" {
		t.Fatal(ref)
	}
	active, err := os.ReadFile(filepath.Join(s.dir, "file.manager.active"))
	if err != nil {
		t.Fatal(err)
	}
	var observed searchQueueRow
	if json.Unmarshal(active, &observed) != nil || observed.Source == row.Source || !bytes.Equal(active, searchQueueLine(observed.Source, r.Pattern)) {
		t.Fatal("stock row was not rewritten to a pinned search")
	}
	if _, err := s.jobDir(observed.Source); err != nil {
		t.Fatal(err)
	}
}
