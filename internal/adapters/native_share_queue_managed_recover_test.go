package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func managedTestGrant(t *testing.T, action string, r ShareQueueDispatch) context.Context {
	t.Helper()
	return WithShareQueueDirectoryGrant(WithGrant(t.Context(), action, []string{"host", "share:" + r.Share}), r.Share)
}
func managedOriginFixture(t *testing.T) (*mkdirCrashFixture, ShareQueueDispatch) {
	t.Helper()
	f, r, _ := managedPresenceFixture(t)
	m := &f.d.j.rec
	m.Purpose, m.Phase = managedMkdirPurpose, "queued"
	m.OfferReceiptGeneration = r.Generation
	if err := f.d.j.save(); err != nil {
		t.Fatal(err)
	}
	if err := recordManagedMkdirLink(f.state, "job", m.Job, m.managedLink()); err != nil {
		t.Fatal(err)
	}
	r.StateDir, r.RunID = f.state, strings.Repeat("1", 64)
	return f, r
}

func TestManagedMkdirReservationAndSeparateReceipts(t *testing.T) {
	f, r := managedOriginFixture(t)
	m := &f.d.j.rec
	producer := f.d.ownedRequest(enqueueSearch, f.state, m.Run)
	pc := managedMkdirContext(managedTestGrant(t, enqueueSearch, producer), enqueueSearch, producer)
	cs := managedTestGrant(t, startSearch, r)
	v, err := f.d.managedStartVersion(cs, r)
	if err != nil {
		t.Fatal(err)
	}
	r.ExpectedVersion = v
	if err = f.d.reserveManagedConsumer(cs, f.state, r); err != nil {
		t.Fatal(err)
	}
	if r.RunID == m.Run || m.ConsumerRun != r.RunID {
		t.Fatal("producer and consumer aliased")
	}
	second := r
	second.RunID = strings.Repeat("2", 64)
	if err = f.d.reserveManagedConsumer(managedTestGrant(t, startSearch, second), f.state, second); err == nil {
		t.Fatal("second consumer stole reservation")
	}
	if _, err = lookupManagedMkdirLink(f.state, "start", second.RunID); !errors.Is(err, errNoManagedMkdir) {
		t.Fatal("second run was indexed", err)
	}
	linked, err := lookupManagedMkdirLink(f.state, "start", r.RunID)
	if err != nil || linked != m.managedLink() {
		t.Fatal("bad reverse index", linked, err)
	}
	status, out, err := managedObserve(&f.d, pc, enqueueSearch, producer)
	if err != nil || status != "succeeded" || out.Ref != m.Job || out.Values["state"] != "queued" || out.Values["generation"] != m.OfferReceiptGeneration {
		t.Fatalf("producer received consumer result %s %+v %v", status, out, err)
	}
	if err = f.d.checkManagedStart(pc, r); err == nil {
		t.Fatal("enqueue grant allowed publication")
	}
	if err = f.d.j.check(managedTestGrant(t, startSearch, r)); err == nil {
		t.Fatal("stock fallback opened a managed producer journal")
	}
	stolen := managedMkdirContext(managedTestGrant(t, startSearch, second), startSearch, second)
	if err = f.d.checkManagedStart(stolen, second); err == nil {
		t.Fatal("wrong run allowed publication")
	}
	noCreate := managedMkdirContext(WithGrant(t.Context(), startSearch, []string{"host", "share:" + r.Share}), startSearch, r)
	if err = f.d.checkManagedStart(noCreate, r); err == nil {
		t.Fatal("missing independent share directory grant")
	}
	bad := r
	bad.Path = "album/other"
	if err = f.d.checkManagedStart(managedMkdirContext(managedTestGrant(t, startSearch, bad), startSearch, bad), bad); err == nil {
		t.Fatal("different path allowed publication")
	}
	local := f.d.j.rec
	local.Purpose = ""
	if local.valid() {
		t.Fatal("damaged managed record selected as stock")
	}
}
func TestManagedMkdirPairedRunLookup(t *testing.T) {
	f, r := managedOriginFixture(t)
	m := &f.d.j.rec
	m.ConsumerRun, m.ConsumerGeneration = r.RunID, r.Generation
	if err := f.d.j.save(); err != nil {
		t.Fatal(err)
	}
	f.d.Close()
	if _, _, err := managedRunOrigin(f.state, r.RunID, f.n, startSearch, nil); !errors.Is(err, errNoManagedMkdir) {
		t.Fatal("uncommitted reverse index", err)
	}
	d, repair, err := managedRunOrigin(f.state, r.RunID, f.n, startSearch, &r)
	if err != nil || !repair {
		t.Fatalf("same authorized run could not recover interrupted index: %t %v", repair, err)
	}
	d.Close()
	other := r
	other.RunID = strings.Repeat("2", 64)
	if _, _, err = managedRunOrigin(f.state, other.RunID, f.n, startSearch, &other); err == nil || errors.Is(err, errNoManagedMkdir) {
		t.Fatal("another run could select stock or resume managed work", err)
	}
	if _, _, err = managedRunOrigin(f.state, m.Run, f.n, startSearch, &r); err == nil || errors.Is(err, errNoManagedMkdir) {
		t.Fatal("origin reused as start run", err)
	}
	if _, err = managedEnqueueByRun(f.state, strings.Repeat("6", 64), f.n); !errors.Is(err, errNoManagedMkdir) {
		t.Fatal("absent enqueue returned unexpected result", err)
	}
	incomplete := strings.Repeat("3", 64)
	if err = os.Mkdir(filepath.Join(f.state, "queue-mkdir-v1", incomplete), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = managedEnqueueByRun(f.state, incomplete, f.n); err == nil || errors.Is(err, errNoManagedMkdir) {
		t.Fatal("damaged enqueue selected stock fallback", err)
	}
}
