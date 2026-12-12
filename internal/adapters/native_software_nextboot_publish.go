package adapters

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// Hash a complete native queue in deterministic path order. During the first
// pass, also copy its entries to a private directory on the same filesystem.
// Refuse unsupported entry types or multiple links before publication.
func nextbootTree(src, dst string) (string, error) {
	st, err := os.Lstat(src)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !st.IsDir() {
		return "", errTarget
	}
	root, err := os.OpenRoot(src)
	if err != nil {
		return "", err
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(st, opened) {
		return "", errTarget
	}
	h := sha256.New()
	type directory struct {
		rel  string
		path string
		st   os.FileInfo
	}
	var directories []directory
	err = fs.WalkDir(root.FS(), ".", func(rel string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := entry.Info()
		if err != nil {
			return err
		}
		owner := st.Sys().(*syscall.Stat_t)
		// A directory's mtime follows the filesystem's rename semantics and
		// moves on any child add or remove; the entries themselves are hashed,
		// so only regular files carry their own modification time.
		if st.IsDir() {
			fmt.Fprintf(h, "%q dir %d %d %d\n", rel, st.Mode(), owner.Uid, owner.Gid)
		} else {
			fmt.Fprintf(h, "%q %d %d %d %d\n", rel, st.Mode(), owner.Uid, owner.Gid, st.ModTime().UnixNano())
		}
		q := filepath.Join(dst, rel)
		if st.IsDir() {
			dir, e := root.Open(rel)
			if e != nil {
				return e
			}
			attr, e := nextbootAttrDigest(dir)
			dir.Close()
			if e != nil {
				return e
			}
			fmt.Fprintf(h, "attrs %s\n", attr)
			if dst != "" {
				if err = os.Mkdir(q, 0700); err != nil {
					return err
				}
				directories = append(directories, directory{rel, q, st})
			}
			return nil
		}
		if !st.Mode().IsRegular() || owner.Nlink != 1 {
			return errTarget
		}
		f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		actual, err := f.Stat()
		if err != nil || !os.SameFile(st, actual) {
			return errTarget
		}
		attr, err := nextbootAttrDigest(f)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "attrs %s\n", attr)
		digest := sha256.New()
		var sink io.Writer = digest
		var out *os.File
		if dst != "" {
			out, err = os.OpenFile(q, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			defer out.Close()
			sink = io.MultiWriter(digest, out)
		}
		size, err := io.Copy(sink, f)
		if err != nil || size != st.Size() {
			return errTarget
		}
		fmt.Fprintf(h, "%d %x\n", size, digest.Sum(nil))
		if out != nil {
			if err = out.Sync(); err != nil {
				return err
			}
			if err = nextbootCopyMetadata(q, st); err != nil {
				return err
			}
			return shareFileAttrs(f, out)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	for i := len(directories) - 1; i >= 0; i-- {
		d := directories[i]
		if err = nextbootCopyMetadata(d.path, d.st); err != nil {
			return "", err
		}
		from, e := root.Open(d.rel)
		if e != nil {
			return "", e
		}
		to, e := os.Open(d.path)
		if e == nil {
			e = shareFileAttrs(from, to)
			to.Close()
		}
		from.Close()
		if e != nil {
			return "", e
		}
	}
	current, err := os.Lstat(src)
	if err != nil || !os.SameFile(st, current) {
		return "", errTarget
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func nextbootCopyMetadata(path string, want os.FileInfo) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	from, to := want.Sys().(*syscall.Stat_t), st.Sys().(*syscall.Stat_t)
	if from.Uid != to.Uid || from.Gid != to.Gid {
		if err = os.Chown(path, int(from.Uid), int(from.Gid)); err != nil {
			return err
		}
	}
	if st.Mode() != want.Mode() {
		if err = os.Chmod(path, want.Mode()); err != nil {
			return err
		}
	}
	return os.Chtimes(path, want.ModTime(), want.ModTime())
}

// rc.local consumes dependency directories even if their PLG is absent.
// Build their entire queue generation on flash and publish it in one rename.
// A filesystem lacking atomic exchange can still accept its first queue.
func publishNextbootGeneration(stage, out, queue string, v nextbootInput, exchange func(string, string) error) (retain bool, err error) {
	candidate := filepath.Join(stage, "nextboot-generation")
	before, err := nextbootTree(queue, candidate)
	if err != nil {
		return false, ErrNotApplied
	}
	if before != "" {
		copied, e := nextbootTree(candidate, "")
		if e != nil || copied != before {
			return false, ErrNotApplied
		}
	}
	if before == "" {
		if err = os.Mkdir(candidate, 0755); err != nil {
			return false, ErrNotApplied
		}
	}
	// These are private ordinary files. Only the selected plugin's manifest
	// and its declared, digest-checked dependencies may replace copied files.
	filename := v.item.ID + ".plg"
	_, prior, err := nextbootManifest(filepath.Join(candidate, filename), v.item.ID)
	if err != nil && !errors.Is(err, os.ErrNotExist) || !bytes.Equal(prior, v.queued) {
		return false, ErrNotApplied
	}
	for rel, want := range v.queuedPayload {
		got, e := nextbootFileDigest(filepath.Join(candidate, rel))
		if e != nil && !errors.Is(e, os.ErrNotExist) || got != want {
			return false, ErrNotApplied
		}
	}
	for _, rel := range append(slices.Sorted(maps.Keys(v.payload)), filename) {
		name := filepath.Join(candidate, rel)
		if err = os.MkdirAll(filepath.Dir(name), 0755); err != nil {
			return false, ErrNotApplied
		}
		if err = os.Rename(filepath.Join(out, rel), name); err != nil {
			return false, ErrNotApplied
		}
	}
	expect, err := nextbootTree(candidate, "")
	if err != nil {
		return false, ErrNotApplied
	}
	seen, err := nextbootTree(queue, "")
	if err != nil || before != seen {
		return false, ErrNotApplied
	}
	if err = syncNextbootTree(candidate); err != nil {
		return false, ErrNotApplied
	}
	if before == "" {
		source, err := os.OpenRoot(stage)
		if err != nil {
			return false, ErrNotApplied
		}
		defer source.Close()
		dest, err := os.OpenRoot(filepath.Dir(queue))
		if err != nil {
			return false, ErrNotApplied
		}
		defer dest.Close()
		if err = renameShareFile(fileEndpoint{source, filepath.Base(candidate)}, fileEndpoint{dest, filepath.Base(queue)}, true); err != nil {
			return false, ErrNotApplied
		}
	} else {
		if err = exchange(candidate, queue); err != nil {
			return false, ErrNotApplied
		}
		previous, e := nextbootTree(candidate, "")
		if e != nil || previous != before {
			// A stock writer need not take our lock. Restore its generation if
			// our published one is intact, and retain both trees on uncertainty.
			if now, e := nextbootTree(queue, ""); e == nil && now == expect {
				_ = exchange(candidate, queue)
			}
			return true, errTarget
		}
	}
	if got, e := nextbootTree(queue, ""); e != nil || got != expect {
		return before != "", errTarget
	}
	for _, p := range []string{stage, filepath.Dir(queue)} {
		if err = syncNextbootPath(p); err != nil {
			return before != "", err
		}
	}
	return false, nil
}

func syncNextbootPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func syncNextbootTree(root string) error {
	var dirs []string
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		return syncNextbootPath(path)
	}); err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := syncNextbootPath(dirs[i]); err != nil {
			return err
		}
	}
	return nil
}
