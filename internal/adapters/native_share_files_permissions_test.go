package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeShareFileRecursivePermissions(t *testing.T) {
	base := t.TempDir()
	top := filepath.Join(base, "media", "tree")
	if err := os.MkdirAll(filepath.Join(top, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	leaf := filepath.Join(top, "sub", "child")
	sibling := filepath.Join(base, "media", "other")
	for _, p := range []string{leaf, sibling} {
		if err := os.WriteFile(p, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const action = "shares.file.permissions.update"
	r := ShareFileChange{Share: "media", Path: "tree", Mode: "750"}
	ctx := WithGrant(t.Context(), action, r.keys(action))
	if _, err := changeShareFile(ctx, base, action, r); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(leaf)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("nonrecursive change touched child", err)
	}
	r.Recursive = true
	old, err := shareFileVersion(ctx, base, "share:media", action, r)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(leaf, 0640); err != nil {
		t.Fatal(err)
	}
	current, err := shareFileVersion(ctx, base, "share:media", action, r)
	if err != nil || current == old {
		t.Fatal("nested change did not invalidate plan")
	}
	link := filepath.Join(top, "sub", "alias")
	if err = os.Symlink(sibling, link); err != nil {
		t.Fatal(err)
	}
	r.Mode = "755"
	if _, err = changeShareFile(ctx, base, action, r); !errors.Is(err, ErrNotApplied) {
		t.Fatal("unsafe subtree not rejected before change", err)
	}
	st, err = os.Stat(top)
	if err != nil || st.Mode().Perm() != 0750 {
		t.Fatal("changed parent before rejecting unsafe subtree", err)
	}
	if err = os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err = os.Link(sibling, link); err != nil {
		t.Fatal(err)
	}
	if _, err = changeShareFile(ctx, base, action, r); !errors.Is(err, ErrNotApplied) {
		t.Fatal("hard link accepted", err)
	}
	if err = os.Remove(link); err != nil {
		t.Fatal(err)
	}
	uid, gid := os.Geteuid(), os.Getegid()
	r.UID, r.GID = &uid, &gid
	ref, err := changeShareFile(ctx, base, action, r)
	if err != nil || len(ref.Ref) != 64 || ref.Values["entries"] != "3" || ref.Values["state"] != "verified" || ref.Values["mode"] != "755" {
		t.Fatalf("readback %#v %v", ref, err)
	}
	for _, p := range []string{top, filepath.Join(top, "sub"), leaf} {
		st, err := os.Stat(p)
		if err != nil || st.Mode().Perm() != 0755 {
			t.Fatal("descendant mismatch", p, err)
		}
	}
	st, err = os.Stat(sibling)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("affected sibling", err)
	}
}

func TestFakeShareFileRecursivePermissions(t *testing.T) {
	a, f := NewFake()
	f.Versions["share:media"] = "v1"
	f.Directories["media/."] = []string{"tree", "sibling"}
	f.Directories["media/tree"] = []string{"sub"}
	f.Directories["media/tree/sub"] = []string{"leaf"}
	const action = "shares.file.permissions.update"
	uid := 17
	r := ShareFileChange{Share: "media", Path: "tree", UID: &uid, Recursive: true}
	ref, err := a.Shares.ChangeFile(WithGrant(t.Context(), action, r.keys(action)), action, r)
	if err != nil || ref.Values["uid"] != "17" || ref.Values["entries"] != "3" || ref.Values["state"] != "verified" {
		t.Fatalf("fake evidence %#v %v", ref, err)
	}
	for _, p := range []string{"tree", "tree/sub", "tree/sub/leaf"} {
		if f.share["media/"+p].UID != 17 {
			t.Fatal("missed entry", p)
		}
	}
	if f.share["media/sibling"].UID == 17 {
		t.Fatal("affected sibling")
	}
}

// The original request context may be canceled after the last chmod. A
// completed mutation with a missing post-read must not yield success.
type stopAfterShareMode struct {
	context.Context
	name string
	mode os.FileMode
}

func (c stopAfterShareMode) Err() error {
	if st, err := os.Stat(c.name); err == nil && st.Mode().Perm() == c.mode {
		return context.Canceled
	}
	return c.Context.Err()
}

func TestNativeShareFileRecursivePermissionsRequireFinalReadback(t *testing.T) {
	parent := t.TempDir()
	top := filepath.Join(parent, "media", "folder")
	if err := os.MkdirAll(top, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(top, "child"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	const action = "shares.file.permissions.update"
	r := ShareFileChange{Share: "media", Path: "folder", Mode: "755", Recursive: true}
	ctx := WithGrant(stopAfterShareMode{t.Context(), top, 0755}, action, r.keys(action))
	result, err := changeShareFile(ctx, parent, action, r)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNotApplied) || result.Ref != "" {
		t.Fatalf("reported an outcome without final readback: %#v %v", result, err)
	}
	st, err := os.Stat(top)
	if err != nil || st.Mode().Perm() != 0755 {
		t.Fatal("fixture did not reach mutation", err)
	}
}
