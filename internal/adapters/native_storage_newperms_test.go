package adapters

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeNewPermsSingleShare(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"media", "media/folder", "backup"} {
		if err := os.Mkdir(filepath.Join(dir, p), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"media/first", "media/folder/second", "backup/sibling"} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	status := filepath.Join(dir, "state.ini")
	if err := os.WriteFile(status, []byte("fsState=Stopped\nmdState=STOPPED\n"), 0600); err != nil {
		t.Fatal(err)
	}
	n := NativeStorage{arrayINI: status}
	key := "share:media"
	if _, err := n.newPermsVersionAt(t.Context(), dir, key); err == nil {
		t.Fatal("stopped array accepted")
	}
	if err := os.WriteFile(status, []byte("fsState=Started\nmdState=STARTED\n"), 0600); err != nil {
		t.Fatal(err)
	}
	v, err := n.newPermsVersionAt(t.Context(), dir, key)
	if err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(dir, "media/folder/second")
	if err = os.Chmod(second, 0500); err != nil {
		t.Fatal(err)
	}
	v2, err := n.newPermsVersionAt(t.Context(), dir, key)
	if err != nil || v == v2 {
		t.Fatal("stale nested file permission not detected", err)
	}
	uid, gid := os.Geteuid(), os.Getegid()
	deny := WithGrant(t.Context(), newPermsAction, []string{"share:backup"})
	if _, err = applyNewPerms(deny, dir, "media", uid, gid); err == nil {
		t.Fatal("accepted sibling grant")
	}
	ctx := WithGrant(t.Context(), newPermsAction, []string{key})
	link := filepath.Join(dir, "media/folder/outside")
	if err = os.Symlink("../../backup/sibling", link); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"plan", "apply"} {
		if op == "plan" {
			_, err = n.newPermsVersionAt(ctx, dir, key)
		} else {
			_, err = applyNewPerms(ctx, dir, "media", uid, gid)
		}
		if err == nil {
			t.Fatalf("symlink accepted on %s", op)
		}
	}
	st, err := os.Stat(filepath.Join(dir, "media/first"))
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("modified before tree was validated")
	}
	if err = os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err = os.Link(filepath.Join(dir, "backup/sibling"), link); err != nil {
		t.Fatal(err)
	}
	if _, err = applyNewPerms(ctx, dir, "media", uid, gid); err == nil {
		t.Fatal("sibling hard link was accepted")
	}
	if err = os.Remove(link); err != nil {
		t.Fatal(err)
	}
	out, err := applyNewPerms(ctx, dir, "media", uid, gid)
	if err != nil || len(out.Ref) != 64 || out.Values["files"] != "2" || out.Values["directories"] != "2" || out.Values["state"] != "verified" {
		t.Fatalf("newperms %#v %v", out, err)
	}
	for p, want := range map[string]os.FileMode{"media": 0777, "media/folder": 0777, "media/first": 0666, "media/folder/second": 0444, "backup/sibling": 0600} {
		st, err := os.Stat(filepath.Join(dir, p))
		if err != nil || st.Mode().Perm() != want {
			t.Errorf("%s mode %v, expected %o; err %v", p, st, want, err)
		}
	}
}
