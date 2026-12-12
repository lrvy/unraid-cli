package adapters

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const sshKeyAction = "identity.ssh_keys.update"
const authorizedKeys = "/boot/config/ssh/root/authorized_keys"

func publicKeyFingerprints(ctx context.Context, data []byte) (List[string], error) {
	out := List[string]{Items: []string{}}
	if len(data) > 16<<10 || !utf8.Valid(data) || bytes.ContainsRune(data, 0) {
		return out, errTarget
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.Contains(line, "PRIVATE KEY") {
			return out, errTarget
		}
		check := exec.CommandContext(ctx, "/usr/bin/ssh-keygen", "-E", "sha256", "-l", "-f", "-")
		check.Stdin = strings.NewReader(line + "\n")
		b, err := check.Output()
		fields := strings.Fields(string(b))
		if err != nil || len(fields) < 3 || !strings.HasPrefix(fields[1], "SHA256:") {
			return out, errTarget
		}
		out.Items = append(out.Items, fields[1])
	}
	return out, nil
}
func (n *NativeIdentity) sshKeyData() ([]byte, error) {
	p := n.path(authorizedKeys)
	dir, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil || dir != filepath.Dir(p) {
		return nil, errTarget
	}
	st, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return []byte{}, nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > 16<<10 {
		return nil, errTarget
	}
	return regular(p)
}
func (n *NativeIdentity) SSHKeyVersion(ctx context.Context) (string, error) {
	v, err := n.UserVersion(ctx, userUpdate, "user:root")
	if err != nil {
		return "", err
	}
	b, err := n.sshKeyData()
	if err != nil {
		return "", err
	}
	return hash(v + ":" + disk.Hash(b)), nil
}
func (n *NativeIdentity) SSHKeys(ctx context.Context) (List[string], error) {
	b, err := n.sshKeyData()
	if err != nil {
		return List[string]{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return publicKeyFingerprints(ctx, b)
}
func (n *NativeIdentity) SetSSHKeys(ctx context.Context, digest, input string, clear bool) (Reference, error) {
	if err := authorize(ctx, sshKeyAction, "user:root", "ssh_keyset:"+digest); err != nil {
		return Reference{}, err
	}
	if hash(input) != digest || len(input) > 16<<10 {
		return Reference{}, ErrNotApplied
	}
	raw := []byte(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(input))
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	keys, err := publicKeyFingerprints(ctx, raw)
	if err != nil || (len(keys.Items) == 0) != clear {
		return Reference{}, ErrNotApplied
	}
	if _, err = n.SSHKeyVersion(ctx); err != nil {
		return Reference{}, ErrNotApplied
	}
	if err = disk.Write(n.path(authorizedKeys), raw); err != nil {
		return Reference{}, err
	}
	b, err := n.sshKeyData()
	if err != nil || !bytes.Equal(raw, b) {
		return Reference{}, errTarget
	}
	return Reference{Ref: "persisted:" + disk.Hash(b)}, nil
}
func (f FakeIdentity) SSHKeyVersion(ctx context.Context) (string, error) {
	defer f.locked("version")()
	return hash(f.Versions["host"] + ":" + f.Versions["ssh-keys"]), nil
}
func (f FakeIdentity) SSHKeys(ctx context.Context) (List[string], error) {
	defer f.locked("sshKeys")()
	return publicKeyFingerprints(ctx, []byte(f.identity.authorizedKeys))
}
func (f FakeIdentity) SetSSHKeys(ctx context.Context, digest, input string, clear bool) (Reference, error) {
	if err := authorize(ctx, sshKeyAction, "user:root", "ssh_keyset:"+digest); err != nil {
		return Reference{}, err
	}
	keys, e := publicKeyFingerprints(ctx, []byte(input))
	if e != nil || hash(input) != digest || (len(keys.Items) == 0) != clear {
		return Reference{}, ErrNotApplied
	}
	defer f.locked("setSSHKeys")()
	f.identity.authorizedKeys = input
	f.Versions["ssh-keys"] = digest
	return Reference{Ref: "persisted:" + digest}, nil
}
