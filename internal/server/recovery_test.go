package server

import (
	"context"
	"errors"
	"github.com/lrvy/unraid-cli/internal/runs"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

// Pause at native dispatch. A fresh handler reading the same on-disk state
// must see pending and suppress replay, without relying on in-memory locks.
type pausedEngine struct {
	adapters.DockerAPI
	entered, release chan struct{}
}

func (p pausedEngine) Change(ctx context.Context, id, op string) error {
	close(p.entered)
	<-p.release
	if e := p.DockerAPI.Change(ctx, id, op); e != nil {
		return e
	}
	return errors.New("lost acknowledgement")
}
func TestA4PendingReceiptAndReadback(t *testing.T) {
	f := setup(t)
	in := M{"target": first}
	p := f.plan("stop", in)
	engine := pausedEngine{f.docker, make(chan struct{}), make(chan struct{})}
	f.s.Docker = engine
	done := make(chan *httptest.ResponseRecorder, 1)
	oldFixture := *f
	go func() { done <- oldFixture.call("stop", p, "same", in) }()
	<-engine.entered
	released := false
	defer func() {
		if !released {
			close(engine.release)
			<-done
		}
	}()
	live := make(chan *httptest.ResponseRecorder, 1)
	go func() { live <- oldFixture.req("GET", "/runs/by-request/same", oldFixture.admin, "", nil) }()
	select {
	case w := <-live:
		if got := check(t, w, 200); got["status"] != "pending" {
			t.Fatal("lost active receipt")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("lookup blocked behind its own native dispatch")
	}
	f.restart()
	rec := check(t, f.req("GET", "/runs/by-request/same", f.admin, "", nil), 200)
	if rec["status"] != "pending" {
		t.Fatal("no durable pre-dispatch record")
	}
	retry := check(t, f.call("stop", p, "same", in), 200)
	if retry["id"] != rec["id"] || len(f.docker.Calls) != 0 {
		t.Fatal("pending replay dispatched")
	}
	close(engine.release)
	released = true
	result := check(t, <-done, 200)
	if result["status"] != "succeeded" || len(f.docker.Calls) != 1 {
		t.Fatal("read-back did not resolve lost acknowledgement")
	}
}

func TestA4AbandonedReceiptRetainsFinishedTargets(t *testing.T) {
	f := setup(t)
	rec := runs.Run{
		ID: runs.ID("operator", "abandoned"), RequestID: "abandoned", Owner: "operator",
		Action: "docker.lifecycle.stop", Targets: []string{first, second}, InputHash: "recorded", Created: time.Now(), Status: "running",
		Results: []runs.Result{{Target: first, Status: "succeeded", Evidence: adapters.Container{ID: first, State: "exited", Version: "1"}}},
	}
	if err := f.s.runs.Save(rec); err != nil {
		t.Fatal(err)
	}
	got := check(t, f.req("GET", "/runs/by-request/abandoned", f.admin, "", nil), 200)
	rows := got["results"].([]any)
	if got["status"] != "partial" || len(rows) != 2 || rows[0].(M)["status"] != "succeeded" || rows[1].(M)["target"] != second || rows[1].(M)["status"] != "unknown" || len(f.docker.Calls) != 0 {
		t.Fatal("crash recovery lost evidence or replayed an action")
	}
	f.restart()
	again := check(t, f.req("GET", "/runs/"+rec.ID, f.admin, "", nil), 200)
	if !reflect.DeepEqual(again, got) {
		t.Fatal("recovery was not durable")
	}
}

func TestA3ConcurrentHandlersClaimOnce(t *testing.T) {
	f := setup(t)
	other := *f
	other.restart()
	in := M{"target": first}
	p := f.plan("stop", in)
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, handler := range []*fixture{f, &other} {
		go func() { <-start; results <- handler.call("stop", p, "same", in) }()
	}
	close(start)
	firstReply, secondReply := check(t, <-results, 200), check(t, <-results, 200)
	if firstReply["id"] != secondReply["id"] || len(f.docker.Calls) != 1 {
		t.Fatal("independent handlers dispatched twice")
	}
	for _, handler := range []*fixture{f, &other} {
		rec := check(t, handler.req("GET", "/runs/by-request/same", handler.admin, "", nil), 200)
		if rec["id"] != firstReply["id"] || rec["status"] != "succeeded" {
			t.Fatal("missing common final receipt")
		}
	}
}
