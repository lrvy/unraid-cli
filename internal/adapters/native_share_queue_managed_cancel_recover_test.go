package adapters

import (
	"errors"
	"strings"
	"testing"
)

func TestManagedCancellationOwnershipAndReceipts(t *testing.T) {
	f, r := managedOriginFixture(t)
	m := &f.d.j.rec
	r.RunID = strings.Repeat("3", 64)
	m.CancelRun, m.CancelGeneration, m.Phase = r.RunID, r.Generation, "canceling"
	if err := f.d.j.save(); err != nil {
		t.Fatal(err)
	}
	ctx := managedMkdirContext(managedTestGrant(t, undoShareQueue, r), undoShareQueue, r)
	if err := f.d.cancelGrant(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.managedStartVersion(managedTestGrant(t, startSearch, r), r); err == nil {
		t.Fatal("reserved cancellation accepted a start")
	}
	if _, err := f.d.cancelReceipt(); err == nil {
		t.Fatal("premature terminal receipt")
	}
	if err := f.d.cancelGrant(managedMkdirContext(managedTestGrant(t, startSearch, r), undoShareQueue, r)); err == nil {
		t.Fatal("wrong action authorized cancellation")
	}
	if err := f.d.cancelGrant(managedMkdirContext(WithGrant(t.Context(), undoShareQueue, []string{"host", "share:" + m.Share}), undoShareQueue, r)); err == nil {
		t.Fatal("missing create grant")
	}
	spoof := r
	spoof.Path = "other"
	spoof.RunID = strings.Repeat("4", 64)
	if err := f.d.cancelGrant(managedMkdirContext(managedTestGrant(t, undoShareQueue, spoof), undoShareQueue, spoof)); err == nil {
		t.Fatal("different job run authorized cancellation")
	}
	producer := f.d.ownedRequest(enqueueSearch, f.state, m.Run)
	pctx := managedMkdirContext(managedTestGrant(t, enqueueSearch, producer), enqueueSearch, producer)
	s, ref, err := managedObserve(&f.d, pctx, enqueueSearch, producer)
	if err != nil || s != "succeeded" || ref.Values["state"] != "queued" {
		t.Fatal(s, ref, err)
	}
	if _, err = f.d.cancelReceipt(); err == nil {
		t.Fatal("accepted an unretired stage")
	}
	corrupt := *m
	corrupt.ConsumerRun = strings.Repeat("5", 64)
	if corrupt.valid() {
		t.Fatal("one job can be canceled and started")
	}
	corrupt = *m
	corrupt.Phase, corrupt.Outcome, corrupt.CancelResult = "retired_cancel", "aborted", "abandoned"
	if corrupt.valid() {
		t.Fatal("missing tombstone and final generation")
	}

	f.d.Close()
	d, repair, err := managedCancelOrigin(f.state, r.RunID, f.n, &r)
	if err != nil || !repair {
		t.Fatal("same cancel run could not restore its index", err)
	}
	d.Close()
	if _, _, err = managedCancelOrigin(f.state, spoof.RunID, f.n, &spoof); err == nil || errors.Is(err, errNoManagedMkdir) {
		t.Fatal("another cancel run could take over", err)
	}
	if _, _, err = managedCancelOrigin(f.state, m.Run, f.n, &r); err == nil || errors.Is(err, errNoManagedMkdir) {
		t.Fatal("producer used as cancel run", err)
	}
	if err = recordManagedMkdirLink(f.state, "cancel", r.RunID, m.managedLink()); err != nil {
		t.Fatal(err)
	}
	if availableManagedRun(f.state, r.RunID) {
		t.Fatal("cancel id reused as a fresh run")
	}
	d, repair, err = managedCancelOrigin(f.state, r.RunID, f.n, nil)
	if err != nil || repair {
		t.Fatal("own cancel index", err)
	}
	d.Close()
}
