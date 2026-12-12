package server

import (
	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/sim"
	"testing"
)

func TestDockerCollectionLifecycle(t *testing.T) {
	f := setup(t)
	engine := sim.StartEngine(t)
	f.s.Docker = adapters.NewDocker(engine.SocketPath())
	engine.Seed(first, "exited")
	engine.Seed(second, "exited")
	const group = "/workflows/docker.containers/"
	plan := func(op string, code int) M {
		return check(t, f.req("POST", group+"plans", f.admin, "", M{"action": op, "input": M{}}), code)
	}
	apply := func(op, p, key string, code int) M {
		return check(t, f.req("POST", group+"actions/"+op, f.admin, key, M{"plan": p, "input": M{}}), code)
	}
	f.state.Tokens[0].Targets = []string{first}
	f.save()
	plan("start_all", 403)
	if engine.Calls("list") != 0 || engine.Calls("inspect") != 0 {
		t.Fatal("scoped caller enumerated other containers")
	}
	f.state.Tokens[0].Targets = nil
	f.save()
	p := plan("start_all", 200)["id"].(string)
	engine.Seed(second, "running")
	apply("start_all", p, "stale-set", 409)
	if engine.Calls("start") != 0 {
		t.Fatal("stale membership dispatched")
	}
	engine.Seed(second, "exited")
	for _, tc := range []struct{ verb, state string }{{"start", "running"}, {"pause", "paused"}, {"unpause", "running"}, {"stop", "exited"}} {
		op := tc.verb + "_all"
		p := plan(op, 200)["id"].(string)
		out := apply(op, p, op, 200)
		if out["status"] != "succeeded" || len(out["results"].([]any)) != 2 || engine.State(first) != tc.state || engine.State(second) != tc.state {
			t.Fatal(op, out)
		}
		apply(op, p, op, 200)
		if engine.Calls(tc.verb) != 2 {
			t.Fatal("repeated batch", op)
		}
	}
}
