package adapters

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func TestNativeShareFileWorkflow(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"media", "backup"} {
		if err := os.Mkdir(filepath.Join(base, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	req := ShareFileChange{Share: "media", Path: "sample.bin", Data: []byte{0, 1, 2, 3}}
	apply := func(action string, r ShareFileChange) (Reference, error) {
		return changeShareFile(WithGrant(ctx, action, r.keys(action)), base, action, r)
	}
	const write = "shares.file.write"
	gen, err := shareFileVersion(ctx, base, "share:media", write, req)
	if err != nil {
		t.Fatal(err)
	}
	out, err := apply(write, req)
	if err != nil || out.Ref != disk.Hash(req.Data) || out.Values["size"] != "4" {
		t.Fatalf("write %#v %v", out, err)
	}
	after, err := shareFileVersion(ctx, base, "share:media", write, req)
	if err != nil || after == gen {
		t.Fatalf("absent file generation did not change: %v", err)
	}
	req.Data = []byte{7, 0}
	if _, err = apply(write, req); err != nil {
		t.Fatal(err)
	}
	answer, err := readShareFile(ctx, base, "media", req.Path)
	if err != nil || !bytes.Equal(req.Data, answer.Bytes) || answer.Filename != req.Path {
		t.Fatalf("read %#v %v", answer, err)
	}
	const copyFile = "shares.file.copy"
	dest := ShareFileChange{Share: "media", Path: req.Path, DestinationShare: "backup", Destination: "copy.bin"}
	for _, keys := range [][]string{{"share:media"}, {"share:backup"}} {
		if _, err = changeShareFile(WithGrant(ctx, copyFile, keys), base, copyFile, dest); err == nil {
			t.Fatal("copy allowed with partial grant", keys)
		}
	}
	if _, err = os.Stat(filepath.Join(base, "backup", "copy.bin")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("unapproved side effect", err)
	}
	ref, err := apply(copyFile, dest)
	if err != nil || ref.Ref != disk.Hash(req.Data) {
		t.Fatalf("copy %#v %v", ref, err)
	}
	if _, err = apply(copyFile, dest); err == nil {
		t.Fatal("copy replaced existing file")
	}
	newName := ShareFileChange{Share: "backup", Path: "copy.bin", Destination: "renamed"}
	if _, err = apply("shares.file.rename", newName); err != nil {
		t.Fatal(err)
	}
	local := ShareFileChange{Share: "backup", Path: "renamed", Mode: "640"}
	uid, gid := os.Geteuid(), os.Getegid()
	local.UID, local.GID = &uid, &gid
	perm, err := apply("shares.file.permissions.update", local)
	if err != nil || perm.Values["mode"] != "640" {
		t.Fatalf("permissions %#v %v", perm, err)
	}
	del, err := apply("shares.file.delete", local)
	if err != nil || del.Values["state"] != "absent" {
		t.Fatalf("delete %#v %v", del, err)
	}
	got, err := os.ReadFile(filepath.Join(base, "media", req.Path))
	if err != nil || !bytes.Equal(got, req.Data) {
		t.Fatalf("wrong source after copy-delete: %v", err)
	}
}

func TestNativeShareFileBoundaries(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"ok", "other"} {
		if err := os.Mkdir(filepath.Join(base, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(base, "other", "original")
	if err := os.WriteFile(other, []byte("sibling"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../other", filepath.Join(base, "ok", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", filepath.Join(base, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, filepath.Join(base, "ok", "hard")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(base, "ok", "fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{".", "../other/original", "/foo", "link/original", "hard", "fifo", "a\\b"} {
		t.Run(relative, func(t *testing.T) {
			r := ShareFileChange{Share: "ok", Path: relative, Data: []byte("changed")}
			if _, err := readShareFile(t.Context(), base, "ok", relative); err == nil {
				t.Fatal("unsafe read")
			}
			for _, id := range []string{"shares.file.write", "shares.file.delete"} {
				_, err := changeShareFile(WithGrant(t.Context(), id, r.keys(id)), base, id, r)
				if err == nil {
					t.Fatalf("unsafe %s", id)
				}
			}
		})
	}
	if _, err := readShareFile(t.Context(), base, "alias", "original"); err == nil {
		t.Fatal("share root symlink accepted")
	}
	got, err := os.ReadFile(other)
	if err != nil || string(got) != "sibling" {
		t.Fatal("sibling changed")
	}
	if err = os.WriteFile(filepath.Join(base, "ok", "large"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Truncate(filepath.Join(base, "ok", "large"), shareArtifactLimit+1); err != nil {
		t.Fatal(err)
	}
	if _, err = readShareFile(t.Context(), base, "ok", "large"); err == nil {
		t.Fatal("oversize file accepted")
	}
}

func TestNativeShareFileConcurrentNoReplace(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "a"), 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "a")
	for _, file := range []string{"one", "two"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(file), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const action = "shares.file.rename"
	ctx := WithGrant(t.Context(), action, []string{"share:a"})
	ch := make(chan error, 2)
	var wg sync.WaitGroup
	for _, file := range []string{"one", "two"} {
		wg.Go(func() {
			_, e := changeShareFile(ctx, base, action, ShareFileChange{Share: "a", Path: file, Destination: "result"})
			ch <- e
		})
	}
	wg.Wait()
	close(ch)
	var ok int
	for err := range ch {
		if err == nil {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("%d successful renames", ok)
	}
	data, err := os.ReadFile(filepath.Join(dir, "result"))
	if err != nil || (string(data) != "one" && string(data) != "two") {
		t.Fatal("unexpected winner", err)
	}
}

func TestNativeShareFileDirectoryWorkflow(t *testing.T) {
	base := t.TempDir()
	tree := filepath.Join(base, "media", "tree")
	if err := os.MkdirAll(filepath.Join(tree, "sub"), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "sub", "child"), []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "backup"), 0700); err != nil {
		t.Fatal(err)
	}
	const copyFile = "shares.file.copy"
	r := ShareFileChange{Share: "media", Path: "tree", DestinationShare: "backup", Destination: "replica"}
	key := "share:media"
	old, err := shareFileVersion(t.Context(), base, key, copyFile, r)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(tree, "sub", "child"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	changed, err := shareFileVersion(t.Context(), base, key, copyFile, r)
	if err != nil || old == changed {
		t.Fatal("tree version ignored nested edit", err)
	}
	out, err := changeShareFile(WithGrant(t.Context(), copyFile, r.keys(copyFile)), base, copyFile, r)
	if err != nil || out.Values["size"] != "7" || len(out.Values["tree_sha256"]) != 64 {
		t.Fatalf("directory copy %#v %v", out, err)
	}
	data, err := os.ReadFile(filepath.Join(base, "backup", "replica", "sub", "child"))
	if err != nil || string(data) != "changed" {
		t.Fatalf("copied contents %q %v", data, err)
	}
	r.DestinationShare = "media"
	r.Destination = "tree/sub/y"
	if _, err = changeShareFile(WithGrant(t.Context(), copyFile, r.keys(copyFile)), base, copyFile, r); err == nil {
		t.Fatal("copied into self")
	}
	r = ShareFileChange{Share: "backup", Path: "replica"}
	action := "shares.file.delete"
	if _, err = changeShareFile(WithGrant(t.Context(), action, r.keys(action)), base, action, r); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(base, "backup", "replica")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("copy tree still present")
	}
	if _, err = os.Stat(filepath.Join(tree, "sub", "child")); err != nil {
		t.Fatal("affected source tree")
	}
}

func TestNativeShareFileReservedDirectory(t *testing.T) {
	base := t.TempDir()
	staged := filepath.Join(base, "media", ".unraid-cli-private")
	if err := os.MkdirAll(staged, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, "data"), []byte("pending"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".unraid-cli-private", filepath.Join(base, "media", "alias")); err != nil {
		t.Fatal(err)
	}
	list, err := listShareDirectory(base, "media", ".")
	if err != nil || len(list.Items) != 1 || list.Items[0] != "alias" {
		t.Fatalf("unexpected visible entries %#v %v", list, err)
	}
	for _, dir := range []string{".unraid-cli-private", "alias"} {
		if _, err := listShareDirectory(base, "media", dir); err == nil {
			t.Fatal("listed staging directory", dir)
		}
	}
	for _, name := range []string{".unraid-cli-private/data", "alias/data"} {
		if _, err := readShareFile(t.Context(), base, "media", name); err == nil {
			t.Fatalf("private staging path %s accepted", name)
		}
	}
}
