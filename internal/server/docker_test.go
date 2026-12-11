package server

import (
	"reflect"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/sim"
)

func TestDockerPauseWorkflow(t *testing.T) {
	f := setup(t)
	engine := sim.StartEngine(t)
	engine.Seed(first, "running")
	engine.Seed(second, "running")
	f.s.Docker = adapters.NewDocker(engine.SocketPath())
	f.state.Tokens[0].Targets = []string{first}
	f.save()
	in := M{"target": first}
	var started string
	for _, tc := range []struct{ verb, state string }{{"pause", "paused"}, {"unpause", "running"}} {
		batch := M{"targets": []string{first, second}}
		n := engine.Calls("inspect")
		check(t, f.req("POST", life+"plans", f.admin, "", M{"action": tc.verb, "input": batch}), 403)
		check(t, f.call(tc.verb, "irrelevant", "denied", batch), 403)
		check(t, f.req("POST", life+"actions/"+tc.verb, f.reader, "denied", M{"input": in}), 403)
		if engine.Calls("inspect") != n || engine.Calls(tc.verb) != 0 {
			t.Fatal("denied request reached Engine")
		}
		plan := f.plan(tc.verb, in)
		got := check(t, f.call(tc.verb, plan, tc.verb, in), 200)
		row := got["results"].([]any)[0].(M)
		evidence := row["evidence"].(M)
		if got["status"] != "succeeded" || evidence["id"] != first || evidence["state"] != tc.state || evidence["version"] == "" {
			t.Fatalf("invalid %s evidence: %v", tc.verb, got)
		}
		if retry := check(t, f.call(tc.verb, plan, tc.verb, in), 200); !reflect.DeepEqual(got, retry) || engine.Calls(tc.verb) != 1 {
			t.Fatal("retry changed the receipt or repeated the native call")
		}
		if started != "" && evidence["started_at"] != started {
			t.Fatal("unpause restarted the container")
		}
		started = evidence["started_at"].(string)
		check(t, f.req("POST", life+"plans", f.admin, "", M{"action": tc.verb, "input": in}), 409)
		if engine.State(second) != "running" {
			t.Fatal("another container was changed")
		}
	}
}

func TestDockerContainerObservations(t *testing.T) {
	f := setup(t)
	engine := sim.StartEngine(t)
	engine.Seed(first, "running")
	engine.Seed(second, "running")
	engine.SetObservations(first, sim.DockerObservations{
		Logs:     []sim.DockerLogLine{{Text: "old\n"}, {Text: "new\n"}, {Stderr: true, Text: "error\n"}},
		CPUUsage: 4321, MemoryUsage: 456, MemoryLimit: 4096, NetworkRx: 13, NetworkTx: 17,
		WritableBytes: 124, RootFSBytes: 16384,
	})
	f.s.Docker = adapters.NewDocker(engine.SocketPath())
	f.state.Tokens[1].Targets = []string{first}
	f.state.Tokens[1].Actions = []string{"docker.container.logs.get", "docker.container.stats.get", "docker.container.size.get"}
	f.save()
	call := func(action string, in M, want int) M {
		t.Helper()
		return check(t, f.req("POST", "/workflows/docker.container."+action+"/actions/get", f.reader, "", M{"input": in}), want)
	}
	for _, name := range []string{"logs", "stats", "size"} {
		call(name, M{"target": second}, 403)
		call(name, M{"target": first[:12]}, 422)
		if engine.Calls(name) != 0 || engine.Calls("inspect") != 0 {
			t.Fatal("invalid or out-of-scope read reached Engine")
		}
	}
	call("logs", M{"target": first, "tail": 1001}, 422)
	logs := call("logs", M{"target": first, "tail": 2}, 200)
	if logs["id"] != first || logs["stdout"] != "new\n" || logs["stderr"] != "error\n" || logs["truncated"] != false {
		t.Fatalf("logs: %v", logs)
	}
	stats := call("stats", M{"target": first}, 200)
	if stats["id"] != first || stats["cpu_usage_ns"] != float64(4321) || stats["memory_usage_bytes"] != float64(456) || stats["network_rx_bytes"] != float64(13) || stats["network_tx_bytes"] != float64(17) {
		t.Fatalf("stats: %v", stats)
	}
	size := call("size", M{"target": first}, 200)
	if size["id"] != first || size["writable_bytes"] != float64(124) || size["root_fs_bytes"] != float64(16384) {
		t.Fatalf("size: %v", size)
	}
	engine.Seed(first, "exited")
	call("stats", M{"target": first}, 502)
}

func TestDockerRemoveWorkflow(t *testing.T) {
	f := setup(t)
	engine := sim.StartEngine(t)
	engine.Seed(first, "running")
	engine.Seed(second, "running")
	f.s.Docker = adapters.NewDocker(engine.SocketPath())
	const path = "/workflows/docker.container/"
	plan := func(id string, want int) M {
		return check(t, f.req("POST", path+"plans", f.admin, "", M{"action": "remove", "input": M{"target": id}}), want)
	}
	apply := func(p string, want int) M {
		return check(t, f.req("POST", path+"actions/remove", f.admin, "remove", M{"input": M{"target": first}, "plan": p}), want)
	}
	f.state.Tokens[0].Targets = []string{first}
	f.save()
	plan(second, 403)
	if engine.Calls("inspect") != 0 || engine.Calls("remove") != 0 {
		t.Fatal("scope denial reached Engine")
	}
	plan(first, 409)
	engine.Seed(first, "exited")
	p := plan(first, 200)["id"].(string)
	engine.Seed(first, "running")
	apply(p, 409)
	if engine.Calls("remove") != 0 {
		t.Fatal("stale remove plan reached Engine")
	}
	engine.Seed(first, "exited")
	p = plan(first, 200)["id"].(string)
	got := apply(p, 200)
	evidence := got["results"].([]any)[0].(M)["evidence"].(M)
	if got["status"] != "succeeded" || evidence["id"] != first || evidence["absent"] != true || engine.State(first) != "" || engine.State(second) != "running" {
		t.Fatalf("remove: %v", got)
	}
	if retry := apply(p, 200); !reflect.DeepEqual(retry, got) || engine.Calls("remove") != 1 {
		t.Fatal("non-idempotent removal")
	}
}
