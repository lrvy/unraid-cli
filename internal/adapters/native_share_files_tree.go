package adapters

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strconv"
	"syscall"
)

var errShareMountBoundary = errors.New("crossed a share filesystem mount")

func sameShareMount(parent, child *os.Root) error {
	p, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer p.Close()
	c, err := child.Open(".")
	if err != nil {
		return err
	}
	defer c.Close()
	return sameShareFileMount(p, c)
}

func sameShareFileMount(p, c *os.File) error {
	pid, err := shareMountID(p)
	if err != nil {
		return err
	}
	cid, err := shareMountID(c)
	if err != nil {
		return err
	}
	if pid != cid {
		return errShareMountBoundary
	}
	return nil
}

type shareVisitor func(string, fileEndpoint, *os.File, fs.FileInfo) error

// Traverse a pinned tree in name order. Reject symbolic links, hard-linked
// regular files, special files, and nested mounts throughout the traversal.
func visitShareTree(ctx context.Context, top fileEndpoint, before, after shareVisitor) error {
	f, err := top.dir.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	mount, err := shareMountID(f)
	if err != nil {
		return err
	}
	var visit func(string, fileEndpoint) error
	visit = func(relative string, p fileEndpoint) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		f, st, err := p.open(true)
		if err != nil {
			return err
		}
		defer f.Close()
		m, err := shareMountID(f)
		if err != nil {
			return err
		}
		if m != mount {
			return errTarget
		}
		if before != nil {
			if err = before(relative, p, f, st); err != nil {
				return err
			}
		}
		if st.IsDir() {
			dir, err := p.dir.OpenRoot(p.name)
			if err != nil {
				return err
			}
			defer dir.Close()
			now, err := dir.Stat(".")
			if err != nil || !os.SameFile(st, now) {
				return errTarget
			}
			children, err := fs.ReadDir(dir.FS(), ".")
			if err != nil {
				return err
			}
			for _, entry := range children {
				if !fileRelative(entry.Name()) {
					return errTarget
				}
				if err = visit(path.Join(relative, entry.Name()), fileEndpoint{dir, entry.Name()}); err != nil {
					return err
				}
			}
		}
		now, err := p.info()
		if err != nil || !os.SameFile(st, now) {
			return errTarget
		}
		if after != nil {
			return after(relative, p, f, now)
		}
		return nil
	}
	return visit(".", top)
}

func shareTreeVersion(ctx context.Context, p fileEndpoint) (string, error) {
	h := sha256.New()
	err := visitShareTree(ctx, p, func(name string, _ fileEndpoint, _ *os.File, st fs.FileInfo) error {
		fmt.Fprintf(h, "%q=%s\n", name, fileGeneration(st))
		return nil
	}, nil)
	return fmt.Sprintf("%x", h.Sum(nil)), err
}

func deleteShareTree(ctx context.Context, p fileEndpoint) error {
	// Validate all descendants before making the first removal.
	if _, err := shareTreeVersion(ctx, p); err != nil {
		return err
	}
	return visitShareTree(ctx, p, nil, func(_ string, entry fileEndpoint, _ *os.File, _ fs.FileInfo) error {
		return entry.dir.Remove(entry.name)
	})
}

func transferShareEntry(ctx context.Context, src, dst fileEndpoint, move bool) (Reference, error) {
	st, err := src.info()
	if err != nil {
		return Reference{}, err
	}
	var version string
	if move {
		version, err = shareTreeVersion(ctx, src)
		if err != nil {
			return Reference{}, err
		}
	}
	var ref Reference
	if st.IsDir() {
		ref, err = copyShareDirectory(ctx, src, dst)
	} else {
		ref, err = copyShareFile(ctx, src, dst)
	}
	if err != nil || !move {
		return ref, err
	}
	current, err := shareTreeVersion(ctx, src)
	if err != nil || current != version {
		return Reference{}, errTarget
	}
	if err = deleteShareTree(ctx, src); err != nil {
		return Reference{}, err
	}
	if _, err = src.dir.Lstat(src.name); !errors.Is(err, fs.ErrNotExist) {
		return Reference{}, errTarget
	}
	ref.Values["state"] = "moved"
	return ref, nil
}

