package sim_test

import (
	"strings"
	"sync"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/sim"
)

func TestEngineLifecycle(t *testing.T) {
	e := sim.StartEngine(t)
	d := adapters.NewDocker(e.SocketPath())
	ctx := t.Context()
	id := strings.Repeat("c", 64)
	e.Seed(id, "exited")
	inspect := func() adapters.Container {
		t.Helper()
		c, err := d.Inspect(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	before := inspect()
	if before.ID != id || before.State != "exited" || before.Version == "" || before.Version != inspect().Version {
		t.Fatalf("unexpected initial inspection: %+v", before)
	}
	if err := d.Change(ctx, id, "start"); err != nil {
		t.Fatal(err)
	}
	if got := e.State(id); got != "running" || e.Calls("start") != 1 || e.Calls("inspect") != 2 {
		t.Fatalf("after start: state=%s start=%d inspect=%d", got, e.Calls("start"), e.Calls("inspect"))
	}
	after := inspect()
	if after.State != "running" || after.Started == before.Started || after.Version == before.Version || e.Calls("inspect") != 3 {
		t.Fatalf("after inspection: %+v, inspect=%d", after, e.Calls("inspect"))
	}
	if _, err := d.Inspect(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("missing container: got %v, want 404", err)
	}
	if err := d.Change(ctx, id, "pause"); err == nil {
		t.Fatal("unsupported operation succeeded")
	}
	if err := d.Change(ctx, id, "stop"); err != nil {
		t.Fatal(err)
	}
	if got := inspect().State; got != "exited" || e.Calls("stop") != 1 {
		t.Fatalf("after stop: state=%s stop=%d", got, e.Calls("stop"))
	}
}

func TestConcurrentChanges(t *testing.T) {
	e := sim.StartEngine(t)
	d := adapters.NewDocker(e.SocketPath())
	id := strings.Repeat("a", 64)
	e.Seed(id, "exited")
	const n = 20
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			if err := d.Change(t.Context(), id, "restart"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := e.Calls("restart"); got != n || e.State(id) != "running" {
		t.Fatalf("after restarts: calls=%d state=%s", got, e.State(id))
	}
}
