package adapters

import (
	"context"
	"errors"
)

func managedCancelOrigin(state, run string, n NativeShares, req *ShareQueueDispatch) (*durableQueuedMkdir, bool, error) {
	link, err := lookupManagedMkdirLink(state, "cancel", run)
	repair := false
	if errors.Is(err, errNoManagedMkdir) && req != nil {
		link, err = lookupManagedMkdirLink(state, "job", req.Job)
		repair = true
	}
	if err != nil {
		return nil, false, err
	}
	d, err := fullManagedOrigin(state, n, link)
	if err != nil {
		return nil, false, err
	}
	job, err := lookupManagedMkdirLink(state, "job", link.Job)
	if err != nil || job != link || run != d.j.rec.CancelRun || d.j.rec.ConsumerRun != "" {
		d.Close()
		return nil, false, errTarget
	}
	return d, repair, nil
}

func inspectManagedCancel(ctx context.Context, state, run string, n NativeShares, req *ShareQueueDispatch) (string, Reference, error) {
	if !jobDigest.MatchString(run) || (req != nil && (req.RunID != run || req.StateDir != state || !req.authorized(ctx, undoShareQueue))) {
		return "", Reference{}, errTarget
	}
	s := nativeSearchSpool()
	if err := trustedSearchDir(s.base()); err != nil {
		if d, _, e := managedCancelOrigin(state, run, n, req); e != nil {
			return "", Reference{}, e
		} else {
			d.Close()
		}
		return "", Reference{}, err
	}
	unlock, err := lockSearchSpool(s.base())
	if err != nil {
		return "", Reference{}, err
	}
	defer unlock()
	d, repair, err := managedCancelOrigin(state, run, n, req)
	if err != nil {
		return "", Reference{}, err
	}
	defer d.Close()
	m := d.j.rec
	r := ShareQueueDispatch{Operation: "mkdir", StateDir: state, RunID: run, Share: m.Share, Path: m.Relative, Job: m.Job, Generation: m.CancelGeneration}
	if !r.authorized(ctx, undoShareQueue) || (req != nil && !sameManagedRequest(*req, r)) {
		return "", Reference{}, errTarget
	}
	ctx = managedMkdirContext(ctx, undoShareQueue, r)
	if err = d.cancelGrant(ctx); err != nil {
		return "", Reference{}, err
	}
	if req == nil {
		if m.Phase != "retired_cancel" {
			return "unknown", Reference{}, nil
		}
		ref, err := d.cancelReceipt()
		if err != nil {
			return "unknown", Reference{}, err
		}
		return "succeeded", ref, nil
	}
	if repair {
		if err = recordManagedMkdirLink(state, "cancel", run, m.managedLink()); err != nil {
			return "", Reference{}, err
		}
	}
	ref, err := d.completeCancel(ctx, r, false)
	if err != nil {
		return "unknown", Reference{}, err
	}
	return "succeeded", ref, nil
}
