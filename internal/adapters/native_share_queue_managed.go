package adapters

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
)

const managedMkdirPurpose = "queued-directory"

type managedMkdirContextKey struct{}
type managedMkdirCall struct {
	action string
	req    ShareQueueDispatch
}

func (c managedMkdirCall) matches(action, run, share, relative string) bool {
	return c.action == action && jobDigest.MatchString(run) && c.req.RunID == run && c.req.Operation == "mkdir" && c.req.Share == share && c.req.Path == relative
}

func (m mkdirIntent) validManagedOrigin() bool {
	if m.Purpose == "" {
		return m.ConsumerRun == "" && m.ConsumerGeneration == "" && m.ConsumerReceiptGeneration == "" && m.OfferGeneration == "" && m.OfferReceiptGeneration == "" && m.OfferReceiptState == "" && m.OfferObject == (mkdirObject{}) && m.OfferEmpty == (mkdirObject{})
	}
	if m.Purpose != managedMkdirPurpose || m.Job != m.RowHash || m.OfferGeneration != m.Generation {
		return false
	}
	if m.OfferReceiptGeneration != "" && !jobDigest.MatchString(m.OfferReceiptGeneration) {
		return false
	}
	if m.OfferReceiptState != "" && (m.OfferReceiptGeneration == "" || (m.OfferReceiptState != "queued" && m.OfferReceiptState != "accepted")) {
		return false
	}
	if m.ConsumerReceiptGeneration != "" && !jobDigest.MatchString(m.ConsumerReceiptGeneration) {
		return false
	}
	if m.ConsumerRun == "" {
		return m.ConsumerGeneration == "" && m.ConsumerReceiptGeneration == ""
	}
	return m.ConsumerRun != m.Run && jobDigest.MatchString(m.ConsumerRun) && jobDigest.MatchString(m.ConsumerGeneration)
}

func (m mkdirIntent) managedLink() managedMkdirLink {
	return managedMkdirLink{EnqueueRun: m.Run, Job: m.RowHash, Share: m.Share, Relative: m.Relative}
}

