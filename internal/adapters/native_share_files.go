package adapters

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

const shareArtifactLimit = 16 << 20

// ShareFileChange names both endpoints independently. Empty DestinationShare
// denotes a path in the source share.
type ShareFileChange struct {
	Share, Path, DestinationShare, Destination, Mode string
	UID, GID                                         *int
	Move, Recursive                                  bool
	Data                                             []byte
	newOwner                                         func(*os.File) error
}

func (r ShareFileChange) destinationShare() string {
	if r.DestinationShare == "" {
		return r.Share
	}
	return r.DestinationShare
}

func (r ShareFileChange) keys(action string) []string {
	keys := []string{"share:" + r.Share}
	if action == "shares.file.copy" && r.destinationShare() != r.Share {
		keys = append(keys, "share:"+r.destinationShare())
		slices.Sort(keys)
	}
	return keys
}

func fileRelative(name string) bool { return catalog.ValidShareFilePath(name) }

// Each endpoint pins its share and then its parent directory. All later
// operations take one base name relative to that parent, including rename.
type fileEndpoint struct {
	dir  *os.Root
	name string
}

func shareFileEndpoint(parent, share, relative string, native ...NativeShares) (fileEndpoint, error) {
	if !fileRelative(relative) {
		return fileEndpoint{}, errTarget
	}
	dir, err := openShareDirectory(parent, share, path.Dir(relative), native...)
	return fileEndpoint{dir, path.Base(relative)}, err
}

func listShareDirectory(parent, share, relative string, native ...NativeShares) (List[string], error) {
	out := List[string]{Items: []string{}}
	dir, err := openShareDirectory(parent, share, relative, native...)
	if err != nil {
		return out, err
	}
	defer dir.Close()
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return out, err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ".unraid-cli-") {
			out.Items = append(out.Items, entry.Name())
		}
	}
	return out, nil
}

// User shares are served by the mounted /mnt/user filesystem. When the
// array is stopped, a residual directory on the root filesystem is not a
// writable user share. Injected fixture roots use their local filesystem.
func openShareVolume(parent string) (*os.Root, error) {
	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	if parent != "/mnt/user" {
		return root, nil
	}
	outer, err := os.OpenRoot("/mnt")
	if err != nil {
		root.Close()
		return nil, err
	}
	defer outer.Close()
	named, err := outer.Lstat("user")
	observed, statErr := root.Stat(".")
	if err != nil || statErr != nil || !named.IsDir() || !os.SameFile(named, observed) {
		root.Close()
		return nil, errTarget
	}
	if err = sameShareMount(outer, root); !errors.Is(err, errShareMountBoundary) {
		root.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("user share filesystem is not mounted")
	}
	return root, nil
}

func openShareDirectory(parent, share, relative string, native ...NativeShares) (*os.Root, error) {
	if !safe(share) || (relative != "." && !fileRelative(relative)) {
		return nil, errTarget
	}
	base, err := openShareVolume(parent)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	root, err := openSelectedShare(parent, base, share, native)
	if err != nil {
		return nil, err
	}
	defer func() { root.Close() }()
	for _, component := range strings.Split(relative, "/") {
		if component == "." {
			continue
		}
		info, e := root.Lstat(component)
		if e != nil || !info.IsDir() {
			return nil, errTarget
		}
		next, e := root.OpenRoot(component)
		if e != nil {
			return nil, e
		}
		now, e := next.Stat(".")
		if e != nil || !os.SameFile(now, info) {
			next.Close()
			return nil, errTarget
		}
		if err = sameShareMount(root, next); err != nil {
			next.Close()
			return nil, err
		}
		root.Close()
		root = next
	}
	return root.OpenRoot(".")
}

func (p fileEndpoint) info() (fs.FileInfo, error) {
	st, err := p.dir.Lstat(p.name)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return st, nil
	}
	if !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, errTarget
	}
	return st, nil
}

