package adapters

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const queuedMkdirLeaf = "new-directory"

// The worker gets only this private mount and a constant basename. Destination
// names, including any parent path, never enter its recursive chown command.
type mkdirBoundStage struct {
	n                                                 NativeShares
	share, relative, version, worker, anchor, mountID string
	row                                               []byte
	stage                                             *os.Root
	shareRoot                                         *os.Root
	target                                            fileEndpoint
	runtime                                           queuedMkdirRuntime
}

type queuedMkdirRuntime struct {
	spool, anchors  string
	owner, uid, gid int
	worker          func() (string, error)
	mount           func(*os.File, string) (string, error)
	unmount         func(string, string) error
}

func nativeQueuedMkdir() queuedMkdirRuntime {
	return queuedMkdirRuntime{spool: "/var/tmp", anchors: "/mnt/.unraid-cli-mkdir", owner: 0, uid: 99, gid: 100,
		worker: queuedMkdirWorker, mount: mountQueuedMkdir, unmount: unmountQueuedMkdir}
}

func queuedMkdirProtected(st fs.FileInfo, owner int) bool {
	return st != nil && st.IsDir() && sharePermissionSnapshot(st).UID == owner && st.Mode().Perm()&0022 == 0
}

// Pin only verified single-pool exclusive shares. An aggregate shfs view does
// not prove the protections on alternate physical paths. All directories controlling an ancestor name
// must exclude writes by share clients. This prevents moving the target parent
// out of the selected share between checking its name and renameat2.
func (r queuedMkdirRuntime) endpoints(n NativeShares, share, relative string) (*os.Root, fileEndpoint, error) {
	if !safe(share) || !fileRelative(relative) {
		return nil, fileEndpoint{}, errTarget
	}
	mnt, err := os.Lstat(n.mountPath())
	if err != nil || !queuedMkdirProtected(mnt, r.owner) {
		return nil, fileEndpoint{}, errTarget
	}
	user, err := openShareVolume(filepath.Join(n.mountPath(), "user"))
	if err != nil {
		return nil, fileEndpoint{}, err
	}
	defer user.Close()
	st, err := user.Stat(".")
	if err != nil || !queuedMkdirProtected(st, r.owner) {
		return nil, fileEndpoint{}, errTarget
	}
	named, err := user.Lstat(share)
	if err != nil || named.Mode()&os.ModeSymlink == 0 {
		return nil, fileEndpoint{}, errTarget
	}
	root, err := n.exclusiveShareRoot(user, share, named)
	if err != nil {
		return nil, fileEndpoint{}, err
	}
	// exclusiveShareRoot's returned root name is the exact pinned pool path.
	// Require the pool root itself to protect this physical share name.
	pool, poolErr := os.Lstat(filepath.Dir(root.Name()))
	shareInfo, shareErr := root.Stat(".")
	if poolErr != nil || shareErr != nil || !queuedMkdirProtected(pool, r.owner) || !queuedMkdirProtected(shareInfo, r.owner) {
		root.Close()
		return nil, fileEndpoint{}, errTarget
	}
	parent, err := root.OpenRoot(".")
	if err != nil {
		root.Close()
		return nil, fileEndpoint{}, err
	}
	for _, name := range strings.Split(path.Dir(relative), "/") {
		if name == "." {
			break
		}
		st, err = parent.Stat(".")
		if err != nil || !queuedMkdirProtected(st, r.owner) {
			err = errTarget
			break
		}
		st, err = parent.Lstat(name)
		if err != nil {
			break
		}
		var next *os.Root
		next, err = pinNamedDirectory(parent, name, st)
		if err != nil {
			break
		}
		err = sameShareMount(parent, next)
		parent.Close()
		parent = next
		if err != nil {
			break
		}
	}
	if err != nil {
		parent.Close()
		root.Close()
		return nil, fileEndpoint{}, err
	}
	st, err = parent.Stat(".")
	if err != nil || !queuedMkdirProtected(st, r.owner) {
		parent.Close()
		root.Close()
		return nil, fileEndpoint{}, errTarget
	}
	return root, fileEndpoint{parent, path.Base(relative)}, nil
}

func queuedMkdirIdentity(root *os.Root) (string, error) {
	fd, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer fd.Close()
	return searchRootIdentity(fd)
}

func queuedMkdirFingerprint(share, relative, worker string, root *os.Root, p fileEndpoint) (string, error) {
	id, err := queuedMkdirIdentity(root)
	if err != nil {
		return "", err
	}
	pid, err := queuedMkdirIdentity(p.dir)
	if err != nil {
		return "", err
	}
	absent, err := p.absentVersion()
	if err != nil {
		return "", err
	}
	return storageDigest([]string{share, relative, id, pid, absent, worker}), nil
}

func queuedMkdirVersion(n NativeShares, share, relative string) (string, error) {
	return nativeQueuedMkdir().version(n, share, relative)
}

func (r queuedMkdirRuntime) version(n NativeShares, share, relative string) (string, error) {
	root, p, err := r.endpoints(n, share, relative)
	if err != nil {
		return "", err
	}
	defer root.Close()
	defer p.dir.Close()
	if err = (shareSearchSpool{dir: r.spool}).idle(); err != nil {
		return "", err
	}
	worker, err := r.worker()
	if err != nil || worker == "" {
		return "", errTarget
	}
	return queuedMkdirFingerprint(share, relative, worker, root, p)
}

func (t *mkdirBoundStage) Row() []byte { return bytes.Clone(t.row) }

func (t *mkdirBoundStage) verifyBinding() error {
	root, p, err := t.runtime.endpoints(t.n, t.share, t.relative)
	if err != nil {
		return err
	}
	defer root.Close()
	defer p.dir.Close()
	v, err := queuedMkdirFingerprint(t.share, t.relative, t.worker, root, p)
	if err != nil || v != t.version {
		return errTarget
	}
	st, err := p.dir.Lstat(filepath.Base(t.stage.Name()))
	held, e := t.stage.Stat(".")
	if err != nil || e != nil || !os.SameFile(st, held) || held.Mode() != os.ModeDir|0700 || sharePermissionSnapshot(held).UID != t.runtime.owner {
		return errTarget
	}
	return nil
}

func (t *mkdirBoundStage) resultFD() (*os.File, fs.FileInfo, error) {
	entries, err := fs.ReadDir(t.stage.FS(), ".")
	if err != nil || len(entries) != 1 || entries[0].Name() != queuedMkdirLeaf {
		return nil, nil, errTarget
	}
	fd, st, err := (fileEndpoint{t.stage, queuedMkdirLeaf}).open(true)
	if err != nil {
		return nil, nil, err
	}
	s := sharePermissionSnapshot(st)
	if st.Mode() != os.ModeDir|0777 || s.UID != t.runtime.uid || s.GID != t.runtime.gid {
		fd.Close()
		return nil, nil, errTarget
	}
	names, err := fd.Readdirnames(1)
	if !errors.Is(err, io.EOF) || len(names) != 0 {
		fd.Close()
		return nil, nil, errTarget
	}
	return fd, st, nil
}
