package adapters

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Only the queue coordinator moves prepared to active, atomically under its
// native queue lease. This is never a stock-runnable queued command.
func (d *durableQueuedMkdir) spoolJob(create bool) (*os.Root, error) {
	spool, err := os.OpenRoot(d.r.spool)
	if err != nil {
		return nil, err
	}
	defer spool.Close()
	base, err := mkdirBucket(spool, ".unraid-cli-mkdir-claims", create)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	job, err := mkdirPrivateChild(base, d.j.rec.ID, create)
	if err != nil {
		return nil, err
	}
	obj, err := mkdirRootObject(job)
	if err != nil || (!create && obj != d.j.rec.SpoolJob) {
		job.Close()
		return nil, errTarget
	}
	fd, err := job.Open(".")
	if err != nil {
		job.Close()
		return nil, err
	}
	defer fd.Close()
	if create {
		if err = d.j.mark(fd, d.j.rec.Nonce); err != nil {
			job.Close()
			return nil, err
		}
		d.j.rec.SpoolJob = obj
		if err = d.j.save(); err != nil {
			job.Close()
			return nil, err
		}
	} else if ok, e := d.j.has(fd, d.j.rec.Nonce); e != nil || !ok {
		job.Close()
		return nil, errTarget
	}
	return job, nil
}
func (d *durableQueuedMkdir) Arm(ctx context.Context) (string, error) {
	j := d.j
	if err := j.check(ctx); err != nil {
		return "", err
	}
	if j.rec.Phase != "staged" || d.tx == nil {
		return "", errTarget
	}
	worker, err := d.r.worker()
	if err != nil || worker != j.rec.Worker {
		return "", errTarget
	}
	if err = (shareSearchSpool{dir: d.r.spool}).idle(); err != nil {
		return "", err
	}
	mounted, e := d.anchorState()
	if e != nil || mounted != "attached" {
		return "", errTarget
	}
	if err = d.tx.verifyBinding(); err != nil {
		return "", err
	}
	entries, err := fs.ReadDir(d.tx.stage.FS(), ".")
	if err != nil || len(entries) != 0 {
		return "", errTarget
	}
	row := d.tx.Row()
	if mkdirRowHash(row) != j.rec.RowHash {
		return "", errTarget
	}
	j.rec.Phase = "arming"
	if err = j.save(); err != nil {
		return "", err
	}
	job, err := d.spoolJob(true)
	if err != nil {
		return "", err
	}
	defer job.Close()
	f, err := job.OpenFile("prepared", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			f.Close()
		}
	}()
	if _, err = f.Write(row); err != nil {
		return "", err
	}
	if err = f.Sync(); err != nil {
		return "", err
	}
	if err = mkdirSyncDir(job); err != nil {
		return "", err
	}
	j.rec.Prepared, err = mkdirFileObject(f)
	if err != nil {
		return "", err
	}
	if err = d.checkPrepared(f); err != nil {
		return "", err
	}
	j.rec.Phase = "armed"
	if err = j.save(); err != nil {
		return "", err
	}
	d.pending = f
	keep = true
	return filepath.Join(job.Name(), "prepared"), nil
}

// BindOriginalQueue records the public queue before the coordinator claims
// its name. A rename changes ctime; after restart its original generation
// alone cannot authenticate the inode under the private queue-claim name.
func (d *durableQueuedMkdir) BindOriginalQueue(file *os.File) error {
	j := d.j
	if file == nil || j == nil || j.lock == nil || j.failed || j.rec.Phase != "armed" || d.pending == nil {
		return errTarget
	}
	boot, err := j.boot()
	if err != nil || boot != j.rec.Boot {
		return errTarget
	}
	s := shareSearchSpool{dir: d.r.spool}
	if err = s.idle(); err != nil {
		return err
	}
	job, err := d.spoolJob(false)
	if err != nil {
		return err
	}
	defer job.Close()
	if _, err = job.Lstat("queue-claim"); !errors.Is(err, fs.ErrNotExist) {
		return errTarget
	}
	present, err := d.hasPrepared(job, "prepared")
	if err != nil || !present || d.checkPrepared(d.pending) != nil {
		return errTarget
	}
	q, raw, err := queueSnapshot(file, filepath.Join(s.dir, queueFileName))
	if err != nil {
		return err
	}
	request := ShareQueueDispatch{Generation: j.rec.Generation, Job: j.rec.Job, Operation: "mkdir", Share: j.rec.Share, Path: j.rec.Relative}
	if !s.mkdirHead(d.n, q, raw, request) {
		return errTarget
	}
	obj, err := mkdirFileObject(file)
	if err != nil || obj.Mount != j.rec.SpoolJob.Mount || obj.Ino == 0 {
		return errTarget
	}
	if j.rec.QueueObject != (mkdirObject{}) {
		if j.rec.QueueObject != obj {
			return errTarget
		}
		return nil
	}
	j.rec.QueueObject = obj
	return j.save()
}

