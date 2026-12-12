package adapters

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

func (d *durableQueuedMkdir) consumerReceipt(dir Reference) (Reference, error) {
	m := d.j.rec
	if m.Phase != "committed" || m.Outcome != "committed" || dir.Ref == "" || dir.Values["state"] != "created" || !jobDigest.MatchString(m.ConsumerReceiptGeneration) {
		return Reference{}, errTarget
	}
	ref := queueDispatchReference("created", m.Job, m.ConsumerReceiptGeneration)
	for _, key := range []string{"mode", "uid", "gid"} {
		ref.Values[key] = dir.Values[key]
	}
	return ref, nil
}
func (d *durableQueuedMkdir) managedCompletionReference(ctx context.Context, r ShareQueueDispatch, dir Reference) (Reference, error) {
	if err := d.checkManagedStart(ctx, r); err != nil {
		return Reference{}, err
	}
	m := &d.j.rec
	if m.Outcome != "committed" || m.Phase != "committed" || dir.Values["state"] != "created" || dir.Ref != m.Receipt.Ref {
		return Reference{}, errTarget
	}
	if m.ConsumerReceiptGeneration == "" {
		q, err := readShareQueue(ctx, filepath.Join(d.r.spool, queueFileName))
		if err != nil {
			return Reference{}, err
		}
		m.ConsumerReceiptGeneration = q.Generation
		if err = d.j.save(); err != nil {
			return Reference{}, err
		}
	}
	return d.consumerReceipt(dir)
}
func (d *durableQueuedMkdir) ownedRequest(action, state, run string) ShareQueueDispatch {
	m := d.j.rec
	r := ShareQueueDispatch{StateDir: state, RunID: run, Operation: "mkdir", Share: m.Share, Path: m.Relative, Generation: m.OfferGeneration}
	if action == startSearch {
		r.Job = m.Job
		r.Generation = m.ConsumerGeneration
	}
	return r
}
func sameManagedRequest(a, b ShareQueueDispatch) bool {
	return a.Operation == b.Operation && a.RunID == b.RunID && a.StateDir == b.StateDir && a.Generation == b.Generation && a.Job == b.Job && a.Share == b.Share && a.Path == b.Path && a.Pattern == "" && a.Source == ""
}
func fullManagedOrigin(state string, n NativeShares, link managedMkdirLink) (*durableQueuedMkdir, error) {
	d, err := reopenDurableQueuedMkdir(state, link.EnqueueRun, n)
	if err != nil {
		return nil, errTarget
	}
	if d.j.rec.Purpose != managedMkdirPurpose || d.j.rec.managedLink() != link {
		d.Close()
		return nil, errTarget
	}
	return d, nil
}

