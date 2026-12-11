package adapters

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestSSHKeySetRequiresDigestAndNativeReadback(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	for _, b := range [][]byte{[]byte("ssh-ed25519"), pub} {
		binary.Write(&wire, binary.BigEndian, uint32(len(b)))
		wire.Write(b)
	}
	input := "ssh-ed25519 " + base64.StdEncoding.EncodeToString(wire.Bytes()) + " test-generated\n"
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := &NativeIdentity{root: root}
	for p, val := range map[string]string{"/etc/passwd": "root:x:0:0::/root:/bin/bash\n", "/etc/shadow": "", "/var/local/emhttp/users.ini": "[root]\nname=root\n", authorizedKeys: "# initial\n"} {
		p = n.path(p)
		if err = os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(p, []byte(val), 0600); err != nil {
			t.Fatal(err)
		}
	}
	digest := hash(input)
	if _, err = n.SetSSHKeys(WithGrant(t.Context(), sshKeyAction, []string{"user:root"}), digest, input, false); err == nil {
		t.Fatal("missing keyset grant")
	}
	ctx := WithGrant(t.Context(), sshKeyAction, []string{"user:root", "ssh_keyset:" + digest})
	if _, err = n.SetSSHKeys(ctx, digest, input+"other", false); err == nil {
		t.Fatal("digest mismatch accepted")
	}
	old, _ := n.SSHKeyVersion(ctx)
	r, err := n.SetSSHKeys(ctx, digest, input, false)
	if err != nil || r.Ref != "persisted:"+digest {
		t.Fatal("synthetic public key write failed", err)
	}
	got, err := n.SSHKeys(ctx)
	if err != nil || len(got.Items) != 1 {
		t.Fatal("native key fingerprint missing", err)
	}
	after, _ := n.SSHKeyVersion(ctx)
	if after == old {
		t.Fatal("native change failed to invalidate version")
	}
	if _, err = publicKeyFingerprints(ctx, []byte("ssh-ed25519 BAD%")); err == nil {
		t.Fatal("malformed key accepted")
	}
}
