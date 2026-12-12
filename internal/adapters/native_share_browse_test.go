package adapters

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
)

func shareBrowseFixture(t *testing.T) (NativeShares, string) {
	t.Helper()
	mount := t.TempDir()
	for _, p := range []string{"user/media/album", "user/backup"} {
		if err := os.MkdirAll(filepath.Join(mount, p), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return NativeShares{mountDir: mount}, filepath.Join(mount, "user", "media")
}

func TestNativeShareDirectoryCreate(t *testing.T) {
	n, base := shareBrowseFixture(t)
	const action = "shares.directory.create"
	name := "album/A name"
	grant := WithGrant(t.Context(), action, []string{"share:media"})
	gen, err := n.DirectoryVersion(grant, "media", name)
	if err != nil || gen == "" {
		t.Fatal("missing absent generation", err)
	}
	for _, key := range []string{"share:backup", "host"} {
		if _, err = n.CreateDirectory(WithGrant(t.Context(), action, []string{key}), "media", name); !errors.Is(err, ErrNotApplied) {
			t.Fatal("unexpected unauthorized result", err)
		}
	}
	if _, err = os.Stat(filepath.Join(base, name)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("unauthorized creation")
	}
	var wg sync.WaitGroup
	ch := make(chan Reference, 2)
	for range 2 {
		wg.Go(func() {
			ref, err := n.CreateDirectory(grant, "media", name)
			if err == nil {
				ch <- ref
			} else if !errors.Is(err, ErrNotApplied) {
				t.Errorf("concurrent mkdir: %v", err)
			}
		})
	}
	wg.Wait()
	close(ch)
	if len(ch) != 1 {
		t.Fatalf("successful creates: %d", len(ch))
	}
	out := <-ch
	wantUID, wantGID := os.Geteuid(), os.Getegid()
	if os.Geteuid() == 0 {
		wantUID, wantGID = 99, 100
	}
	if len(out.Ref) != 64 || out.Values["mode"] != "777" || out.Values["state"] != "created" || out.Values["uid"] != strconv.Itoa(wantUID) || out.Values["gid"] != strconv.Itoa(wantGID) {
		t.Fatalf("invalid post-state %#v", out)
	}
	st, err := os.Stat(filepath.Join(base, name))
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0777 {
		t.Fatal("directory creation failed", err)
	}
	if _, err = n.DirectoryVersion(grant, "media", name); err == nil {
		t.Fatal("existing directory accepted at preflight")
	}
	if err = os.Symlink("../../backup", filepath.Join(base, "album", "alias")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{".", "/bad", "../backup/bad", "album/alias/bad"} {
		if _, err = n.CreateDirectory(grant, "media", bad); err == nil {
			t.Fatal("created outside directory", bad)
		}
	}
}

func TestNativeShareSearchBoundaries(t *testing.T) {
	n, base := shareBrowseFixture(t)
	for _, name := range []string{"One.TXT", "album/Two.txt", "album/Other.bin", "../backup/private.txt"} {
		if err := os.WriteFile(filepath.Join(base, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../backup", filepath.Join(base, "outside")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, ".unraid-cli-private"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, ".unraid-cli-private", "partial.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	result, err := n.SearchFiles(ctx, "media", ".", "*.tXt", 2)
	if err != nil || result.Truncated || !slices.Equal(result.Items, []string{"One.TXT", "album/Two.txt"}) {
		t.Fatalf("unconfined or wrong search: %#v %v", result, err)
	}
	result, err = n.SearchFiles(ctx, "media", ".", "*.txt", 1)
	if err != nil || !result.Truncated || len(result.Items) != 1 {
		t.Fatalf("truncation: %#v %v", result, err)
	}
	result, err = n.SearchFiles(ctx, "media", "album", "A?B[Uu]M", 1)
	if err != nil || result.Truncated || !slices.Equal(result.Items, []string{"album"}) {
		t.Fatalf("matching start node: %#v %v", result, err)
	}
	for _, test := range []struct {
		dir, pattern string
		limit        int
	}{{"outside", "*", 2}, {"../backup", "*", 2}, {".unraid-cli-private", "*", 2}, {".", "[", 2}, {".", "a/b", 2}, {".", "*", 0}, {".", "*", 1001}} {
		if _, err = n.SearchFiles(ctx, "media", test.dir, test.pattern, test.limit); err == nil {
			t.Fatal("unsafe search", test)
		}
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = n.SearchFiles(stopped, "media", ".", "*", 1); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled search continued", err)
	}
}

func TestFakeShareBrowseWorkflow(t *testing.T) {
	a, state := NewFake()
	state.Versions["share:media"] = "fixture"
	state.Directories["media/."] = []string{"existing"}
	ctx := t.Context()
	const action = "shares.directory.create"
	grant := WithGrant(ctx, action, []string{"share:media"})
	for _, p := range []string{"logs", "logs/needle"} {
		if _, err := a.Shares.DirectoryVersion(ctx, "media", p); err != nil {
			t.Fatal(err)
		}
		out, err := a.Shares.CreateDirectory(grant, "media", p)
		if err != nil || out.Values["uid"] != "99" || out.Values["gid"] != "100" || out.Values["mode"] != "777" {
			t.Fatalf("directory %#v %v", out, err)
		}
	}
	if _, err := a.Shares.CreateDirectory(grant, "media", "logs"); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("duplicate directory: %v", err)
	}
	found, err := a.Shares.SearchFiles(ctx, "media", ".", "NEED*", 1)
	if err != nil || found.Truncated || !slices.Equal(found.Items, []string{"logs/needle"}) {
		t.Fatalf("search %#v %v", found, err)
	}
	found, err = a.Shares.SearchFiles(ctx, "media", "logs", "*", 1)
	if err != nil || !found.Truncated || len(found.Items) != 1 {
		t.Fatalf("bounded search %#v %v", found, err)
	}
}
