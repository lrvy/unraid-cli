package server

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/runs"
	"github.com/lrvy/unraid-cli/internal/sim"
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

// The collection's own inventory reads still succeed. Interrupt the gateway's
// per-member version check, before it can record the next handoff.
type interruptBeforeMember struct {
	*adapters.Docker
	target string
}

func (d interruptBeforeMember) Inspect(ctx context.Context, id string) (adapters.Container, error) {
	if id == d.target {
		panic("lost process before handoff")
	}
	return d.Docker.Inspect(ctx, id)
}

func TestDockerCollectionRecovery(t *testing.T) {
	const key = "interrupted"
	pre, apply := paths("docker.containers.stop_all")
	for _, tc := range []struct {
		name, before string
		saved        int
		live, final  string
		changed      bool
	}{
		{"before-first", first, 0, "pending", "unknown", false},
		{"between-rows", second, 1, "running", "partial", false},
		{"after-last", "", 2, "running", "succeeded", false},
		{"retry-changed-inventory", second, 1, "running", "partial", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			engine := sim.StartEngine(t)
			engine.Seed(first, "running")
			engine.Seed(second, "running")
			docker := adapters.NewDocker(engine.SocketPath())
			f.s.Docker = interruptBeforeMember{docker, tc.before}
			plan := check(t, f.req("POST", pre, f.admin, "", M{"action": "stop_all", "input": M{}}), 200)
			body := M{"plan": plan["id"], "input": M{}}
			id := runs.ID("operator", key)
			if tc.before != "" {
				check(t, f.req("POST", apply, f.admin, key, body), 500)
			} else {
				// The current writer saves the last row and status together.
				// Model a receipt where only the terminal status was lost.
				check(t, f.req("POST", apply, f.admin, key, body), 200)
				rec, err := f.s.runs.Get(id)
				if err != nil {
					t.Fatal(err)
				}
				rec.Status = "running"
				if err := f.s.runs.Save(rec); err != nil {
					t.Fatal(err)
				}
			}
			if tc.changed {
				engine.Seed(second, "exited")
				engine.Seed(fmt.Sprintf("%064x", 3), "running")
			}
			lists, inspections := engine.Calls("list"), engine.Calls("inspect")
			f.restart()
			f.s.Docker = docker
			lookup := func() M { return check(t, f.req("GET", "/runs/by-request/"+key, f.admin, "", nil), 200) }
			retry := func() M { return check(t, f.req("POST", apply, f.admin, key, body), 200) }

			// A live writer with the same checkpoint must be left alone.
			lease, err := f.s.runs.TryLease(id)
			if err != nil || lease == nil {
				t.Fatalf("cannot hold run lease: %v", err)
			}
			live := lookup()
			lease.Close()
			prior := live["results"].([]any)
			if live["status"] != tc.live || len(prior) != tc.saved || live["dispatching"] != nil || live["policy_version"] != plan["policy_version"] {
				t.Fatalf("wrong checkpoint under lease: %v", live)
			}

			// In the changed-inventory case, POST itself must do the recovery.
			recoverRun := lookup
			if tc.changed {
				recoverRun = retry
			}
			got := recoverRun()
			members := []any{first, second}
			if !reflect.DeepEqual(got["targets"], []any{"*"}) || !reflect.DeepEqual(got["members"], members) {
				t.Fatalf("recovery changed the selector or members: %v", got)
			}
			want := slices.Clone(prior)
			for _, target := range members[tc.saved:] {
				want = append(want, M{"target": target, "status": "unknown", "not_started": true})
			}
			if got["status"] != tc.final || !reflect.DeepEqual(got["results"], want) {
				t.Fatalf("got %v, want %s with results %v", got, tc.final, want)
			}
			rec, err := f.s.runs.Get(id)
			if err != nil || rec.Status != tc.final || !reflect.DeepEqual(retry(), got) || !reflect.DeepEqual(lookup(), got) {
				t.Fatalf("recovery was not durable: %s, %v", rec.Status, err)
			}
			if engine.Calls("stop") != tc.saved || engine.Calls("list") != lists || engine.Calls("inspect") != inspections {
				t.Fatalf("recovery consulted Docker or redispatched: %d stops, want %d", engine.Calls("stop"), tc.saved)
			}
		})
	}
}

func TestDockerLegacyCollectionRecovery(t *testing.T) {
	f := setup(t)
	// Older agents saved neither the expansion nor the handoff. A single
	// completed ID does not account for the wildcard, despite equal lengths.
	rec := runs.Run{
		ID: runs.ID("operator", "legacy"), Owner: "operator", RequestID: "legacy",
		Action: "docker.containers.stop_all", Targets: []string{"*"}, Status: "running",
		Results: []runs.Result{{Target: first, Status: "succeeded", Evidence: adapters.Container{ID: first, State: "exited", Version: "1"}}},
	}
	if err := f.s.runs.Save(rec); err != nil {
		t.Fatal(err)
	}
	f.restart()
	got := check(t, f.req("GET", "/runs/"+rec.ID, f.admin, "", nil), 200)
	rows := got["results"].([]any)
	if got["status"] != "partial" || len(rows) != 2 || rows[0].(M)["target"] != first ||
		!reflect.DeepEqual(rows[1], M{"target": "*", "status": "unknown"}) {
		t.Fatalf("legacy receipt lost evidence or assumed full coverage: %v", got)
	}
}

func TestDockerCollectionSizeLimits(t *testing.T) {
	f := setup(t)
	engine := sim.StartEngine(t)
	f.s.Docker = adapters.NewDocker(engine.SocketPath())
	ids := make([]any, 3000)
	for i := range ids {
		ids[i] = fmt.Sprintf("%064x", i+1)
	}
	check(t, f.req("POST", life+"plans", f.admin, "", M{"action": "stop", "input": M{"targets": ids}}), 422)
	if engine.Calls("inspect") != 0 {
		t.Fatal("oversized explicit batch reached Docker")
	}

	ids = ids[:70]
	for _, id := range ids {
		engine.Seed(id.(string), "running")
	}
	checkRun := func(verb string, run M) {
		t.Helper()
		rows := run["results"].([]any)
		if run["status"] != "succeeded" || len(rows) != len(ids) || engine.Calls(verb) != len(ids) {
			t.Fatalf("%s: %v, %d results, %d calls", verb, run["status"], len(rows), engine.Calls(verb))
		}
		for i, id := range ids {
			if rows[i].(M)["target"] != id || rows[i].(M)["status"] != "succeeded" {
				t.Fatalf("%s result %d: %v", verb, i, rows[i])
			}
		}
	}
	pre, apply := paths("docker.containers.stop_all")
	plan := check(t, f.req("POST", pre, f.admin, "", M{"action": "stop_all", "input": M{}}), 200)
	all := check(t, f.req("POST", apply, f.admin, "all", M{"plan": plan["id"], "input": M{}}), 200)
	if !reflect.DeepEqual(all["targets"], []any{"*"}) || !reflect.DeepEqual(all["members"], ids) {
		t.Fatal("wildcard receipt lost its selector or ordered members")
	}
	checkRun("stop", all)

	// An explicit list also exercises the input and receipt targets limits.
	input := M{"targets": ids}
	explicit := check(t, f.call("start", f.plan("start", input), "explicit", input), 200)
	if !reflect.DeepEqual(explicit["targets"], ids) {
		t.Fatal("explicit receipt lost targets")
	}
	checkRun("start", explicit)
}
