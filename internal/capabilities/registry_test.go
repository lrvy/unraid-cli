package capabilities

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestCacheAndFreshness(t *testing.T) {
	var calls atomic.Int32
	probe := func(ctx context.Context) map[string]Fact {
		calls.Add(1)
		if _, ok := ctx.Deadline(); !ok {
			t.Error("unbounded probe")
		}
		return Simulated()
	}
	r := New(time.Minute, probe)
	first := r.Snapshot(t.Context())
	delete(first.Keys, Docker)
	if !r.Snapshot(t.Context()).Keys[Docker].Available || calls.Load() != 1 {
		t.Fatal("cache mutated or not reused")
	}
	r.Refresh(t.Context())
	if calls.Load() != 2 {
		t.Fatal("refresh reused stale facts")
	}
	r = New(0, probe)
	r.Snapshot(t.Context())
	r.Snapshot(t.Context())
	if calls.Load() != 4 {
		t.Fatal("expired cache reused")
	}
}

func TestProbePanicDegradesSnapshot(t *testing.T) {
	r := New(time.Minute, func(context.Context) map[string]Fact { panic("boot generation read failed") })
	done := make(chan Snapshot, 1)
	go func() { done <- r.Snapshot(t.Context()) }()
	select {
	case s := <-done:
		if len(s.Keys) != 0 {
			t.Fatalf("panic left facts behind: %v", s.Keys)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Snapshot blocked after probe panic")
	}
	// A second call must not deadlock on the coalescing channel left by the panic.
	if s := r.Snapshot(t.Context()); len(s.Keys) != 0 {
		t.Fatalf("panic cached facts: %v", s.Keys)
	}
	good := New(time.Minute, func(context.Context) map[string]Fact { return map[string]Fact{"x": {Available: true}} })
	if s := good.Snapshot(t.Context()); !s.Keys["x"].Available {
		t.Fatal("healthy probe lost after panic test")
	}
}
