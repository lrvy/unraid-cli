package server

import (
	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/sim"
	"testing"
)

func TestDockerStartRestartReadback(t *testing.T) {
	f := setup(t)
	eng := sim.StartEngine(t)
	eng.Seed(first, "exited")
	eng.Seed(second, "running")
	f.s.Docker = adapters.NewDocker(eng.SocketPath())
	var started string
	for _, verb := range []string{"start", "restart"} {
		in := M{"target": first}
		plan := f.plan(verb, in)
		receipt := check(t, f.call(verb, plan, verb, in), 200)
		ev := receipt["results"].([]any)[0].(M)["evidence"].(M)
		if receipt["status"] != "succeeded" || ev["id"] != first || ev["state"] != "running" || ev["started_at"] == "" || ev["started_at"] == started || eng.State(second) != "running" {
			t.Fatal(verb, receipt)
		}
		started = ev["started_at"].(string)
		check(t, f.call(verb, plan, verb, in), 200)
		if eng.Calls(verb) != 1 {
			t.Fatal("duplicate dispatch")
		}
	}
}
func TestDockerInspectDocument(t *testing.T) {
	f := setup(t)
	eng := sim.StartEngine(t)
	eng.Seed(first, "running")
	eng.Seed(second, "exited")
	f.s.Docker = adapters.NewDocker(eng.SocketPath())
	f.state.Tokens[0].Targets = []string{first}
	f.save()
	const path = "/workflows/docker.container/actions/inspect"
	read := func(id string, code int) M {
		return check(t, f.req("POST", path, f.admin, "", M{"input": M{"target": id}}), code)
	}
	read(second, 403)
	if eng.Calls("inspect") != 0 {
		t.Fatal("inspected outside grant")
	}
	raw := read(first, 200)
	if raw["Id"] != first || raw["State"].(M)["Status"] != "running" || raw["Config"] == nil {
		t.Fatal("native inspect document incomplete")
	}
}
