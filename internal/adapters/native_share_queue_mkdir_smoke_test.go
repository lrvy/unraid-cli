package adapters

import (
	"bytes"
	"context"
	"errors"
	"github.com/lrvy/unraid-cli/internal/disk"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// This single-process harness exists for the stock Control.php integration
// fixture. Production dispatch uses the persistent transaction exclusively.
type queuedMkdir struct {
	*mkdirBoundStage
	closeStage          func()
	observed            bool
	jobInfo, anchorInfo fs.FileInfo
}

func prepareQueuedMkdir(ctx context.Context, n NativeShares, share, relative, expected string) (*queuedMkdir, error) {
	return nativeQueuedMkdir().prepare(ctx, n, share, relative, expected)
}

func (r queuedMkdirRuntime) prepare(ctx context.Context, n NativeShares, share, relative, expected string) (*queuedMkdir, error) {
	if err := authorize(ctx, startSearch, "host", "share:"+share); err != nil {
		return nil, ErrNotApplied
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if os.Geteuid() != r.owner {
		return nil, errTarget
	}
	if err := (shareSearchSpool{dir: r.spool}).idle(); err != nil {
		return nil, err
	}
	worker, err := r.worker()
	if err != nil || worker == "" {
		return nil, errTarget
	}
	root, p, err := r.endpoints(n, share, relative)
	if err != nil {
		return nil, err
	}
	tx := &queuedMkdir{mkdirBoundStage: &mkdirBoundStage{n: n, share: share, relative: relative, version: expected, worker: worker, runtime: r, shareRoot: root, target: p}}
	ok := false
	defer func() {
		if !ok {
			tx.close()
		}
	}()
	v, err := queuedMkdirFingerprint(share, relative, worker, root, p)
	if err != nil || expected != v {
		return nil, errTarget
	}

	// Make the stage under a protected share directory, never under a writable
	// parent where mkdir followed by open could pin someone else's inode.
	tx.stage, tx.closeStage, err = newShareStage(p.dir)
	if err != nil {
		return nil, err
	}
	st, err := tx.stage.Stat(".")
	if err != nil || st.Mode() != os.ModeDir|0700 || sharePermissionSnapshot(st).UID != r.owner {
		return nil, errTarget
	}
	items, err := fs.ReadDir(tx.stage.FS(), ".")
	if err != nil || len(items) != 0 {
		return nil, errTarget
	}
	anchorParent, err := os.Lstat(filepath.Dir(r.anchors))
	if err != nil || !queuedMkdirProtected(anchorParent, r.owner) {
		return nil, errTarget
	}
	if err = os.Mkdir(r.anchors, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	if err = trustedSearchDir(r.anchors); err != nil {
		return nil, err
	}
	job := filepath.Join(r.anchors, disk.ID())
	if err = os.Mkdir(job, 0700); err != nil {
		return nil, err
	}
	tx.jobInfo, err = os.Lstat(job)
	if err != nil {
		return nil, err
	}
	tx.anchor = filepath.Join(job, "work")
	if err = os.Mkdir(tx.anchor, 0700); err != nil {
		return nil, err
	}
	tx.anchorInfo, err = os.Lstat(tx.anchor)
	if err != nil {
		return nil, err
	}
	fd, err := tx.stage.Open(".")
	if err != nil {
		return nil, err
	}
	defer fd.Close()
	tx.mountID, err = r.mount(fd, tx.anchor)
	if err != nil {
		return nil, err
	}
	tx.row = mkdirCanonicalRow(tx.anchor)
	ok = true
	return tx, nil
}

// Bind the receipt to the exact row while published. A missed observation
// leaves the transaction unproven, even if a directory subsequently appears.
func (t *queuedMkdir) ObserveActive(ctx context.Context) error {
	if err := authorize(ctx, startSearch, "host", "share:"+t.share); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	worker, err := t.runtime.worker()
	if err != nil || worker != t.worker || t.stage == nil {
		return errTarget
	}
	row, err := searchSafeRead(filepath.Join(t.runtime.spool, "file.manager.active"), queueReadLimit)
	// Control.php starts stock jobs with FILE_IGNORE_NEW_LINES. Our own
	// queue publisher may retain the single LF delimiter in the active file.
	if err != nil || (!bytes.Equal(row, t.row) && !bytes.Equal(row, bytes.TrimSuffix(t.row, []byte{'\n'}))) {
		return errTarget
	}
	t.observed = true
	return nil
}

// Finish only after the same worker relinquished the active row and ordinary
// umount can revoke its writable view. The fd retained across unmount refers
// to the original share mount. Any unproven result stays private.
func (t *queuedMkdir) Finish(ctx context.Context) (Reference, error) {
	if err := authorize(ctx, startSearch, "host", "share:"+t.share); err != nil {
		return Reference{}, err
	}
	if err := ctx.Err(); err != nil {
		return Reference{}, err
	}
	if !t.observed || t.stage == nil {
		return Reference{}, errTarget
	}
	w, err := t.runtime.worker()
	if err != nil || w != t.worker {
		return Reference{}, errTarget
	}
	if err = (shareSearchSpool{dir: t.runtime.spool}).idle(); err != nil {
		return Reference{}, err
	}
	if err = t.verifyBinding(); err != nil {
		return Reference{}, err
	}
	fd, st, err := t.resultFD()
	if err != nil {
		return Reference{}, err
	}
	defer fd.Close()
	if t.mountID != "" {
		if err = t.runtime.unmount(t.anchor, t.mountID); err != nil {
			return Reference{}, err
		}
		t.mountID = ""
	}
	nowMountpoint, err := os.Lstat(t.anchor)
	if err != nil || !os.SameFile(nowMountpoint, t.anchorInfo) {
		return Reference{}, errTarget
	}
	// Re-open after unmount to prove the last writable view is gone and that
	// ownership, contents and the source name still match the held inode.
	fresh, observed, err := t.resultFD()
	if err != nil {
		return Reference{}, err
	}
	defer fresh.Close()
	if !os.SameFile(st, observed) {
		return Reference{}, errTarget
	}
	if err = t.verifyBinding(); err != nil {
		return Reference{}, err
	}
	if err = ctx.Err(); err != nil {
		return Reference{}, err
	}
	if err = renameShareFile(fileEndpoint{t.stage, queuedMkdirLeaf}, t.target, true); err != nil {
		return Reference{}, err
	}
	// Once the rename succeeds the caller must not replay the operation.
	defer t.close()
	now, err := t.target.info()
	if err != nil || !os.SameFile(now, st) || now.Mode() != observed.Mode() || sharePermissionSnapshot(now) != sharePermissionSnapshot(observed) {
		return Reference{}, errTarget
	}
	values := sharePermissionSnapshot(now).values()
	values["state"] = "created"
	return Reference{Ref: hash(fileGeneration(now)), Values: values}, nil
}

// Close descriptors and remove only empty owned directories. A still-mounted
// or nonempty job is deliberately preserved for explicit reconciliation.
func (t *queuedMkdir) close() {
	if t.anchor != "" && t.mountID == "" {
		if st, e := os.Lstat(t.anchor); e == nil && t.anchorInfo != nil && os.SameFile(st, t.anchorInfo) {
			_ = syscall.Rmdir(t.anchor)
		}
		dir := filepath.Dir(t.anchor)
		if st, e := os.Lstat(dir); e == nil && t.jobInfo != nil && os.SameFile(st, t.jobInfo) {
			_ = syscall.Rmdir(dir)
		}
	}
	if t.closeStage != nil {
		if t.mountID != "" {
			_ = t.stage.Close()
		} else {
			t.closeStage()
		}
		t.closeStage = nil
	}
	if t.target.dir != nil {
		t.target.dir.Close()
		t.target.dir = nil
	}
	if t.shareRoot != nil {
		t.shareRoot.Close()
		t.shareRoot = nil
	}
	t.stage = nil
}
