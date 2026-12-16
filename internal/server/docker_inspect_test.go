package server

import (
	"encoding/json/v2"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/sim"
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

const dockerInspectPath = "/workflows/docker.container/actions/inspect"

func TestDockerInspectSummary(t *testing.T) {
	f := setup(t)
	eng := sim.StartEngine(t)
	eng.Seed(first, "running")
	eng.Seed(second, "exited")
	f.s.Docker = adapters.NewDocker(eng.SocketPath())
	f.state.Tokens[0].Targets = []string{first}
	f.save()
	read := func(id string, code int) M {
		return check(t, f.req("POST", dockerInspectPath, f.admin, "", M{"input": M{"target": id}}), code)
	}
	read(second, 403)
	if eng.Calls("inspect") != 0 {
		t.Fatal("inspected outside grant")
	}
	summary := read(first, 200)
	a, ok := catalog.Find("docker.container", "inspect")
	if !ok || !a.Output.Valid(summary) || summary["Id"] != first || summary["State"].(M)["Status"] != "running" {
		t.Fatal("invalid container summary")
	}
	summary["Config"] = M{}
	if a.Output.Valid(summary) {
		t.Fatal("inspect schema accepts native configuration")
	}
	delete(summary, "Config")
	summary["State"].(M)["Error"] = "private diagnostic"
	if a.Output.Valid(summary) {
		t.Fatal("inspect schema accepts unlisted state fields")
	}
}

func TestDockerInspectSecrets(t *testing.T) {
	var logs strings.Builder
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)

	state := M{
		"Status": "running", "Running": true, "Paused": false, "Restarting": false,
		"StartedAt": "2026-01-02T03:04:05Z", "FinishedAt": "0001-01-01T00:00:00Z",
	}
	want := M{
		"Id": first, "Name": "/demo", "Image": "sha256:" + second, "State": state,
		"Created": "2026-01-01T00:00:00Z", "Platform": "linux/amd64",
	}
	native := maps.Clone(want)
	native["State"] = maps.Clone(state)
	native["State"].(M)["Error"] = "SECRET_SENTINEL_ERROR"
	native["Config"] = M{
		"Env": []string{"TOKEN=SECRET_SENTINEL_ENV"}, "Labels": M{"private": "SECRET_SENTINEL_LABEL"},
		"Cmd": []string{"run", "SECRET_SENTINEL_CMD"},
	}
	native["Args"] = []string{"SECRET_SENTINEL_ARG"}
	native["Mounts"] = []M{{"Source": "SECRET_SENTINEL_MOUNT"}}
	native["HostConfig"] = M{"Binds": []string{"SECRET_SENTINEL_BIND"}}
	native["NetworkSettings"] = M{"IPAddress": "SECRET_SENTINEL_NETWORK"}
	doc, err := json.Marshal(native)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := newGatewayDocker(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /containers/" + first + "/json", "GET /containers/" + second + "/json":
			// Even the second target returns the first container's document.
			w.Write(doc)
		case "POST /containers/" + first + "/start":
			w.WriteHeader(http.StatusNotModified) // already running
		default:
			http.NotFound(w, r)
		}
	})
	f := newDockerGatewayHarness(t, d, first, second)
	safe := func(w *httptest.ResponseRecorder, code int) M {
		t.Helper()
		if strings.Contains(w.Body.String(), "SECRET_SENTINEL_") {
			t.Fatal("native secret in response")
		}
		return check(t, w, code)
	}
	in := M{"target": first}
	summary := safe(f.req("POST", dockerInspectPath, f.admin, "inspect", M{"input": in}), 200)
	if !reflect.DeepEqual(summary, want) {
		t.Fatal("inspect response differs from the allowlist")
	}
	safe(f.req("POST", dockerInspectPath, f.admin, "", M{"input": M{"target": second}}), 502)

	session := f.mcpInit(f.admin)
	rpc := safe(f.mcpRequest("POST", f.admin, session, M{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": M{"name": "unraid_docker_container_inspect", "arguments": in},
	}), 200)
	result := rpc["result"].(M)
	var text M
	if result["isError"] != false || !reflect.DeepEqual(result["structuredContent"], want) ||
		json.Unmarshal([]byte(result["content"].([]any)[0].(M)["text"].(string)), &text) != nil || !reflect.DeepEqual(text, want) {
		t.Fatal("MCP did not return the same summary in both representations")
	}

	// Reads don't create receipts. Lifecycle writes inspect the same native data.
	safe(f.req("GET", "/runs/by-request/inspect", f.admin, "", nil), 404)
	receipt := safe(f.call("start", f.plan("start", in), "start", in), 200)
	stored := safe(f.req("GET", "/runs/by-request/start", f.admin, "", nil), 200)
	if receipt["status"] != "succeeded" || !reflect.DeepEqual(stored, receipt) {
		t.Fatal("missing lifecycle readback receipt")
	}
	if strings.Contains(logs.String(), "SECRET_SENTINEL_") {
		t.Fatal("native secret in logs")
	}
}
