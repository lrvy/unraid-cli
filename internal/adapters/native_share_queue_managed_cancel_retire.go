package adapters

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

// mkdirCancelFallback serializes the three-step swap used when the filesystem
// does not support RENAME_EXCHANGE (fuse.shfs).
var mkdirCancelFallback sync.Mutex

// Both names are under one held, private anchors directory. Linux EXCHANGE and
// Darwin SWAP allow a regular file and a directory to exchange atomically.
func mkdirCancelExchange(base *os.Root, a, b string) error {
	dir, err := base.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	left, err := syscall.BytePtrFromString(a)
	if err != nil {
		return err
	}
	right, err := syscall.BytePtrFromString(b)
	if err != nil {
		return err
	}
	var trap uintptr
	switch {
	case runtime.GOOS == "linux" && runtime.GOARCH == "amd64":
		trap = 316
	case runtime.GOOS == "darwin":
		trap = 488
	default:
		return syscall.ENOTSUP
	}
	const exchange = 2
	_, _, errno := syscall.Syscall6(trap, dir.Fd(), uintptr(unsafe.Pointer(left)), dir.Fd(), uintptr(unsafe.Pointer(right)), exchange, 0)
	runtime.KeepAlive(dir)
	if errno == 0 {
		return nil
	}
	if errno != syscall.EINVAL && errno != syscall.EOPNOTSUPP {
		return errno
	}
	// fuse.shfs (Unraid /mnt/user) rejects RENAME_EXCHANGE with EINVAL and has
	// no atomic swap primitive. Fall back to a three-step swap through a
	// private temporary name inside the same held anchors directory; the
	// caller re-verifies the marker object after this returns. Serialize so
	// two concurrent retirements cannot interleave the temp name.
	mkdirCancelFallback.Lock()
	defer mkdirCancelFallback.Unlock()
	tmp := a + ".cli-swap"
	_ = base.Remove(tmp)
	if err := base.Rename(b, tmp); err != nil {
		return err
	}
	if err := base.Rename(a, b); err != nil {
		_ = base.Rename(tmp, b)
		return err
	}
	if err := base.Rename(tmp, a); err != nil {
		_ = base.Rename(b, a)
		_ = base.Rename(tmp, b)
		return err
	}
	return nil
}

// The stock job row contains ID but never Nonce. A root-private regular file
// at <anchors>/<ID> makes a late mkdir -p <ID>/work/new-directory fail even
// after the share stage and original anchor directory have been removed.
func (d *durableQueuedMkdir) cancelMarkerBytes() []byte {
	m := d.j.rec
	return []byte("unraid-cli queued mkdir cancellation\n" + m.Run + "\n" + m.ID + "\n" + m.Nonce + "\n")
}

func (d *durableQueuedMkdir) cancelMarker(base *os.Root, name string) (mkdirObject, error) {
	fd, st, err := (fileEndpoint{base, name}).open(false)
	if err != nil {
		return mkdirObject{}, err
	}
	defer fd.Close()
	want := d.cancelMarkerBytes()
	if st.Mode() != 0600 || st.Sys().(*syscall.Stat_t).Nlink != 1 || sharePermissionSnapshot(st).UID != d.r.owner || st.Size() != int64(len(want)) {
		return mkdirObject{}, errTarget
	}
	data, err := io.ReadAll(io.LimitReader(fd, int64(len(want))+1))
	if err != nil || !bytes.Equal(data, want) {
		return mkdirObject{}, errTarget
	}
	return mkdirFileObject(fd)
}