func (d *durableQueuedMkdir) checkPrepared(f *os.File) error {
	obj, err := mkdirFileObject(f)
	if err != nil || obj != d.j.rec.Prepared {
		return errTarget
	}
	st, err := f.Stat()
	if err != nil || st.Mode() != 0600 || sharePermissionSnapshot(st).UID != d.r.owner {
		return errTarget
	}
	want := mkdirCanonicalRow(filepath.Join(d.r.anchors, d.j.rec.ID, "work"))
	b, err := io.ReadAll(io.NewSectionReader(f, 0, int64(len(want)+1)))
	if err != nil || !bytes.Equal(b, want) || mkdirRowHash(b) != d.j.rec.RowHash {
		return errTarget
	}
	return nil
}
func (d *durableQueuedMkdir) hasPrepared(job *os.Root, name string) (bool, error) {
	f, err := job.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		return false, errTarget
	}
	if err = d.checkPrepared(f); err != nil {
		return false, err
	}
	return true, nil
}
func (d *durableQueuedMkdir) activePrepared() (bool, error) {
	f, err := os.OpenFile(filepath.Join(d.r.spool, "file.manager.active"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		return false, errTarget
	}
	if err = d.checkPrepared(f); err != nil {
		return false, err
	}
	return true, nil
}
func (d *durableQueuedMkdir) ObservePublished(ctx context.Context) error {
	j := d.j
	if err := j.check(ctx); err != nil {
		return err
	}
	if j.rec.Phase != "armed" {
		return errTarget
	}
	job, err := d.spoolJob(false)
	if err != nil {
		return err
	}
	defer job.Close()
	exists, err := d.hasPrepared(job, "prepared")
	if err != nil || exists {
		return errTarget
	}
	active, err := d.activePrepared()
	if err != nil {
		return err
	}
	if !active {
		// Only the original caller immediately after its successful rename
		// can use this unlinked-fd proof. An absent file after restart alone
		// never proves publication.
		if d.pending == nil || d.checkPrepared(d.pending) != nil {
			return errTarget
		}
		st, err := d.pending.Stat()
		if err != nil || st.Sys().(*syscall.Stat_t).Nlink != 0 {
			return errTarget
		}
	}
	j.rec.Phase = "published"
	return j.save()
}

// Covers a daemon crash after activation when the worker finished before it
// could observe active. Missing volatile files alone carry no such proof.
// No agent code creates the leaf, and the private stage was checked empty at
// Arm. Require the unique worker's actual, confined result on the original
// still-mounted stage, and require the typed destination to remain absent.
func (d *durableQueuedMkdir) completedBeforeReceipt() bool {
	m := d.j.rec
	if m.Phase != "armed" || (shareSearchSpool{dir: d.r.spool}).idle() != nil {
		return false
	}
	w, e := d.r.worker()
	if e != nil || w != m.Worker {
		return false
	}
	sp, e := d.spoolJob(false)
	if e != nil {
		return false
	}
	defer sp.Close()
	for _, name := range []string{"prepared", "revoked"} {
		there, e := d.hasPrepared(sp, name)
		if e != nil || there {
			return false
		}
	}
	state, e := d.anchorState()
	if e != nil || state != "attached" {
		return false
	}
	p, e := d.bound()
	if e != nil {
		return false
	}
	defer p.dir.Close()
	if _, e = p.absentVersion(); e != nil {
		return false
	}
	stage, e := d.stage(p)
	if e != nil {
		return false
	}
	defer stage.Close()
	result := mkdirBoundStage{stage: stage, runtime: d.r}
	f, _, e := result.resultFD()
	if e != nil {
		return false
	}
	f.Close()
	return true
}