func (p fileEndpoint) open(directory bool) (*os.File, fs.FileInfo, error) {
	st, err := p.info()
	if err != nil {
		return nil, nil, err
	}
	if st.IsDir() && !directory {
		return nil, nil, errTarget
	}
	f, err := p.dir.OpenFile(p.name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	now, err := f.Stat()
	if err != nil || !os.SameFile(st, now) {
		f.Close()
		return nil, nil, errTarget
	}
	parent, err := p.dir.Open(".")
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	defer parent.Close()
	if err = sameShareFileMount(parent, f); err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, now, nil
}

func fileGeneration(st fs.FileInfo) string {
	n := st.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d:%d:%d:%s", n.Dev, n.Ino, n.Nlink, st.Mode(), n.Uid, n.Gid, st.Size(), st.ModTime().UnixNano(), shareFileCTime(n))
}

func (p fileEndpoint) absentVersion() (string, error) {
	parent, err := p.dir.Stat(".")
	if err != nil {
		return "", err
	}
	if _, err = p.dir.Lstat(p.name); !errors.Is(err, fs.ErrNotExist) {
		return "", errTarget
	}
	return storageDigest([]any{sharePermissionSnapshot(parent), p.name, "absent"}), nil
}

func (p fileEndpoint) generation(allowMissing bool) (string, error) {
	parent, err := p.dir.Stat(".")
	if err != nil {
		return "", err
	}
	// Sibling file changes should not invalidate this endpoint.
	s := parent.Sys().(*syscall.Stat_t)
	binding := fmt.Sprintf("%d:%d/%s/", s.Dev, s.Ino, p.name)
	st, err := p.info()
	if allowMissing && errors.Is(err, os.ErrNotExist) {
		return binding + "absent", nil
	}
	if err != nil {
		return "", err
	}
	return binding + fileGeneration(st), nil
}

func (n NativeShares) ReadFile(ctx context.Context, id, relative string) (Diagnostic, error) {
	return readShareFile(ctx, filepath.Join(n.mountPath(), "user"), id, relative, n)
}

func readShareFile(ctx context.Context, parent, id, relative string, native ...NativeShares) (Diagnostic, error) {
	p, err := shareFileEndpoint(parent, id, relative, native...)
	if err != nil {
		return Diagnostic{}, err
	}
	defer p.dir.Close()
	f, st, err := p.open(false)
	if err != nil {
		return Diagnostic{}, err
	}
	defer f.Close()
	if st.Size() > shareArtifactLimit {
		return Diagnostic{}, errors.New("share file exceeds artifact limit")
	}
	data, err := io.ReadAll(io.LimitReader(f, shareArtifactLimit+1))
	if err != nil {
		return Diagnostic{}, err
	}
	now, err := p.info()
	if err != nil || len(data) > shareArtifactLimit || int64(len(data)) != st.Size() || fileGeneration(now) != fileGeneration(st) {
		return Diagnostic{}, errTarget
	}
	return Diagnostic{Filename: p.name, Bytes: data}, ctx.Err()
}

func (n NativeShares) FileVersion(ctx context.Context, key, action string, r ShareFileChange) (string, error) {
	return shareFileVersion(ctx, filepath.Join(n.mountPath(), "user"), key, action, r, n)
}

func shareFileVersion(ctx context.Context, parent, key, action string, r ShareFileChange, native ...NativeShares) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !slices.Contains(r.keys(action), key) {
		return "", errTarget
	}
	var versions []string
	if key == "share:"+r.Share {
		p, err := shareFileEndpoint(parent, r.Share, r.Path, native...)
		if err != nil {
			return "", err
		}
		defer p.dir.Close()
		if action == "shares.file.write" {
			if len(r.Data) > shareArtifactLimit {
				return "", errTarget
			}
			if err = freeShareSpace(p.dir, int64(len(r.Data))); err != nil {
				return "", err
			}
			if existing, e := p.info(); e == nil && !existing.Mode().IsRegular() {
				return "", errTarget
			} else if e != nil && !errors.Is(e, fs.ErrNotExist) {
				return "", e
			}
		}
		if (action == "shares.file.copy" || action == "shares.file.rename") && r.destinationShare() == r.Share && (r.Destination == r.Path || strings.HasPrefix(r.Destination, r.Path+"/")) {
			return "", errTarget
		}
		gen, err := p.generation(action == "shares.file.write")
		if err != nil {
			return "", err
		}
		if action == "shares.file.delete" || action == "shares.file.copy" || action == "shares.file.rename" || (action == "shares.file.permissions.update" && r.Recursive) {
			if current, e := p.info(); e != nil {
				return "", e
			} else if current.IsDir() {
				tree, err := shareTreeVersion(ctx, p)
				gen += ":" + tree
				if err != nil {
					return "", err
				}
			}
		}
		versions = append(versions, gen)
	}
	if (action == "shares.file.rename" || action == "shares.file.copy") && key == "share:"+r.destinationShare() {
		p, err := shareFileEndpoint(parent, r.destinationShare(), r.Destination, native...)
		if err != nil {
			return "", err
		}
		defer p.dir.Close()
		gen, err := p.absentVersion()
		if err != nil {
			return "", err
		}
		versions = append(versions, gen)
	}
	return hash(strings.Join(versions, "\n")), nil
}

