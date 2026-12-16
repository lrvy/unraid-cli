package server

import (
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/lrvy/unraid-cli/internal/artifacts"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func requireEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("expected %s to be empty, found %v", dir, entries)
	}
}

func TestExpiredDownloadReclaimsPair(t *testing.T) {
	f := setup(t)
	now := time.Now()
	f.s.Now = func() time.Time { return now }
	meta := check(t, f.upload(f.reader, "system.info.get", "host", strings.NewReader("payload")), 200)
	path := "/artifacts/" + meta["id"].(string)
	now = now.Add(time.Hour)
	check(t, f.req("GET", path, f.reader, "", nil), 410)
	check(t, f.req("GET", path, f.reader, "", nil), 404)
	requireEmptyDir(t, filepath.Join(f.dir, "artifacts"))
}

func TestStartupReclaimsOrphanedArtifacts(t *testing.T) {
	f := setup(t)
	meta := check(t, f.upload(f.reader, "system.info.get", "host", strings.NewReader("keep")), 200)
	f.s.Close()
	dir := filepath.Join(f.dir, "artifacts")
	for _, path := range []string{f.s.artifacts.BytesPath(disk.ID()), filepath.Join(dir, ".tmp-interrupted"), filepath.Join(dir, "missing-bytes.json")} {
		if err := os.WriteFile(path, []byte("orphan"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	f.restart()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected just the live pair after startup, got %v (%v)", entries, err)
	}
	if w := f.req("GET", "/artifacts/"+meta["id"].(string), f.reader, "", nil); w.Code != 200 || w.Body.String() != "keep" {
		t.Fatal("startup lost the live publication")
	}
}

func TestPeriodicArtifactSweepStopsOnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t)
		m := artifacts.Meta{ID: disk.ID(), Owner: "observer", Expires: time.Now().Add(reclaimInterval / 2)}
		if err := f.s.artifacts.Put(m, []byte("short lived")); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(reclaimInterval)
		requireEmptyDir(t, filepath.Join(f.dir, "artifacts"))
		f.s.Close()
		orphan := f.s.artifacts.BytesPath(m.ID)
		if err := os.WriteFile(orphan, nil, 0600); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(2 * reclaimInterval)
		if _, err := os.Stat(orphan); err != nil {
			t.Fatal("sweeper still active after Close:", err)
		}
	})
}

func TestFailedMetadataPublicationReclaimsBytes(t *testing.T) {
	store := artifacts.Store{Dir: t.TempDir()}
	m := artifacts.Meta{ID: disk.ID(), Owner: "observer", Expires: time.Now().Add(time.Hour)}
	bin := store.BytesPath(m.ID)
	dst := strings.TrimSuffix(bin, ".bin") + ".json"
	if err := os.MkdirAll(dst, 0700); err != nil { // fail the metadata rename, not the byte write
		t.Fatal(err)
	}
	err := store.Put(m, []byte("payload"))
	if rename, ok := errors.AsType[*os.LinkError](err); !ok || rename.Op != "rename" || rename.New != dst {
		t.Fatalf("expected a failed metadata rename, got %v", err)
	}
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	requireEmptyDir(t, filepath.Dir(bin))
}

func TestTransferRequiresExplicitScope(t *testing.T) {
	f := setup(t)
	for _, grant := range []struct{ action, target string }{{"", ""}, {"", "host"}, {"system.info.get", ""}} {
		check(t, f.upload(f.reader, grant.action, grant.target, strings.NewReader("data")), 422)
	}
	check(t, f.upload(f.reader, "docker.lifecycle.stop", first, strings.NewReader("data")), 403)
	requireEmptyDir(t, filepath.Join(f.dir, "artifacts"))
}

func TestTransferQuota(t *testing.T) {
	const payload = 440 // two payloads fit in 1 KiB, but two complete publications do not
	for _, limit := range []string{"subject", "total"} {
		t.Run(limit, func(t *testing.T) {
			f := setup(t)
			body := strings.Repeat("x", payload)
			meta := check(t, f.upload(f.reader, "system.info.get", "host", strings.NewReader(body)), 200)
			f.restart() // old publications must still count
			token := f.reader
			if limit == "subject" {
				f.s.artifacts.SubjectBytes = 1024
			} else {
				f.s.artifacts.TotalBytes = 1024
				token = f.admin // different subject, same store
			}
			if m := check(t, f.upload(token, "system.info.get", "host", strings.NewReader(body)), 413); m["code"] != "size_limit" {
				t.Fatal("expected artifact quota refusal")
			}
			entries, err := os.ReadDir(filepath.Join(f.dir, "artifacts"))
			if err != nil || len(entries) != 2 {
				t.Fatalf("failed transfer changed retained state: %v (%v)", entries, err)
			}
			if w := f.req("GET", "/artifacts/"+meta["id"].(string), f.reader, "", nil); w.Code != 200 || w.Body.Len() != payload {
				t.Fatal("quota refusal damaged existing publication")
			}
			if limit == "subject" {
				check(t, f.upload(f.admin, "system.info.get", "host", strings.NewReader(body)), 200)
			}
			f.s.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
			check(t, f.upload(token, "system.info.get", "host", strings.NewReader(body)), 200) // expired space is reusable
		})
	}
}

func TestSweepAndQuotaDuringUpload(t *testing.T) {
	f := setup(t)
	f.s.artifacts.TotalBytes = 1024
	body := strings.Repeat("x", 440)
	r, w := io.Pipe()
	defer w.Close()
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		defer r.Close()
		first <- f.upload(f.reader, "system.info.get", "host", r)
	}()
	if _, err := io.WriteString(w, body); err != nil {
		t.Fatal(err)
	}
	// The first payload is in flight and cannot publish until EOF. A tick
	// must neither unlink it as an orphan nor wait on this client's stream.
	swept := make(chan error, 1)
	go func() { swept <- f.s.artifacts.Sweep(time.Now()) }()
	select {
	case err := <-swept:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("sweep blocked on a client")
	}
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() { second <- f.upload(f.admin, "system.info.get", "host", strings.NewReader(body)) }()
	w.Close()
	id := check(t, <-first, 200)["id"].(string)
	check(t, <-second, 413)
	if got := f.req("GET", "/artifacts/"+id, f.reader, "", nil); got.Code != 200 || got.Body.String() != body {
		t.Fatal("sweep or competing upload damaged the active transfer")
	}
}

func TestIncompleteTransferReclaimsBytes(t *testing.T) {
	f := setup(t)
	body := io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(errors.New("interrupted")))
	m := check(t, f.upload(f.reader, "system.info.get", "host", body), 413)
	if m["code"] != "body_limit" {
		t.Fatalf("unexpected error code %q", m["code"])
	}
	requireEmptyDir(t, filepath.Join(f.dir, "artifacts"))
}

func TestCredentialReclaimedAtDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t)
		synctest.Sleep(reclaimInterval / 2) // deadline falls between periodic sweeps
		m := check(t, f.req("POST", "/credentials", f.reader, "", M{"action": "system.info.get", "target": "host", "secret": "fixture"}), 200)
		ref := m["ref"].(string)
		present := func() bool {
			f.s.vault.mu.Lock()
			defer f.s.vault.mu.Unlock()
			_, ok := f.s.vault.items[ref]
			return ok
		}
		synctest.Sleep(5*time.Minute - time.Nanosecond)
		if !present() {
			t.Fatal("credential was removed early")
		}
		synctest.Sleep(time.Nanosecond)
		if present() {
			t.Fatal("credential retained at deadline without another insert")
		}
	})
}
