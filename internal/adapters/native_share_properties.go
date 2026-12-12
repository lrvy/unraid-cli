package adapters

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

type ShareProperties struct {
	Files       int64     `json:"files"`
	Directories int64     `json:"directories"`
	Bytes       int64     `json:"bytes"`
	ModifiedAt  time.Time `json:"modified_at"`
	Locations   []string  `json:"locations"`
}

func validSelection(paths []string) bool {
	if len(paths) == 0 || len(paths) > 64 {
		return false
	}
	for i, p := range paths {
		if p != "." && !fileRelative(p) {
			return false
		}
		for _, prior := range paths[:i] {
			if prior == "." || p == "." || p == prior || strings.HasPrefix(p, prior+"/") || strings.HasPrefix(prior, p+"/") {
				return false
			}
		}
	}
	return true
}

func (n NativeShares) FileProperties(ctx context.Context, id string, paths []string) (ShareProperties, error) {
	var out ShareProperties
	if !safe(id) || !validSelection(paths) {
		return out, errTarget
	}
	for _, rel := range paths {
		root, err := openShareDirectory(filepath.Join(n.mountPath(), "user"), id, path.Dir(rel), n)
		if err != nil {
			return ShareProperties{}, err
		}
		err = collectShareStats(ctx, root, path.Base(rel), &out, true)
		root.Close()
		if err != nil {
			return ShareProperties{}, err
		}
	}
	rows, err := n.table("disks")
	if err != nil {
		return ShareProperties{}, err
	}
	out.Locations = []string{}
	disks := make(map[string]string, len(rows))
	for name, row := range rows {
		disks[name] = row["type"] + ":" + row["fsStatus"]
	}
	for disk := range shareStores(disks) {
		d, err := os.OpenRoot(filepath.Join(n.mountPath(), disk))
		if err != nil {
			return ShareProperties{}, err
		}
		has, err := selectionOnDisk(d, id, paths)
		d.Close()
		if err != nil {
			return ShareProperties{}, err
		}
		if has {
			out.Locations = append(out.Locations, disk)
		}
	}
	slices.Sort(out.Locations)
	return out, nil
}

func selectionOnDisk(d *os.Root, id string, paths []string) (bool, error) {
	st, err := d.Lstat(id)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !st.IsDir() {
		return false, errTarget
	}
	root, err := d.OpenRoot(id)
	if err != nil {
		return false, err
	}
	defer root.Close()
	now, err := root.Stat(".")
	if err != nil || !os.SameFile(st, now) {
		return false, errTarget
	}
	for _, rel := range paths {
		_, err = root.Lstat(rel)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

func collectShareStats(ctx context.Context, root *os.Root, name string, out *ShareProperties, selected bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	st, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if selected && st.ModTime().After(out.ModifiedAt) {
		out.ModifiedAt = st.ModTime().UTC()
	}
	if !st.IsDir() {
		if st.Mode().IsRegular() {
			parent, err := root.Open(".")
			if err != nil {
				return err
			}
			defer parent.Close()
			f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			if err != nil {
				return err
			}
			defer f.Close()
			actual, err := f.Stat()
			if err != nil || !os.SameFile(st, actual) {
				return errTarget
			}
			if err = sameShareFileMount(parent, f); err != nil {
				return err
			}
		}
		out.Files++
		if st.Size() < 0 || st.Size() > math.MaxInt64-out.Bytes {
			return errTarget
		}
		out.Bytes += st.Size()
		return nil
	}
	sub, err := root.OpenRoot(name)
	if err != nil {
		return err
	}
	defer sub.Close()
	now, err := sub.Stat(".")
	if err != nil || !os.SameFile(st, now) {
		return errTarget
	}
	if err = sameShareMount(root, sub); err != nil {
		return err
	}
	out.Directories++
	f, err := sub.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		batch, readErr := f.ReadDir(128)
		for _, ent := range batch {
			if !fileRelative(ent.Name()) {
				continue
			}
			if err = collectShareStats(ctx, sub, ent.Name(), out, false); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

func (f FakeShares) FileProperties(ctx context.Context, id string, paths []string) (ShareProperties, error) {
	defer f.locked("shares.files.properties.get")()
	if !safe(id) || !validSelection(paths) {
		return ShareProperties{}, errTarget
	}
	out := ShareProperties{ModifiedAt: f.Clock, Locations: []string{"disk1"}}
	var visit func(string) error
	visit = func(rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entries, ok := f.Directories[id+"/"+rel]; ok {
			out.Directories++
			for _, ent := range entries {
				if !fileRelative(ent) || ent != path.Base(ent) {
					return errTarget
				}
				if err := visit(path.Join(rel, ent)); err != nil {
					return err
				}
			}
			return nil
		}
		entry, ok := f.fileAt(simulatedEndpoint{id, rel})
		if !ok {
			return errTarget
		}
		out.Files++
		out.Bytes += int64(len(entry.Data))
		return nil
	}
	for _, rel := range paths {
		if err := visit(rel); err != nil {
			return ShareProperties{}, err
		}
	}
	return out, nil
}