func (d *durableQueuedMkdir) prepareCancelMarker(base *os.Root, name string) error {
	j := d.j
	if j.rec.Tombstone == (mkdirObject{}) {
		fd, err := base.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			if err = fd.Chmod(0600); err == nil {
				_, err = fd.Write(d.cancelMarkerBytes())
			}
			if err == nil {
				err = fd.Sync()
			}
			closeErr := fd.Close()
			if err != nil || closeErr != nil {
				return errors.Join(err, closeErr)
			}
		} else if !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	obj, err := d.cancelMarker(base, name)
	if err != nil {
		return err
	}
	if j.rec.Tombstone != (mkdirObject{}) {
		if obj != j.rec.Tombstone {
			return errTarget
		}
		return nil
	}
	// A crash before registration may leave an already complete private file.
	// Sync its contents and directory before binding its identity in the journal.
	fd, _, err := (fileEndpoint{base, name}).open(false)
	if err != nil {
		return err
	}
	defer fd.Close()
	current, err := mkdirFileObject(fd)
	if err != nil || current != obj {
		return errTarget
	}
	if err = fd.Sync(); err != nil {
		return err
	}
	if err = mkdirSyncDir(base); err != nil {
		return err
	}
	j.rec.Tombstone = obj
	return j.save()
}