// An existing half-pair is recoverable only through the caller's own run and
// exact typed request. A fresh run never acquires a different consumer's grant.
func managedRunOrigin(state, run string, n NativeShares, action string, req *ShareQueueDispatch) (*durableQueuedMkdir, bool, error) {
	if !jobDigest.MatchString(run) {
		return nil, false, errTarget
	}
	if action == enqueueSearch {
		d, err := managedEnqueueByRun(state, run, n)
		return d, false, err
	}
	if action != startSearch {
		return nil, false, errTarget
	}
	link, err := lookupManagedMkdirLink(state, "start", run)
	repair := false
	if errors.Is(err, errNoManagedMkdir) && req != nil {
		// Origin-to-consumer is recorded before the reverse index.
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
	if run == link.EnqueueRun || d.j.rec.ConsumerRun != run {
		d.Close()
		return nil, false, errTarget
	}
	byJob, err := lookupManagedMkdirLink(state, "job", link.Job)
	if err != nil || byJob != link {
		d.Close()
		return nil, false, errTarget
	}
	return d, repair, nil
}
func managedObserve(d *durableQueuedMkdir, ctx context.Context, action string, r ShareQueueDispatch) (string, Reference, error) {
	m := d.j.rec
	if err := d.managedGrant(ctx); err != nil {
		return "", Reference{}, err
	}
	if action == enqueueSearch {
		if jobDigest.MatchString(m.OfferReceiptGeneration) {
			ref, err := d.managedReceipt()
			if err != nil {
				return "unknown", Reference{}, err
			}
			return "succeeded", ref, nil
		}
		if m.Phase == "aborted" && m.Outcome == "aborted" {
			return "failed", Reference{}, nil
		}
		return "unknown", Reference{}, nil
	}
	switch m.Phase {
	case "committed":
		if m.Outcome != "committed" || m.ConsumerReceiptGeneration == "" {
			break
		}
		ev, err := d.evidence(ctx)
		if err != nil || ev.State != "committed" || !ev.Retired {
			return "unknown", Reference{}, err
		}
		ref, err := d.consumerReceipt(ev.Reference)
		return "succeeded", ref, err
	case "claimed", "dispatching", "offering", "queued":
		where, gen, err := d.managedPresence(ctx, r)
		if err != nil {
			return "unknown", Reference{}, err
		}
		if where == "active" {
			return "running", queueDispatchReference("running", m.Job, gen), nil
		}
	}
	return "unknown", Reference{}, nil
}
func (d *durableQueuedMkdir) resumeManagedEnqueue(ctx context.Context, r ShareQueueDispatch) (string, Reference, error) {
	if err := d.checkManagedEnqueue(ctx, r.RunID); err != nil {
		return "", Reference{}, err
	}
	m := d.j.rec
	if m.OfferReceiptGeneration != "" || m.Phase == "aborted" {
		return managedObserve(d, ctx, enqueueSearch, r)
	}
	if m.ConsumerRun != "" || m.CancelRun != "" {
		return "unknown", Reference{}, nil
	}
	switch {
	case m.Phase == "offering" || m.Phase == "queued":
		state, err := d.managedOfferState(ctx)
		if err != nil {
			return "unknown", Reference{}, err
		}
		if state == "queued" {
			ref, err := d.acceptManagedOffer(ctx)
			if err != nil {
				return "unknown", Reference{}, err
			}
			return "succeeded", ref, nil
		}
		if err = d.cleanManagedOffer(ctx); err != nil {
			return "unknown", Reference{}, err
		}
	case m.Phase == "revoking_offer":
		if err := d.cleanManagedOffer(ctx); err != nil {
			return "unknown", Reference{}, err
		}
	}
	if mkdirEarlyPhase(d.j.rec.Phase) {
		if err := d.clean(ctx); err != nil {
			return "unknown", Reference{}, err
		}
		return "failed", Reference{}, nil
	}
	return "unknown", Reference{}, nil
}
func (d *durableQueuedMkdir) resumeManagedStart(ctx context.Context, state string, r ShareQueueDispatch, repair bool) (string, Reference, error) {
	if err := d.checkManagedStart(ctx, r); err != nil {
		return "", Reference{}, err
	}
	if repair {
		if err := recordManagedMkdirLink(state, "start", r.RunID, d.j.rec.managedLink()); err != nil {
			return "", Reference{}, err
		}
	}
	if d.j.rec.Phase == "queued" || d.j.rec.Phase == "offering" {
		if _, err := d.acceptManagedOffer(ctx); err != nil {
			return "unknown", Reference{}, err
		}
		d.j.rec.Phase = "claimed"
		if err := d.j.save(); err != nil {
			return "unknown", Reference{}, err
		}
	}
	ref, err := d.advanceManagedStart(ctx, r, false)
	if err != nil {
		return "unknown", Reference{}, err
	}
	switch ref.Values["state"] {
	case "created":
		return "succeeded", ref, nil
	case "running":
		return "running", ref, nil
	default:
		return "unknown", Reference{}, nil
	}
}
func inspectManagedRun(ctx context.Context, state, run string, n NativeShares, action string, req *ShareQueueDispatch) (string, Reference, error) {
	if req != nil && (!req.authorized(ctx, action) || req.RunID != run || req.StateDir != state) {
		return "", Reference{}, errTarget
	}
	s := nativeSearchSpool()
	if err := trustedSearchDir(s.base()); err != nil {
		// Preserve stock fallback only when the corresponding managed object
		// is actually missing, not when its existing spool is inaccessible.
		if d, _, lookup := managedRunOrigin(state, run, n, action, req); lookup != nil {
			return "", Reference{}, lookup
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
	d, repair, err := managedRunOrigin(state, run, n, action, req)
	if err != nil {
		return "", Reference{}, err
	}
	defer d.Close()
	r := d.ownedRequest(action, state, run)
	if !r.authorized(ctx, action) || (req != nil && !sameManagedRequest(*req, r)) {
		return "", Reference{}, errTarget
	}
	ctx = managedMkdirContext(ctx, action, r)
	if req == nil {
		return managedObserve(d, ctx, action, r)
	}
	if action == enqueueSearch {
		return d.resumeManagedEnqueue(ctx, r)
	}
	return d.resumeManagedStart(ctx, state, r, repair)
}
func observeManagedMkdir(ctx context.Context, state, run string, n NativeShares, action string) (string, Reference, error) {
	if action == undoShareQueue {
		return inspectManagedCancel(ctx, state, run, n, nil)
	}
	return inspectManagedRun(ctx, state, run, n, action, nil)
}
func resumeManagedMkdir(ctx context.Context, state, run string, n NativeShares, action string, r ShareQueueDispatch) (string, Reference, error) {
	if action == undoShareQueue {
		return inspectManagedCancel(ctx, state, run, n, &r)
	}
	return inspectManagedRun(ctx, state, run, n, action, &r)
}
func managedIntentAbsent(state, run string) bool {
	// A missing intent inside an existing per-run directory is incomplete
	// evidence, not authority to select the stock implementation.
	if !jobDigest.MatchString(run) || !filepath.IsAbs(state) || filepath.Clean(state) != state || trustedSearchDir(state) != nil {
		return false
	}
	root, err := os.OpenRoot(state)
	if err != nil {
		return false
	}
	defer root.Close()
	bucket, err := mkdirPrivateChild(root, "queue-mkdir-v1", false)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	defer bucket.Close()
	_, err = bucket.Lstat(run)
	return errors.Is(err, fs.ErrNotExist)
}
