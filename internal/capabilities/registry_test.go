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