func (d *durableQueuedMkdir) installCancelBarrier(ctx context.Context, base *os.Root) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m := &d.j.rec
	parked := ".retire-" + m.ID
	st, err := base.Lstat(m.ID)
	if err != nil {
		return err
	}
	exchanged := false
	if st.IsDir() {
		original, err := d.markedChild(base, m.ID, m.AnchorJob, false)
		if err != nil {
			return err
		}
		defer original.Close()
		if err = ctx.Err(); err != nil {
			return err
		}
		// Ordinary unmount first. An outstanding worker cwd/fd on the clone
		// must return EBUSY; detached lookup then authenticates the hidden
		// placeholder. A late writer here can reach only that placeholder.
		visible, err := original.OpenFile("work", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
		if err != nil {
			return err
		}
		obj, objErr := mkdirFileObject(visible)
		ok, markErr := d.j.has(visible, m.Nonce)
		closeErr := visible.Close()
		if objErr != nil || markErr != nil || closeErr != nil || !ok || (obj != m.Clone && obj != m.AnchorWork) {
			return errTarget
		}
		if err = d.prepareCancelMarker(base, parked); err != nil {
			return err
		}
		if err = d.detach(); err != nil {
			return err
		}
		work, err := d.markedChild(original, "work", m.AnchorWork, false)
		if err != nil {
			return err
		}
		work.Close()
		obj, err = d.cancelMarker(base, parked)
		if err != nil || obj != m.Tombstone {
			return errTarget
		}
		held, err := original.Stat(".")
		if err != nil {
			return err
		}
		named, err := base.Lstat(m.ID)
		if err != nil || !os.SameFile(held, named) {
			return errTarget
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = mkdirCancelExchange(base, m.ID, parked); err != nil {
			return err
		}
		exchanged = true
	}
	obj, err := d.cancelMarker(base, m.ID)
	if err != nil || obj != m.Tombstone || obj == (mkdirObject{}) {
		return errTarget
	}
	job, err := d.markedChild(base, parked, m.AnchorJob, !exchanged)
	if err != nil {
		return err
	}
	if job != nil {
		job.Close()
	}
	return mkdirSyncDir(base)
}

func (d *durableQueuedMkdir) cancelReapStage(p fileEndpoint) error {
	m := d.j.rec
	name := ".unraid-cli-" + m.ID
	stage, err := d.markedChild(p.dir, name, m.Stage, true)
	if err != nil {
		return err
	}
	if stage != nil {
		defer stage.Close()
		if err = mkdirCleanContents(stage, queuedMkdirLeaf); err != nil {
			return err
		}
		if _, err = stage.Lstat(queuedMkdirLeaf); err == nil {
			fd, st, err := d.leafAt(fileEndpoint{stage, queuedMkdirLeaf})
			if err != nil {
				return err
			}
			defer fd.Close()
			names, err := fd.Readdirnames(1)
			if !errors.Is(err, io.EOF) || len(names) != 0 {
				return errTarget
			}
			// Retain the verified inode through rmdir. The private parent
			// controls this name; rmdir independently requires emptiness.
			current, err := stage.Lstat(queuedMkdirLeaf)
			if err != nil || !os.SameFile(current, st) {
				return errTarget
			}
			if err = stage.Remove(queuedMkdirLeaf); err != nil {
				return err
			}
			if err = mkdirSyncDir(stage); err != nil {
				return err
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return mkdirRemoveHeld(p.dir, name, stage)
}

func (d *durableQueuedMkdir) retireManagedCancel(ctx context.Context) error {
	if err := d.cancelGrant(ctx); err != nil {
		return err
	}
	m := &d.j.rec
	if m.Phase != "retiring_cancel" || d.r.owner != os.Geteuid() || !mkdirUUID.MatchString(m.ID) || !mkdirUUID.MatchString(m.Nonce) ||
		m.Stage.Ino == 0 || m.AnchorJob.Ino == 0 || m.AnchorWork.Ino == 0 || m.SpoolJob.Ino == 0 || m.Clone.Ino != m.Stage.Ino || m.Clone.Dev != m.Stage.Dev || m.Clone.Mount == m.Stage.Mount ||
		m.MountID != storageDigest([]uint64{m.Clone.Mount, m.Clone.Dev, m.Clone.Ino}) {
		return errTarget
	}
	w, err := d.r.worker()
	if err != nil || w != m.Worker {
		return errTarget
	}
	if err = d.publicQueueClear(ctx); err != nil {
		return err
	}
	p, err := d.bound()
	if err != nil {
		return err
	}
	defer p.dir.Close()
	parent := filepath.Dir(d.r.anchors)
	info, err := os.Lstat(parent)
	if err != nil || !queuedMkdirProtected(info, d.r.owner) {
		return errTarget
	}
	base, err := mkdirEarlyBucket(parent, filepath.Base(d.r.anchors))
	if err != nil || base == nil {
		return errTarget
	}
	defer base.Close()
	named, err := base.Lstat(m.ID)
	if err != nil {
		return err
	}
	if named.IsDir() {
		// Before the exchange no private resource may already be absent.
		// Only a verified public tombstone admits partial retirement on replay.
		stage, err := d.stage(p)
		if err != nil {
			return err
		}
		stage.Close()
		spoolJob, err := d.spoolJob(false)
		if err != nil {
			return err
		}
		spoolJob.Close()
	}
	if err = d.installCancelBarrier(ctx, base); err != nil {
		return err
	}
	if err = d.publicQueueClear(ctx); err != nil {
		return err
	}
	if err = d.cancelReapStage(p); err != nil {
		return err
	}
	parked := ".retire-" + m.ID
	job, err := d.markedChild(base, parked, m.AnchorJob, true)
	if err != nil {
		return err
	}
	if job != nil {
		defer job.Close()
		if err = mkdirCleanContents(job, "work"); err != nil {
			return err
		}
		work, err := d.markedChild(job, "work", m.AnchorWork, true)
		if err != nil {
			return err
		}
		if work != nil {
			defer work.Close()
		}
		if err = mkdirCleanContents(work); err != nil {
			return err
		}
		if err = mkdirRemoveHeld(job, "work", work); err != nil {
			return err
		}
	}
	if err = mkdirRemoveHeld(base, parked, job); err != nil {
		return err
	}
	claims, err := mkdirEarlyBucket(d.r.spool, ".unraid-cli-mkdir-claims")
	if err != nil || claims == nil {
		return errTarget
	}
	defer claims.Close()
	spoolJob, err := d.markedChild(claims, m.ID, m.SpoolJob, true)
	if err != nil {
		return err
	}
	if spoolJob != nil {
		defer spoolJob.Close()
	}
	if err = mkdirCleanContents(spoolJob); err != nil {
		return err
	}
	if err = mkdirRemoveHeld(claims, m.ID, spoolJob); err != nil {
		return err
	}
	return d.publicQueueClear(ctx)
}
