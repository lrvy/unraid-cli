package adapters

import (
	"context"
	"github.com/lrvy/unraid-cli/internal/disk"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type NativeShares struct{}

const shareDir = "/boot/config/shares"

func sharePath(id string) (string, error) {
	if !safe(id) {
		return "", errTarget
	}
	return filepath.Join(shareDir, id+".cfg"), nil
}
func (NativeShares) Version(ctx context.Context, key string) (string, error) {
	id, ok := strings.CutPrefix(key, "share:")
	if !ok {
		return "", errTarget
	}
	p, e := sharePath(id)
	if e != nil {
		return "", e
	}
	b, e := regular(p)
	return disk.Hash(b), e
}
func (NativeShares) Names(ctx context.Context, id string) (List[string], error) {
	return listNames(shareDir, ".cfg", id)
}

var shareFields = map[string]string{"comment": "shareComment", "export": "shareExport", "security": "shareSecurity", "allocator": "shareAllocator"}

func (NativeShares) Config(ctx context.Context, id string) (Fields, error) {
	p, e := sharePath(id)
	if e != nil {
		return Fields{}, e
	}
	b, e := regular(p)
	m := parseINI(string(b))[""]
	out := Fields{map[string]string{}}
	for k, n := range shareFields {
		out.Values[k] = m[n]
	}
	return out, e
}
func (NativeShares) Update(ctx context.Context, id string, fields map[string]string) (Reference, error) {
	if e := authorize(ctx, "shares.config.update", "share:"+id); e != nil {
		return Reference{}, e
	}
	p, e := sharePath(id)
	if e != nil {
		return Reference{}, e
	}
	m := map[string]string{}
	for k, v := range fields {
		n, ok := shareFields[k]
		if !ok {
			return Reference{}, errTarget
		}
		m[n] = v
	}
	return saveConfig(p, m)
}
func (n NativeShares) Files(ctx context.Context, id, path string) (List[string], error) {
	out := List[string]{[]string{}}
	if _, e := n.Version(ctx, "share:"+id); e != nil {
		return out, e
	}
	return shareFiles("/mnt/user", id, path)
}
func shareFiles(parent, id, path string) (List[string], error) {
	out := List[string]{[]string{}}
	if !safe(id) || !fs.ValidPath(path) {
		return out, errTarget
	}
	base, e := os.OpenRoot(parent)
	if e != nil {
		return out, e
	}
	defer base.Close()
	initial, e := base.Lstat(id)
	if e != nil || !initial.IsDir() {
		return out, errTarget
	}
	root, e := base.OpenRoot(id)
	if e != nil {
		return out, e
	}
	defer root.Close()
	opened, e := root.Stat(".")
	if e != nil || !os.SameFile(initial, opened) {
		return out, errTarget
	}
	entries, e := fs.ReadDir(root.FS(), path)
	for _, entry := range entries {
		out.Items = append(out.Items, entry.Name())
	}
	return out, e
}
