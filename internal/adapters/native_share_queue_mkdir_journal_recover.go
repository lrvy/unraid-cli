package adapters

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"syscall"
)

type mkdirRecoveryEvidence struct {
	QueueObject                      mkdirObject
	Phase                            string
	Retired                          bool
	State, Generation, Job, Prepared string
	Reference                        Reference
}

func (d *durableQueuedMkdir) bound() (fileEndpoint, error) {
	m := d.j.rec
	root, p, err := d.r.endpoints(d.n, m.Share, m.Relative)
	if err != nil {
		return fileEndpoint{}, err
	}
	defer root.Close()
	rootID, err := mkdirRootObject(root)
	if err != nil || rootID != m.Root {
		p.dir.Close()
		return fileEndpoint{}, errTarget
	}
	parent, err := mkdirRootObject(p.dir)
	if err != nil || parent != m.Parent {
		p.dir.Close()
		return fileEndpoint{}, errTarget
	}
	return p, nil
}
func (d *durableQueuedMkdir) stage(p fileEndpoint) (*os.Root, error) {
	m := d.j.rec
	stage, err := mkdirPrivateChild(p.dir, ".unraid-cli-"+m.ID, false)
	if err != nil {
		return nil, err
	}
	obj, err := mkdirRootObject(stage)
	if err != nil || obj != m.Stage {
		stage.Close()
		return nil, errTarget
	}
	fd, err := stage.Open(".")
	if err != nil {
		stage.Close()
		return nil, err
	}
	defer fd.Close()
	ok, err := d.j.has(fd, m.Nonce)
	if err != nil || !ok {
		stage.Close()
		return nil, errTarget
	}
	return stage, nil
}

