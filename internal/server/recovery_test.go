package server

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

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
