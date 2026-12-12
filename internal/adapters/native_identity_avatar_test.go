package adapters

import (
	"bytes"
	"github.com/lrvy/unraid-cli/internal/disk"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeUserAvatarBoundToManagedAccount(t *testing.T) {
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	n := &NativeIdentity{root: root}
	for path, value := range map[string]string{"/etc/passwd": "alice:x:1001:100::/:/bin/false\n", "/etc/shadow": "", "/var/local/emhttp/users.ini": "[root]\nname=root\n[alice]\nname=alice\n"} {
		p := n.path(path)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	ctx := WithGrant(t.Context(), userUpdate, []string{"user:alice"})
	before, e := n.UserVersion(ctx, userUpdate, "user:alice")
	if e != nil {
		t.Fatal(e)
	}
	if _, e := n.Avatar(ctx, "alice", []byte("invalid"), false); e == nil {
		t.Fatal("invalid avatar accepted")
	}
	r, e := n.Avatar(ctx, "alice", b.Bytes(), false)
	if e != nil || r.Ref != "avatar:"+disk.Hash(b.Bytes()) {
		t.Fatal("avatar was not verified", e)
	}
	after, e := n.UserVersion(ctx, userUpdate, "user:alice")
	if e != nil || before == after {
		t.Fatal("avatar change did not invalidate target version")
	}
	r, e = n.Avatar(ctx, "alice", nil, true)
	if e != nil || r.Ref != "avatar:absent" {
		t.Fatal("avatar reset not confirmed", e)
	}
}