// The context carries the real gateway grant plus the run whose operation is
// in progress. The marker alone supplies no authority.
func (j *mkdirIntentJournal) managedCheck(ctx context.Context, action string) error {
	if j == nil || j.failed || j.lock == nil || j.rec.Purpose != managedMkdirPurpose {
		return errTarget
	}
	c, _ := ctx.Value(managedMkdirContextKey{}).(managedMkdirCall)
	m := j.rec
	switch action {
	case enqueueSearch:
		if !c.matches(action, m.Run, m.Share, m.Relative) || c.req.Job != "" || c.req.Generation != m.OfferGeneration {
			return errTarget
		}
	case undoShareQueue:
		if !c.matches(action, m.CancelRun, m.Share, m.Relative) || c.req.Job != m.RowHash || c.req.Generation != m.CancelGeneration || m.ConsumerRun != "" {
			return errTarget
		}
	case startSearch:
		if !c.matches(action, m.ConsumerRun, m.Share, m.Relative) || c.req.Job != m.RowHash || c.req.Generation != m.ConsumerGeneration {
			return errTarget
		}
	default:
		return errTarget
	}
	if !c.req.authorized(ctx, action) {
		return errTarget
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := j.boot()
	if err != nil || b != m.Boot {
		return errTarget
	}
	return nil
}
func (j *mkdirIntentJournal) checkPreparation(ctx context.Context) error {
	if j.rec.Purpose == managedMkdirPurpose {
		return j.managedCheck(ctx, enqueueSearch)
	}
	return j.check(ctx)
}
func (d *durableQueuedMkdir) managedGrant(ctx context.Context) error {
	c, _ := ctx.Value(managedMkdirContextKey{}).(managedMkdirCall)
	return d.j.managedCheck(ctx, c.action)
}
func (d *durableQueuedMkdir) checkManagedEnqueue(ctx context.Context, run string) error {
	if run != d.j.rec.Run {
		return errTarget
	}
	return d.j.managedCheck(ctx, enqueueSearch)
}
func (d *durableQueuedMkdir) checkManagedStart(ctx context.Context, r ShareQueueDispatch) error {
	m := d.j.rec
	if r.RunID != m.ConsumerRun || r.Job != m.RowHash || r.Generation != m.ConsumerGeneration || r.Share != m.Share || r.Path != m.Relative {
		return errTarget
	}
	return d.j.managedCheck(ctx, startSearch)
}
func managedMkdirContext(ctx context.Context, action string, r ShareQueueDispatch) context.Context {
	return context.WithValue(ctx, managedMkdirContextKey{}, managedMkdirCall{action: action, req: r})
}

// Job lookup is public only through the caller's current host and share
// grants. A found index must point to the exact protected enqueue intent.
func openManagedMkdirJob(state string, n NativeShares, r ShareQueueDispatch) (*durableQueuedMkdir, error) {
	link, err := lookupManagedMkdirLink(state, "job", r.Job)
	if err != nil {
		return nil, err
	}
	if link.Share != r.Share || link.Relative != r.Path || link.Job != r.Job {
		return nil, errTarget
	}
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
func managedMkdirVersion(ctx context.Context, state string, n NativeShares, action string, r ShareQueueDispatch) (string, error) {
	s := nativeSearchSpool()
	if !r.authorized(ctx, action) || r.Operation != "mkdir" {
		return "", errTarget
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch action {
	case enqueueSearch:
		if r.Job != "" {
			return "", errTarget
		}
		q, err := readShareQueue(ctx, filepath.Join(s.dir, queueFileName))
		if err != nil || q.Generation != r.Generation || len(q.Items) != 0 || s.idle() != nil {
			return "", errTarget
		}
		v, err := queuedMkdirVersion(n, r.Share, r.Path)
		if err != nil {
			return "", err
		}
		return r.version(action, v, ""), nil
	case startSearch:
		d, err := openManagedMkdirJob(state, n, r)
		if err != nil {
			return "", err
		}
		defer d.Close()
		return d.managedStartVersion(ctx, r)
	default:
		return "", errTarget
	}
}
func (d *durableQueuedMkdir) managedStartVersion(ctx context.Context, r ShareQueueDispatch) (string, error) {
	m := d.j.rec
	if !r.authorized(ctx, startSearch) || m.ConsumerRun != "" || m.CancelRun != "" || (m.Phase != "queued" && m.Phase != "offering") {
		return "", errTarget
	}
	b, err := d.j.boot()
	if err != nil || b != m.Boot {
		return "", errTarget
	}
	w, err := d.r.worker()
	if err != nil || w != m.Worker {
		return "", errTarget
	}
	root, p, err := d.r.endpoints(d.n, m.Share, m.Relative)
	if err != nil {
		return "", err
	}
	defer root.Close()
	defer p.dir.Close()
	bind, err := queuedMkdirFingerprint(m.Share, m.Relative, w, root, p)
	if err != nil || bind != m.Version {
		return "", errTarget
	}
	where, gen, err := d.managedPresence(ctx, r)
	if err != nil || gen != r.Generation || (where != "queued" && where != "active" && where != "effect") {
		return "", errTarget
	}
	return r.version(startSearch, storageDigest([]string{m.Run, m.RowHash, bind, where}), w), nil
}

// The server assigns producer, start and stock run IDs from one namespace.
func availableManagedRun(state, run string) bool {
	if !managedIntentAbsent(state, run) {
		return false
	}
	for _, kind := range []string{"start", "cancel"} {
		_, err := lookupManagedMkdirLink(state, kind, run)
		if !errors.Is(err, errNoManagedMkdir) {
			return false
		}
	}
	return true
}
func enqueueManagedMkdir(ctx context.Context, state, run string, n NativeShares, r ShareQueueDispatch) (Reference, error) {
	if r.StateDir != state || r.RunID != run || !jobDigest.MatchString(run) || !r.authorized(ctx, enqueueSearch) {
		return Reference{}, ErrNotApplied
	}
	v, err := managedMkdirVersion(ctx, state, n, enqueueSearch, r)
	if err != nil || v != r.ExpectedVersion {
		return Reference{}, errors.Join(ErrNotApplied, errTarget, err)
	}
	if !availableManagedRun(state, run) {
		return Reference{}, ErrNotApplied
	}
	target, err := queuedMkdirVersion(n, r.Share, r.Path)
	if err != nil || r.version(enqueueSearch, target, "") != v {
		return Reference{}, ErrNotApplied
	}
	ctx = managedMkdirContext(ctx, enqueueSearch, r)
	d, err := beginQueueMkdirIntent(ctx, state, run, r.Generation, "", n, r.Share, r.Path, target, nativeQueuedMkdir(), managedMkdirPurpose)
	if err != nil {
		return Reference{}, err
	}
	defer d.Close()
	if err = recordManagedMkdirLink(state, "job", d.j.rec.Job, d.j.rec.managedLink()); err != nil {
		return Reference{}, err
	}
	return d.offerManaged(ctx, r)
}
func startManagedMkdir(ctx context.Context, state, run string, n NativeShares, r ShareQueueDispatch) (Reference, error) {
	if r.StateDir != state || r.RunID != run || !jobDigest.MatchString(run) || !r.authorized(ctx, startSearch) {
		return Reference{}, ErrNotApplied
	}
	d, err := openManagedMkdirJob(state, n, r)
	if err != nil {
		return Reference{}, err
	}
	defer d.Close()
	if err = d.reserveManagedConsumer(ctx, state, r); err != nil {
		return Reference{}, err
	}
	ctx = managedMkdirContext(ctx, startSearch, r)
	if _, err = d.acceptManagedOffer(ctx); err != nil {
		return Reference{}, err
	}
	d.j.rec.Phase = "claimed"
	if err = d.j.save(); err != nil {
		return Reference{}, err
	}
	return d.advanceManagedStart(ctx, r, true)
}
func (d *durableQueuedMkdir) reserveManagedConsumer(ctx context.Context, state string, r ShareQueueDispatch) error {
	m := &d.j.rec
	if !availableManagedRun(state, r.RunID) || !jobDigest.MatchString(r.RunID) || r.RunID == m.Run || r.Job != m.Job || r.Share != m.Share || r.Path != m.Relative {
		return ErrNotApplied
	}
	v, err := d.managedStartVersion(ctx, r)
	if err != nil || v != r.ExpectedVersion {
		return errors.Join(ErrNotApplied, errTarget, err)
	}
	// Reserve the first consumer before exposing an index which can lead a
	// recovery to this producer. A partial pairing cannot dispatch a worker.
	m.ConsumerRun, m.ConsumerGeneration = r.RunID, r.Generation
	if err = d.j.save(); err != nil {
		return err
	}
	return recordManagedMkdirLink(state, "start", r.RunID, m.managedLink())
}

// Only an actually absent managed enqueue permits fallback. A present
// malformed journal or an index pointing at a missing journal is an error.
func managedEnqueueByRun(state, run string, n NativeShares) (*durableQueuedMkdir, error) {
	d, err := reopenDurableQueuedMkdir(state, run, n)
	if errors.Is(err, fs.ErrNotExist) && managedIntentAbsent(state, run) {
		return nil, errNoManagedMkdir
	}
	if err != nil {
		return nil, err
	}
	if d.j.rec.Purpose == "" {
		d.Close()
		return nil, errNoManagedMkdir
	}
	if d.j.rec.Purpose != managedMkdirPurpose {
		d.Close()
		return nil, errTarget
	}
	return d, nil
}
