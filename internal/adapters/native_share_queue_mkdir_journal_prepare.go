package adapters

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// The shared anchors directory outlives its jobs. The only reusable name is
// this protected base. Every per-job mkdir must have created a new directory.
func mkdirOpenAnchorBase(r queuedMkdirRuntime) (*os.Root, error) {
	if !filepath.IsAbs(r.anchors) || filepath.Clean(r.anchors) != r.anchors || r.anchors == "/" {
		return nil, errTarget
	}
	parentPath := filepath.Dir(r.anchors)
	named, err := os.Lstat(parentPath)
	if err != nil || !queuedMkdirProtected(named, r.owner) {
		return nil, errTarget
	}
	parent, err := os.OpenRoot(parentPath)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	st, err := parent.Stat(".")
	if err != nil || !os.SameFile(st, named) {
		return nil, errTarget
	}
	name := filepath.Base(r.anchors)
	base, err := mkdirBucket(parent, name, true)
	if err != nil {
		return nil, err
	}
	if err = mkdirSyncDir(parent); err != nil {
		base.Close()
		return nil, err
	}
	return base, nil
}

// The persisted preparing intent fixes all three names before any mkdir. A
// crash between mkdir and recording the marked inode leaves a quarantinable
// name, never an object that recovery can adopt by scanning the filesystem.
func (j *mkdirIntentJournal) createMarkedDirectory(parent *os.Root, name string, identity *mkdirObject) (*os.Root, fs.FileInfo, error) {
	dir, err := mkdirPrivateChild(parent, name, true)
	if err != nil {
		return nil, nil, err
	}
	keep := false
	defer func() {
		if !keep {
			dir.Close()
		}
	}()
	fd, err := dir.Open(".")
	if err != nil {
		return nil, nil, err
	}
	defer fd.Close()
	st, err := fd.Stat()
	if err != nil {
		return nil, nil, err
	}
	if items, err := fd.Readdirnames(1); !errors.Is(err, io.EOF) || len(items) != 0 {
		return nil, nil, errTarget
	}
	obj, err := mkdirFileObject(fd)
	if err != nil {
		return nil, nil, err
	}
	if err = j.mark(fd, j.rec.Nonce); err != nil {
		return nil, nil, err
	}
	*identity = obj
	if err = j.save(); err != nil {
		return nil, nil, err
	}
	keep = true
	return dir, st, nil
}

func (j *mkdirIntentJournal) checkMkdirWorker(ctx context.Context, r queuedMkdirRuntime) error {
	if err := j.checkPreparation(ctx); err != nil {
		return err
	}
	worker, err := r.worker()
	if err != nil || worker == "" || worker != j.rec.Worker {
		return errTarget
	}
	return (shareSearchSpool{dir: r.spool}).idle()
}

// Re-open the visible clone after mount returns. An ordinary directory or a
// clone of a different source cannot supply this pair of identities.
func mkdirPreparedClone(source *os.File, anchor, mountID string) (mkdirObject, error) {
	clone, err := os.OpenFile(anchor, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return mkdirObject{}, err
	}
	defer clone.Close()
	src, err := source.Stat()
	if err != nil {
		return mkdirObject{}, err
	}
	dst, err := clone.Stat()
	if err != nil || !os.SameFile(src, dst) {
		return mkdirObject{}, errTarget
	}
	sourceID, err := searchRootIdentity(source)
	if err != nil {
		return mkdirObject{}, err
	}
	visibleID, err := searchRootIdentity(clone)
	if err != nil || visibleID == sourceID || visibleID != mountID {
		return mkdirObject{}, errTarget
	}
	return mkdirFileObject(clone)
}

// Prepare may run once while the caller holds the journal's exclusive lock.
// Failure closes descriptors only. Even an apparently empty directory may be
// the sole surviving evidence after a crash or a failed mount.
func (j *mkdirIntentJournal) Prepare(ctx context.Context, n NativeShares, r queuedMkdirRuntime) (_ *mkdirBoundStage, retErr error) {
	if err := j.checkPreparation(ctx); err != nil {
		return nil, ErrNotApplied
	}
	if j.rec.Phase != "planned" || os.Geteuid() != r.owner {
		return nil, errTarget
	}
	j.rec.Phase = "preparing"
	if err := j.save(); err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			j.rec.Phase = "quarantined"
			retErr = errors.Join(retErr, j.save())
		}
	}()
	if err := j.checkMkdirWorker(ctx, r); err != nil {
		return nil, err
	}
	root, p, err := r.endpoints(n, j.rec.Share, j.rec.Relative)
	if err != nil {
		return nil, err
	}
	tx := &mkdirBoundStage{
		n: n, share: j.rec.Share, relative: j.rec.Relative, version: j.rec.Version,
		worker: j.rec.Worker, runtime: r, shareRoot: root, target: p,
		anchor: filepath.Join(r.anchors, j.rec.ID, "work"),
	}
	defer func() {
		if retErr != nil {
			if tx.stage != nil {
				tx.stage.Close()
			}
			root.Close()
			p.dir.Close()
		}
	}()
	rootID, err := mkdirRootObject(root)
	if err != nil || rootID != j.rec.Root {
		return nil, errTarget
	}
	parentID, err := mkdirRootObject(p.dir)
	if err != nil || parentID != j.rec.Parent {
		return nil, errTarget
	}
	version, err := queuedMkdirFingerprint(tx.share, tx.relative, tx.worker, root, p)
	if err != nil || version != tx.version {
		return nil, errTarget
	}
	row := mkdirCanonicalRow(tx.anchor)
	if len(row) == 0 || mkdirRowHash(row) != j.rec.RowHash {
		return nil, errTarget
	}

	stageName := ".unraid-cli-" + j.rec.ID
	tx.stage, _, err = j.createMarkedDirectory(p.dir, stageName, &j.rec.Stage)
	if err != nil {
		return nil, err
	}
	stage := tx.stage
	base, err := mkdirOpenAnchorBase(r)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	var job *os.Root
	job, _, err = j.createMarkedDirectory(base, j.rec.ID, &j.rec.AnchorJob)
	if err != nil {
		return nil, err
	}
	defer job.Close()
	var work *os.Root
	work, _, err = j.createMarkedDirectory(job, "work", &j.rec.AnchorWork)
	if err != nil {
		return nil, err
	}
	defer work.Close()
	source, err := stage.Open(".")
	if err != nil {
		return nil, err
	}
	defer source.Close()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	tx.mountID, err = r.mount(source, tx.anchor)
	if err != nil {
		return nil, err
	}
	clone, err := mkdirPreparedClone(source, tx.anchor, tx.mountID)
	if err != nil {
		return nil, err
	}
	j.rec.MountID, j.rec.Clone = tx.mountID, clone
	if err = j.save(); err != nil {
		return nil, err
	}
	if err = j.checkMkdirWorker(ctx, r); err != nil {
		return nil, err
	}
	if err = tx.verifyBinding(); err != nil {
		return nil, err
	}
	j.rec.Phase = "staged"
	if err = j.save(); err != nil {
		return nil, err
	}
	tx.row = row
	return tx, nil
}
