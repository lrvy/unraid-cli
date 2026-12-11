package adapters

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Reading a receipt can verify a completed rename or a live staged job. It
// never publishes, moves, restores or removes a file.
func (n NativeShares) ObserveQueuedMkdir(ctx context.Context, state, run, action string) (string, Reference, error) {
	status, ref, err := observeManagedMkdir(ctx, state, run, n, action)
	if action != startSearch || !errors.Is(err, errNoManagedMkdir) {
		return status, ref, err
	}
	ev, err := recoverDurableQueuedMkdir(ctx, state, run, n)
	if err != nil {
		return "", Reference{}, err
	}
	switch ev.State {
	case "active":
		return "running", queueDispatchReference("running", ev.Job, ev.Generation), nil
	case "committed":
		if !ev.Retired {
			return "unknown", Reference{}, nil
		}
		ref, err := nativeSearchSpool().mkdirReceipt(ctx, ev.Job, ev.Reference)
		return "succeeded", ref, err
	case "aborted":
		if !ev.Retired {
			return "unknown", Reference{}, nil
		}
		return "failed", Reference{}, nil
	default:
		return "unknown", Reference{}, nil
	}
}

// Only a newly authorized replay of the bound run may finish an interrupted
// publication. The native worker is never restarted and its row is never sent
// again. A still-armed row can be restored only after validating its full
// original digest and its exclusive location under the marked spool directory.
func (n NativeShares) ResumeQueuedMkdir(ctx context.Context, action string, r ShareQueueDispatch) (string, Reference, error) {
	if !r.authorized(ctx, action) {
		return "", Reference{}, ErrNotApplied
	}
	status, ref, err := resumeManagedMkdir(ctx, r.StateDir, r.RunID, n, action, r)
	if action != startSearch || !errors.Is(err, errNoManagedMkdir) {
		return status, ref, err
	}
	s := nativeSearchSpool()
	if err := trustedSearchDir(s.base()); err != nil {
		return "", Reference{}, err
	}
	unlock, err := lockSearchSpool(s.base())
	if err != nil {
		return "", Reference{}, err
	}
	defer unlock()
	ev, err := recoverDurableQueuedMkdir(ctx, r.StateDir, r.RunID, n)
	if err != nil || ev.Job != r.Job || ev.Generation != r.Generation {
		return "", Reference{}, errors.Join(errTarget, err)
	}
	if mkdirEarlyPhase(ev.Phase) {
		// No queue claim is made before Arm has durably recorded "armed".
		// The journal independently verifies its nonce and every surviving
		// inode before removing an early stage. Incomplete proof stays unknown.
		if err = cleanDurableQueuedMkdir(ctx, r.StateDir, r.RunID, n); err != nil {
			return "", Reference{}, err
		}
		return "failed", Reference{}, nil
	}
	switch ev.State {
	case "restore_eligible", "aborting", "aborted":
		if err = s.resolveMkdirClaim(n, r, ev, true); err != nil {
			return "", Reference{}, err
		}
		if err = cleanDurableQueuedMkdir(ctx, r.StateDir, r.RunID, n); err != nil {
			return "", Reference{}, err
		}
		return "failed", Reference{}, nil
	case "active":
		return "running", queueDispatchReference("running", r.Job, ev.Generation), nil
	case "committed", "finalizable":
		if err = s.resolveMkdirClaim(n, r, ev, false); err != nil {
			return "", Reference{}, err
		}
		ref := ev.Reference
		if ev.Phase != "retiring" && ev.Phase != "committed" {
			ref, err = finishDurableQueuedMkdir(ctx, r.StateDir, r.RunID, n)
			if err != nil {
				return "", Reference{}, err
			}
		}
		if err = cleanDurableQueuedMkdir(ctx, r.StateDir, r.RunID, n); err != nil {
			return "", Reference{}, err
		}
		ref, err = s.mkdirReceipt(ctx, r.Job, ref)
		return "succeeded", ref, err
	default:
		return "unknown", Reference{}, nil
	}
}

func (s shareSearchSpool) resolveMkdirClaim(n NativeShares, r ShareQueueDispatch, ev mkdirRecoveryEvidence, restore bool) error {
	// A missing private job after a completed cleanup is expected.
	if ev.Prepared == "" {
		if ev.State == "committed" || ev.State == "aborted" || ev.State == "aborting" {
			return nil
		}
		return errTarget
	}
	claim := filepath.Join(filepath.Dir(ev.Prepared), "queue-claim")
	file, err := os.OpenFile(claim, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	lease, err := s.lease(file)
	if err != nil {
		return err
	}
	defer lease.close()
	return lease.commit(func() error {
		obj, err := mkdirFileObject(file)
		if err != nil || obj != ev.QueueObject || obj == (mkdirObject{}) {
			return errTarget
		}
		q, raw, err := queueSnapshot(file, claim)
		if err != nil || len(q.Items) != 1 || q.Items[0].ID != r.Job || !r.nativeMkdir(raw, r.sourcePath(n.mountPath(), s.flash)) {
			return errTarget
		}
		if restore {
			if s.idle() != nil {
				return errTarget
			}
			return queueRelocate(claim, filepath.Join(s.dir, queueFileName))
		}
		return os.Remove(claim)
	})
}