// Control.php uploads are owned by nobody:users on Unraid. An injected
// test mount uses the local process identity so no host account is affected.
func nativeUploadOwner(f *os.File) error {
	u, err := user.Lookup("nobody")
	if err != nil {
		return err
	}
	g, err := user.LookupGroup("users")
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(g.Gid)
	if err != nil {
		return err
	}
	return f.Chown(uid, gid)
}

func (n NativeShares) ChangeFile(ctx context.Context, action string, r ShareFileChange) (Reference, error) {
	if n.mountDir == "" && action == "shares.file.write" {
		r.newOwner = nativeUploadOwner
	}
	return changeShareFile(ctx, filepath.Join(n.mountPath(), "user"), action, r, n)
}

func changeShareFile(ctx context.Context, parent, action string, r ShareFileChange, native ...NativeShares) (Reference, error) {
	if err := authorize(ctx, action, r.keys(action)...); err != nil {
		return Reference{}, err
	}
	if err := ctx.Err(); err != nil {
		return Reference{}, err
	}
	p, err := shareFileEndpoint(parent, r.Share, r.Path, native...)
	if err != nil {
		return Reference{}, err
	}
	defer p.dir.Close()
	switch action {
	case "shares.file.write":
		if len(r.Data) > shareArtifactLimit {
			return Reference{}, errTarget
		}
		return p.write(ctx, r.Data, r.newOwner)
	case "shares.file.delete":
		if err = deleteShareTree(ctx, p); err != nil {
			return Reference{}, err
		}
		if _, err = p.dir.Lstat(p.name); !errors.Is(err, fs.ErrNotExist) {
			return Reference{}, errTarget
		}
		return Reference{Ref: hash("absent:" + r.Path), Values: map[string]string{"state": "absent"}}, nil
	case "shares.file.permissions.update":
		return p.permissions(ctx, r)
	case "shares.file.copy", "shares.file.rename":
		if action == "shares.file.rename" && r.destinationShare() != r.Share {
			return Reference{}, errTarget
		}
		dest, err := shareFileEndpoint(parent, r.destinationShare(), r.Destination, native...)
		if err != nil {
			return Reference{}, err
		}
		defer dest.dir.Close()
		if action == "shares.file.rename" || r.Move {
			ref, e := moveShareFile(p, dest)
			if e == nil || action != "shares.file.copy" || !errors.Is(e, syscall.EXDEV) {
				return ref, e
			}
			return transferShareEntry(ctx, p, dest, true)
		}
		return transferShareEntry(ctx, p, dest, false)
	default:
		return Reference{}, errTarget
	}
}

type shareFileReader struct {
	ctx context.Context
	io.Reader
}

