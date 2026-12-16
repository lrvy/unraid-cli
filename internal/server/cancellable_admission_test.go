package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/runs"
)

// Pause the native call, not the server's lock or receipt machinery.
func blockAdmissionWrite(t *testing.T, f *fixture) {
	t.Helper()
	in := M{"target": first}
	plan := f.plan("stop", in)
	engine := pausedEngine{f.docker, make(chan struct{}), make(chan struct{})}
	f.s.Docker = engine
	var wg sync.WaitGroup
	wg.Go(func() { f.call("stop", plan, "blocked", in) })
	t.Cleanup(func() {
		close(engine.release)
		wg.Wait()
	})
	select {
	case <-engine.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("write did not reach the backend")
	}
}

func TestUnrelatedReadFinishesWhileWriteBlocked(t *testing.T) {
	f := setup(t)
	blockAdmissionWrite(t, f)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- f.req("POST", "/workflows/docker.inspect/actions/get", f.reader, "", M{"input": M{"target": second}})
	}()
	select {
	case w := <-done:
		if got := check(t, w, http.StatusOK); got["id"] != second {
			t.Fatalf("read returned wrong container: %v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("unrelated read waited for the blocked write")
	}
}

func TestCanceledWaiterLeavesImmediately(t *testing.T) {
	f := setup(t)
	blockAdmissionWrite(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := httptest.NewRequestWithContext(ctx, "POST", base+life+"actions/stop", strings.NewReader(`{"input":{"target":"`+second+`"}}`))
	r.Header.Set("Authorization", "Bearer "+f.admin)
	r.Header.Set("Idempotency-Key", "waiter")
	w := httptest.NewRecorder()
	done := make(chan error, 1)
	go func() {
		f.s.ServeHTTP(w, r)
		// HTTP exposes the failure as a status; check the Go error at its source.
		release, err := f.s.admit(ctx)
		if release != nil {
			release()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("admit returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled workflow waited for the blocked write")
	}
	check(t, w, http.StatusRequestTimeout)
	if _, err := f.s.runs.Get(runs.ID("operator", "waiter")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled workflow left a receipt: %v", err)
	}
}

type drainingEngine struct {
	adapters.DockerAPI
	entered chan context.Context
	resume  chan struct{}
}

func (d drainingEngine) Change(ctx context.Context, id, verb string) error {
	d.entered <- ctx
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-d.resume:
		return d.DockerAPI.Change(ctx, id, verb)
	}
}

func TestShutdownDrainsOrRecordsUnknown(t *testing.T) {
	f := setup(t)
	in := M{"target": first}
	plan := f.plan("stop", in)
	d := drainingEngine{f.docker, make(chan context.Context, 1), make(chan struct{})}
	f.s.Docker = d
	httpd := httptest.NewServer(f.s)
	defer httpd.Close()
	resume := sync.OnceFunc(func() { close(d.resume) })
	defer resume()

	clientCtx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	body := `{"plan":"` + plan + `","input":{"target":"` + first + `"}}`
	r, err := http.NewRequestWithContext(clientCtx, "POST", httpd.URL+base+life+"actions/stop", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+f.admin)
	r.Header.Set("Idempotency-Key", "drain")
	clientDone := make(chan error, 1)
	go func() {
		resp, err := httpd.Client().Do(r)
		if resp != nil {
			resp.Body.Close()
		}
		clientDone <- err
	}()
	var job context.Context
	select {
	case job = <-d.entered:
	case err := <-clientDone:
		t.Fatalf("request ended before dispatch: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("write did not reach the backend")
	}
	if deadline, ok := job.Deadline(); !ok || time.Until(deadline) <= 0 || time.Until(deadline) > serverJobBudget {
		t.Fatalf("backend did not get a bounded job context: deadline %v", deadline)
	}

	shuttingDown := make(chan struct{})
	httpd.Config.RegisterOnShutdown(func() { close(shuttingDown) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	drained := make(chan error, 1)
	go func() { drained <- httpd.Config.Shutdown(ctx) }()
	<-shuttingDown
	disconnect()
	if err := <-clientDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("disconnect: %v", err)
	}
	resume()
	if err := <-drained; err != nil {
		t.Fatal(err)
	}
	id := runs.ID("operator", "drain")
	rec, err := f.s.runs.Get(id)
	if err != nil || rec.Status != "succeeded" && rec.Status != "unknown" {
		t.Fatalf("job did not drain or record uncertainty: status %q, err %v", rec.Status, err)
	}
	f.restart()
	replay := check(t, f.call("stop", plan, "drain", in), http.StatusOK)
	if replay["id"] != id || replay["status"] != rec.Status || len(f.docker.Calls) != 1 {
		t.Fatalf("retry changed the receipt or dispatched again: status %v, calls %v", replay["status"], f.docker.Calls)
	}
}