// Where an unprivileged share client can replace a directory and receive the
// same inode number later, the root-only marker still distinguishes creations.
func (d *durableQueuedMkdir) leafAt(ep fileEndpoint) (*os.File, fs.FileInfo, error) {
	fd, st, err := ep.open(true)
	if err != nil {
		return nil, nil, err
	}
	obj, err := mkdirFileObject(fd)
	state := sharePermissionSnapshot(st)
	if err != nil || obj != d.j.rec.Leaf || st.Mode() != os.ModeDir|0777 || state.UID != d.r.uid || state.GID != d.r.gid {
		fd.Close()
		return nil, nil, errTarget
	}
	ok, err := d.j.has(fd, d.j.rec.Nonce)
	if err != nil || !ok {
		fd.Close()
		return nil, nil, errTarget
	}
	return fd, st, nil
}
func (d *durableQueuedMkdir) anchorState() (string, error) {
	job := filepath.Join(d.r.anchors, d.j.rec.ID)
	jf, err := os.OpenFile(job, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer jf.Close()
	jid, err := mkdirFileObject(jf)
	if err != nil || jid != d.j.rec.AnchorJob {
		return "", errTarget
	}
	ok, e := d.j.has(jf, d.j.rec.Nonce)
	if e != nil || !ok {
		return "", errTarget
	}
	fd, err := os.OpenFile(filepath.Join(job, "work"), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer fd.Close()
	id, err := mkdirFileObject(fd)
	if err != nil {
		return "", err
	}
	ok, e = d.j.has(fd, d.j.rec.Nonce)
	if e != nil || !ok {
		return "", errTarget
	}
	switch id {
	case d.j.rec.AnchorWork:
		return "detached", nil
	case d.j.rec.Clone:
		digest, err := searchRootIdentity(fd)
		if err != nil || digest != d.j.rec.MountID {
			return "", errTarget
		}
		return "attached", nil
	default:
		return "", errTarget
	}
}
func (d *durableQueuedMkdir) detach() error {
	state, err := d.anchorState()
	if err != nil {
		return err
	}
	if state == "attached" {
		if err = d.r.unmount(filepath.Join(d.r.anchors, d.j.rec.ID, "work"), d.j.rec.MountID); err != nil {
			return err
		}
	}
	state, err = d.anchorState()
	if err != nil || state != "detached" {
		return errTarget
	}
	return nil
}
func mkdirReceipt(st fs.FileInfo) Reference {
	values := sharePermissionSnapshot(st).values()
	values["state"] = "created"
	return Reference{Ref: hash(fileGeneration(st)), Values: values}
}

// Durably identify the as-yet private worker output before touching it or
// unmounting. An interrupted sealing operation can be repeated on this inode.
func (d *durableQueuedMkdir) seal(ctx context.Context) error {
	j := d.j
	if err := j.check(ctx); err != nil {
		return err
	}
	if j.rec.Phase != "published" && j.rec.Phase != "sealing" {
		return errTarget
	}
	w, err := d.r.worker()
	if err != nil || w != j.rec.Worker {
		return errTarget
	}
	if err = (shareSearchSpool{dir: d.r.spool}).idle(); err != nil {
		return err
	}
	p, err := d.bound()
	if err != nil {
		return err
	}
	defer p.dir.Close()
	if _, err = p.absentVersion(); err != nil {
		return err
	}
	stage, err := d.stage(p)
	if err != nil {
		return err
	}
	defer stage.Close()
	tx := mkdirBoundStage{stage: stage, runtime: d.r}
	fd, before, err := tx.resultFD()
	if err != nil {
		return err
	}
	defer fd.Close()
	id, err := mkdirFileObject(fd)
	if err != nil {
		return err
	}
	if j.rec.Phase == "published" {
		j.rec.Leaf = id
		j.rec.Phase = "sealing"
		if err = j.save(); err != nil {
			return err
		}
	} else if id != j.rec.Leaf {
		return errTarget
	}
	if err = j.mark(fd, j.rec.Nonce); err != nil {
		return err
	}
	if err = mkdirSyncDir(stage); err != nil {
		return err
	}
	if err = d.detach(); err != nil {
		return err
	}
	fresh, after, err := tx.resultFD()
	if err != nil {
		return err
	}
	defer fresh.Close()
	if !os.SameFile(before, after) {
		return errTarget
	}
	has, err := j.has(fresh, j.rec.Nonce)
	if err != nil || !has {
		return errTarget
	}
	j.rec.Phase = "sealed"
	return j.save()
}
func (d *durableQueuedMkdir) inspectLeaf(p fileEndpoint) (string, Reference, error) {
	j := d.j
	// A named destination must have both the recorded inode and private nonce.
	// Client data may be added to a successfully published directory later.
	if _, err := p.dir.Lstat(p.name); err == nil {
		fd, st, err := d.leafAt(p)
		if err != nil {
			return "uncertain", Reference{}, err
		}
		defer fd.Close()
		if j.rec.Phase == "sealed" {
			stage, err := d.stage(p)
			if err != nil {
				return "uncertain", Reference{}, err
			}
			defer stage.Close()
			if _, err = stage.Lstat(queuedMkdirLeaf); !errors.Is(err, fs.ErrNotExist) {
				return "uncertain", Reference{}, errTarget
			}
		}
		if j.rec.Phase == "committed" || (j.rec.Phase == "retiring" && j.rec.Outcome == "committed") {
			values := sharePermissionSnapshot(st).values()
			values["state"] = "created"
			if !jobDigest.MatchString(j.rec.Receipt.Ref) || !maps.Equal(values, j.rec.Receipt.Values) {
				return "uncertain", Reference{}, errTarget
			}
			return "committed", j.rec.Receipt, nil
		}
		return "committed", mkdirReceipt(st), nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "uncertain", Reference{}, err
	}
	if j.rec.Phase == "committed" || j.rec.Phase == "retiring" {
		return "uncertain", Reference{}, errTarget
	}
	stage, err := d.stage(p)
	if err != nil {
		return "uncertain", Reference{}, err
	}
	defer stage.Close()
	tx := mkdirBoundStage{stage: stage, runtime: d.r}
	fd, _, err := tx.resultFD()
	if err != nil {
		return "uncertain", Reference{}, err
	}
	defer fd.Close()
	held, _, err := d.leafAt(fileEndpoint{stage, queuedMkdirLeaf})
	if err != nil {
		return "uncertain", Reference{}, err
	}
	held.Close()
	anchor, e := d.anchorState()
	if e != nil || anchor != "detached" {
		return "uncertain", Reference{}, errTarget
	}
	return "finalizable", Reference{}, nil
}
func (d *durableQueuedMkdir) evidence(ctx context.Context) (mkdirRecoveryEvidence, error) {
	m := d.j.rec
	ev := mkdirRecoveryEvidence{State: "uncertain", Phase: m.Phase, Generation: m.Generation, Job: m.Job}
	if err := authorize(ctx, startSearch, "host", "share:"+m.Share); err != nil {
		return mkdirRecoveryEvidence{}, err
	}
	if err := d.j.check(ctx); err != nil {
		return ev, err
	}
	// Older intents have no queue identity. Recovery only requires it if
	// the coordinator finds an actual queue-claim to restore or remove.
	ev.QueueObject = m.QueueObject
	ev.Retired = m.Outcome == m.Phase && (m.Phase == "committed" || m.Phase == "aborted")
	p, err := d.bound()
	if err != nil {
		return ev, err
	}
	defer p.dir.Close()
	// A consumed prepared pathname still identifies the private queue-claim
	// directory. Return it only after checking its recorded inode and mark.
	if m.SpoolJob != (mkdirObject{}) {
		job, e := d.spoolJob(false)
		if e == nil {
			ev.Prepared = filepath.Join(job.Name(), "prepared")
			job.Close()
		}
	}
	switch m.Phase {
	case "planned", "preparing", "quarantined", "staged", "arming":
		// The original coordinator has no durable publication receipt here.
		// Explicit cleanup proves each private object before retiring it.
	case "retiring_early":
		if m.Outcome == "aborted" {
			ev.State = "aborting"
		}
	case "aborted":
		ev.State = "aborted"
	case "retiring":
		if m.Outcome == "committed" {
			ev.State, ev.Reference, err = d.inspectLeaf(p)
			return ev, err
		}
		if m.Outcome == "aborted" {
			ev.State = "aborting"
		}
	case "armed", "aborting":
		job, err := d.spoolJob(false)
		if err != nil {
			return ev, err
		}
		defer job.Close()
		prepared, err := d.hasPrepared(job, "prepared")
		if err != nil {
			return ev, err
		}
		revoked, err := d.hasPrepared(job, "revoked")
		if err != nil {
			return ev, err
		}
		if prepared && revoked {
			return ev, errTarget
		}
		if (prepared || (m.Phase == "aborting" && revoked)) && (shareSearchSpool{dir: d.r.spool}).idle() == nil {
			ev.State = "restore_eligible"
			if prepared {
				ev.Prepared = filepath.Join(job.Name(), "prepared")
			}
		} else if !prepared && !revoked {
			if ok, _ := d.activePrepared(); ok {
				ev.State = "active"
			} else if d.completedBeforeReceipt() {
				ev.State = "finalizable"
			}
		}
	case "published", "sealing":
		idle := (shareSearchSpool{dir: d.r.spool}).idle()
		if idle != nil {
			if ok, _ := d.activePrepared(); ok {
				ev.State = "active"
			}
		} else {
			// This is not a worker success claim. Only a live original worker
			// and an observable valid leaf justify attempting the seal.
			w, e := d.r.worker()
			if e == nil && w == m.Worker {
				stage, e := d.stage(p)
				if e == nil {
					defer stage.Close()
					tx := mkdirBoundStage{stage: stage, runtime: d.r}
					if f, _, e := tx.resultFD(); e == nil {
						id, ie := mkdirFileObject(f)
						f.Close()
						if ie == nil && (m.Phase != "sealing" || id == m.Leaf) {
							ev.State = "finalizable"
						}
					}
				}
			}
		}
	case "sealed", "committed":
		ev.State, ev.Reference, err = d.inspectLeaf(p)
		return ev, err
	}
	return ev, nil
}

func (d *durableQueuedMkdir) Finish(ctx context.Context) (Reference, error) {
	j := d.j
	if err := j.check(ctx); err != nil {
		return Reference{}, err
	}
	if j.rec.Phase == "armed" {
		if d.completedBeforeReceipt() {
			j.rec.Phase = "published"
			if err := j.save(); err != nil {
				return Reference{}, err
			}
		} else if err := d.ObservePublished(ctx); err != nil {
			return Reference{}, err
		}
	}
	if j.rec.Phase == "published" || j.rec.Phase == "sealing" {
		if err := d.seal(ctx); err != nil {
			return Reference{}, err
		}
	}
	if j.rec.Phase != "sealed" && j.rec.Phase != "committed" {
		return Reference{}, errTarget
	}
	p, err := d.bound()
	if err != nil {
		return Reference{}, err
	}
	defer p.dir.Close()
	state, ref, err := d.inspectLeaf(p)
	if err != nil {
		return Reference{}, err
	}
	if j.rec.Phase == "committed" {
		return ref, nil
	}
	stage, err := d.stage(p)
	if err != nil {
		return Reference{}, err
	}
	defer stage.Close()
	if state == "finalizable" {
		// A sealed record is persisted only after ordinary unmount. Check
		// again before publishing from a reopened intent.
		s, e := d.anchorState()
		if e != nil || s != "detached" {
			return Reference{}, errTarget
		}
		if e = ctx.Err(); e != nil {
			return Reference{}, e
		}
		if e = renameShareFile(fileEndpoint{stage, queuedMkdirLeaf}, p, true); e != nil {
			return Reference{}, e
		}
	}
	if err = mkdirSyncDir(stage); err != nil {
		return Reference{}, err
	}
	if err = mkdirSyncDir(p.dir); err != nil {
		return Reference{}, err
	}
	state, ref, err = d.inspectLeaf(p)
	if err != nil || state != "committed" {
		return Reference{}, errTarget
	}
	j.rec.Receipt = ref
	j.rec.Phase = "committed"
	if err = j.save(); err != nil {
		return Reference{}, err
	}
	return ref, nil
}

func reopenDurableQueuedMkdir(state, run string, n NativeShares) (*durableQueuedMkdir, error) {
	j, err := mkdirOpenJournal(state, run, false)
	if err != nil {
		return nil, err
	}
	return &durableQueuedMkdir{j: j, n: n, r: nativeQueuedMkdir()}, nil
}
func recoverDurableQueuedMkdir(ctx context.Context, state, run string, n NativeShares) (mkdirRecoveryEvidence, error) {
	d, err := reopenDurableQueuedMkdir(state, run, n)
	if err != nil {
		return mkdirRecoveryEvidence{}, err
	}
	defer d.Close()
	return d.evidence(ctx)
}
func finishDurableQueuedMkdir(ctx context.Context, state, run string, n NativeShares) (Reference, error) {
	d, err := reopenDurableQueuedMkdir(state, run, n)
	if err != nil {
		return Reference{}, err
	}
	defer d.Close()
	return d.Finish(ctx)
}
