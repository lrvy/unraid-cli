package adapters

import (
	"bytes"
	"context"
	"errors"
	"github.com/lrvy/unraid-cli/internal/disk"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type NativeIdentity struct{}

func (*NativeIdentity) Users(ctx context.Context, id string) (List[string], error) {
	s, e := file("/etc/passwd")
	out := List[string]{[]string{}}
	if e != nil {
		return out, e
	}
	for _, line := range strings.Split(s, "\n") {
		name, _, ok := strings.Cut(line, ":")
		if ok && safe(name) && (id == "" || id == name) {
			out.Items = append(out.Items, name)
		}
	}
	if id != "" && len(out.Items) != 1 {
		return out, errTarget
	}
	return out, nil
}
func (n *NativeIdentity) Version(ctx context.Context, key string) (string, error) {
	if strings.HasPrefix(key, "share:") {
		return (NativeShares{}).Version(ctx, key)
	}
	user, ok := strings.CutPrefix(key, "user:")
	if !ok || !safe(user) {
		return "", errTarget
	}
	s, e := file("/etc/passwd")
	if e != nil {
		return "", e
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, user+":") {
			return hash(line), nil
		}
	}
	return "", errTarget
}
func (n *NativeIdentity) Credential(ctx context.Context, user, secret string, seal SealCredential) (Reference, error) {
	if e := authorize(ctx, "identity.credential.set", "user:"+user); e != nil {
		return Reference{}, e
	}
	if _, e := n.Version(ctx, "user:"+user); e != nil || secret == "" {
		return Reference{}, errTarget
	}
	return seal(secret), nil
}
func accessConfig(data []byte, user, access string) ([]byte, error) {
	if !safe(user) || !slices.Contains([]string{"none", "read", "write"}, access) {
		return nil, errTarget
	}
	values := parseINI(string(data))[""]
	changes := map[string]string{}
	for k, mode := range map[string]string{"shareReadList": "read", "shareWriteList": "write"} {
		var users []string
		for _, u := range strings.Split(values[k], ",") {
			u = strings.TrimSpace(u)
			if u != "" && u != user {
				users = append(users, u)
			}
		}
		if mode == access {
			users = append(users, user)
		}
		changes[k] = strings.Join(users, ",")
	}
	return patch(data, changes)
}
func (n *NativeIdentity) ShareAccess(ctx context.Context, user string, shares []string, access string) (Reference, error) {
	keys := []string{"user:" + user}
	for _, id := range shares {
		keys = append(keys, "share:"+id)
	}
	if e := authorize(ctx, "identity.share_access.update", keys...); e != nil {
		return Reference{}, e
	}
	if _, e := n.Version(ctx, "user:"+user); e != nil {
		return Reference{}, e
	}
	return commitAccess(shareDir, user, shares, access)
}

// Stage a complete sibling directory. Fail closed on unsupported filesystems,
// missing targets, symlinks, non-regular entries, or a changed source snapshot.
func commitAccess(dir, user string, shares []string, access string) (ref Reference, err error) {
	// Before the one publish syscall no target file has been changed. Errors
	// after publication (such as a parent fsync failure) remain ambiguous.
	published := false
	defer func() {
		if err != nil && !published {
			err = errors.Join(ErrNotApplied, err)
		}
	}()
	if len(shares) == 0 {
		return Reference{}, errTarget
	}
	updates := map[string]bool{}
	for _, id := range shares {
		if !safe(id) || updates[id+".cfg"] {
			return Reference{}, errTarget
		}
		updates[id+".cfg"] = true
	}
	stage, e := os.MkdirTemp(filepath.Dir(dir), ".shares-")
	if e != nil {
		return Reference{}, e
	}
	defer os.RemoveAll(stage)
	entries, e := os.ReadDir(dir)
	if e != nil {
		return Reference{}, e
	}
	original := map[string][]byte{}
	var versions []string
	for _, entry := range entries {
		file := entry.Name()
		b, e := regular(filepath.Join(dir, file))
		if e != nil {
			return Reference{}, e
		}
		original[file] = b
		if updates[file] {
			b, e = accessConfig(b, user, access)
			if e != nil {
				return Reference{}, e
			}
			versions = append(versions, file+":"+disk.Hash(b))
			delete(updates, file)
		}
		if e = disk.Write(filepath.Join(stage, file), b); e != nil {
			return Reference{}, e
		}
	}
	if len(updates) > 0 {
		return Reference{}, errTarget
	}
	entries, e = os.ReadDir(dir)
	if e != nil || len(entries) != len(original) {
		return Reference{}, errTarget
	}
	for _, f := range entries {
		b, e := regular(filepath.Join(dir, f.Name()))
		old, ok := original[f.Name()]
		if !ok || e != nil || !bytes.Equal(b, old) {
			return Reference{}, errTarget
		}
	}
	if e = disk.Exchange(dir, stage); e != nil {
		return Reference{}, e
	}
	published = true
	parent, e := os.Open(filepath.Dir(dir))
	if e != nil {
		return Reference{}, e
	}
	defer parent.Close()
	if e = parent.Sync(); e != nil {
		return Reference{}, e
	}
	return Reference{Ref: hash(strings.Join(versions, "\n"))}, nil
}