func (r shareFileReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func verifyShareFile(ctx context.Context, p fileEndpoint, digest string, size int64) (Reference, error) {
	f, prior, err := p.open(false)
	if err != nil {
		return Reference{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, shareFileReader{ctx, io.LimitReader(f, size+1)})
	if err != nil {
		return Reference{}, err
	}
	now, err := p.info()
	if err != nil || n != size || fileGeneration(prior) != fileGeneration(now) || fmt.Sprintf("%x", h.Sum(nil)) != digest {
		return Reference{}, errTarget
	}
	return Reference{Ref: digest, Values: map[string]string{"sha256": digest, "size": strconv.FormatInt(n, 10)}}, nil
}

func freeShareSpace(dir *os.Root, size int64) error {
	f, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	var stat syscall.Statfs_t
	if err = syscall.Fstatfs(int(f.Fd()), &stat); err != nil {
		return err
	}
	blocks := uint64(stat.Bavail)
	blocksize := uint64(stat.Bsize)
	if size < 0 || blocksize == 0 || uint64(size)/blocksize > blocks || (uint64(size)/blocksize == blocks && uint64(size)%blocksize != 0) {
		return syscall.ENOSPC
	}
	return nil
}

func (p fileEndpoint) write(ctx context.Context, data []byte, owner func(*os.File) error) (Reference, error) {
	src, _, err := p.open(false)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Reference{}, err
	}
	if src != nil {
		defer src.Close()
	}
	return publishShareFile(ctx, p, bytes.NewReader(data), int64(len(data)), src, src != nil, owner)
}

func copyShareFile(ctx context.Context, source, dest fileEndpoint) (Reference, error) {
	src, st, err := source.open(false)
	if err != nil {
		return Reference{}, err
	}
	defer src.Close()
	ref, err := publishShareFile(ctx, dest, src, st.Size(), src, false, nil)
	if err != nil {
		return Reference{}, err
	}
	now, err := source.info()
	if err != nil || fileGeneration(now) != fileGeneration(st) {
		return Reference{}, errTarget
	}
	return ref, nil
}

// Stage bytes under a private directory on the destination filesystem.
// Publication requires one native rename. Error paths after publication may
// be ambiguous and are never marked ErrNotApplied.
func publishShareFile(ctx context.Context, p fileEndpoint, r io.Reader, size int64, original *os.File, replace bool, owner func(*os.File) error) (Reference, error) {
	if err := freeShareSpace(p.dir, size); err != nil {
		return Reference{}, err
	}
	var originalInfo fs.FileInfo
	if original != nil {
		var err error
		originalInfo, err = original.Stat()
		if err != nil {
			return Reference{}, err
		}
		if originalInfo.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
			return Reference{}, errTarget
		}
	}
	tmp, closeStage, err := newShareStage(p.dir)
	if err != nil {
		return Reference{}, err
	}
	defer closeStage()
	const staged = "data"
	out, err := tmp.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return Reference{}, err
	}
	defer out.Close()
	defer tmp.Remove(staged)
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), shareFileReader{ctx, io.LimitReader(r, size+1)})
	if err != nil {
		return Reference{}, err
	}
	if n != size {
		return Reference{}, errTarget
	}
	if original != nil {
		st := originalInfo.Sys().(*syscall.Stat_t)
		if err = out.Chown(int(st.Uid), int(st.Gid)); err != nil {
			return Reference{}, err
		}
		if err = out.Chmod(originalInfo.Mode().Perm()); err != nil {
			return Reference{}, err
		}
		if err = shareFileAttrs(original, out); err != nil {
			return Reference{}, err
		}
		now, err := original.Stat()
		if err != nil || fileGeneration(now) != fileGeneration(originalInfo) {
			return Reference{}, errTarget
		}
	} else {
		if owner != nil {
			if err = owner(out); err != nil {
				return Reference{}, err
			}
		}
		if err = out.Chmod(0666); err != nil {
			return Reference{}, err
		}
	}
	if err = out.Sync(); err != nil {
		return Reference{}, err
	}
	if replace {
		now, err := p.info()
		if err != nil || fileGeneration(now) != fileGeneration(originalInfo) {
			return Reference{}, errTarget
		}
	}
	if err = renameShareFile(fileEndpoint{tmp, staged}, p, !replace); err != nil {
		return Reference{}, err
	}
	return verifyShareFile(ctx, p, fmt.Sprintf("%x", h.Sum(nil)), n)
}

func moveShareFile(src, dst fileEndpoint) (Reference, error) {
	before, err := src.info()
	if err != nil {
		return Reference{}, err
	}
	if err = renameShareFile(src, dst, true); err != nil {
		return Reference{}, err
	}
	after, err := dst.info()
	if err != nil || !os.SameFile(before, after) {
		return Reference{}, errTarget
	}
	if _, err = src.dir.Lstat(src.name); !errors.Is(err, fs.ErrNotExist) {
		return Reference{}, errTarget
	}
	return Reference{Ref: hash(fileGeneration(after)), Values: map[string]string{"state": "moved", "size": strconv.FormatInt(after.Size(), 10)}}, nil
}
