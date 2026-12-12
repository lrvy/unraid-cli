package adapters

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

func (d *Docker) CatalogTemplates(_ context.Context, selector string) (List[string], error) {
	out := List[string]{Items: []string{}}
	base := d.localPath("/boot/config/plugins/dockerMan/templates")
	real, e := filepath.EvalSymlinks(base)
	if errors.Is(e, os.ErrNotExist) && selector == "" {
		return out, nil
	}
	if e != nil || real != base {
		return out, errTarget
	}
	if selector != "" {
		if !fs.ValidPath(selector) || strings.Contains(selector, "\\") || !strings.HasSuffix(selector, ".xml") {
			return out, errTarget
		}
		f := filepath.Join(base, filepath.FromSlash(selector))
		real, e := filepath.EvalSymlinks(f)
		if e != nil || real != f {
			return out, errTarget
		}
		st, e := os.Lstat(f)
		if e != nil || !st.Mode().IsRegular() {
			return out, errTarget
		}
		out.Items = append(out.Items, selector)
		return out, nil
	}
	e = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(d.Name(), ".xml") {
			return nil
		}
		rel, e := filepath.Rel(base, p)
		if e != nil {
			return e
		}
		out.Items = append(out.Items, filepath.ToSlash(rel))
		return nil
	})
	return out, e
}