func shareTreeContents(ctx context.Context, top fileEndpoint) (string, int64, error) {
	h := sha256.New()
	var size int64
	err := visitShareTree(ctx, top, func(name string, _ fileEndpoint, f *os.File, st fs.FileInfo) error {
		s := st.Sys().(*syscall.Stat_t)
		fmt.Fprintf(h, "%q/%d/%d/%d/", name, st.Mode(), s.Uid, s.Gid)
		if !st.IsDir() {
			content := sha256.New()
			n, err := io.Copy(content, shareFileReader{ctx, io.LimitReader(f, st.Size()+1)})
			if err != nil {
				return err
			}
			if n != st.Size() {
				return errTarget
			}
			fmt.Fprintf(h, "%x", content.Sum(nil))
			size += n
		}
		h.Write([]byte{'\n'})
		return nil
	}, nil)
	return fmt.Sprintf("%x", h.Sum(nil)), size, err
}

func copyShareDirectory(ctx context.Context, src, dst fileEndpoint) (Reference, error) {
	if _, err := dst.dir.Lstat(dst.name); !errors.Is(err, fs.ErrNotExist) {
		return Reference{}, errTarget
	}
	parent, err := dst.dir.Stat(".")
	if err != nil {
		return Reference{}, err
	}
	var total int64
	err = visitShareTree(ctx, src, func(_ string, _ fileEndpoint, _ *os.File, st fs.FileInfo) error {
		if os.SameFile(parent, st) {
			return errors.New("destination lies within source tree")
		}
		if st.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
			return errTarget
		}
		if !st.IsDir() {
			total += st.Size()
			if total < 0 {
				return errTarget
			}
		}
		return nil
	}, nil)
	if err != nil {
		return Reference{}, err
	}
	if err = freeShareSpace(dst.dir, total); err != nil {
		return Reference{}, err
	}
	version, err := shareTreeVersion(ctx, src)
	if err != nil {
		return Reference{}, err
	}
	stage, closeStage, err := newShareStage(dst.dir)
	if err != nil {
		return Reference{}, err
	}
	defer closeStage()
	defer stage.RemoveAll("data")
	staged := fileEndpoint{stage, "data"}
	err = visitShareTree(ctx, src, func(rel string, _ fileEndpoint, f *os.File, st fs.FileInfo) error {
		name := path.Join("data", rel)
		if st.IsDir() {
			return stage.Mkdir(name, 0700)
		}
		out, e := stage.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		defer out.Close()
		n, e := io.Copy(out, shareFileReader{ctx, io.LimitReader(f, st.Size()+1)})
		if e != nil {
			return e
		}
		if n != st.Size() {
			return errTarget
		}
		return out.Sync()
	}, func(rel string, _ fileEndpoint, f *os.File, st fs.FileInfo) error {
		out, e := stage.Open(path.Join("data", rel))
		if e != nil {
			return e
		}
		defer out.Close()
		info := st.Sys().(*syscall.Stat_t)
		if e = out.Chown(int(info.Uid), int(info.Gid)); e != nil {
			return e
		}
		if e = out.Chmod(st.Mode().Perm()); e != nil {
			return e
		}
		return shareFileAttrs(f, out)
	})
	if err != nil {
		return Reference{}, err
	}
	expected, size, err := shareTreeContents(ctx, src)
	if err != nil {
		return Reference{}, err
	}
	if current, e := shareTreeVersion(ctx, src); e != nil || current != version {
		return Reference{}, errTarget
	}
	digest, stagedSize, err := shareTreeContents(ctx, staged)
	if err != nil || digest != expected || stagedSize != size {
		return Reference{}, errTarget
	}
	if err = renameShareFile(staged, dst, true); err != nil {
		return Reference{}, err
	}
	actual, actualSize, err := shareTreeContents(ctx, dst)
	if err != nil || actual != expected || actualSize != size {
		return Reference{}, errTarget
	}
	return Reference{Ref: actual, Values: map[string]string{"tree_sha256": actual, "size": strconv.FormatInt(size, 10)}}, nil
}
