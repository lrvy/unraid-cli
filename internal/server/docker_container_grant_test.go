package server

import (
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/sim"
)

// A container grant may use the bare full ID or the "container:<id>" form.
// Both must expose the container actions in discovery and authorize dispatch.
func TestContainerPrefixedGrantDiscoveryAndDispatch(t *testing.T) {
	for i, grant := range []string{first, "container:" + first} {
		f := setup(t)
		tok := "tok-" + disk.ID()
		f.state.Tokens = append(f.state.Tokens, config.Token{
			ID: "scoped-" + disk.ID(), Hash: disk.Hash([]byte(tok)), Created: time.Now(),
			Actions: []string{"docker.lifecycle.stop", "docker.container.remove", "docker.container.inspect"},
			Targets: []string{grant},
		})
		f.save()
		doc := check(t, f.req("GET", "/openapi.json", tok, "", nil), 200)
		paths := doc["paths"].(M)
		for _, p := range []string{
			"/workflows/docker.lifecycle/actions/stop",
			"/workflows/docker.container/actions/remove",
			"/workflows/docker.container/actions/inspect",
		} {
			if paths[p] == nil {
				t.Errorf("grant=%q missing %s in discovery (%d paths)", grant, p, len(paths))
			}
		}
		input := M{"target": first}
		plan := check(t, f.req("POST", life+"plans", tok, "", M{"action": "stop", "input": input}), 200)
		receipt := check(t, f.req("POST", life+"actions/stop", tok, "key-"+disk.ID(), M{
			"plan": plan["id"], "input": input,
		}), 200)
		if receipt["status"] != "succeeded" {
			t.Errorf("case %d grant=%q stop receipt %v", i, grant, receipt)
		}
		check(t, f.req("POST", life+"plans", tok, "", M{"action": "stop", "input": M{"target": second}}), 403)
	}
}

// A container grant must not widen the token to other actions or containers.
func TestContainerPrefixedGrantScope(t *testing.T) {
	f := setup(t)
	eng := sim.StartEngine(t)
	eng.Seed(first, "running")
	eng.Seed(second, "exited")
	f.s.Docker = adapters.NewDocker(eng.SocketPath())
	tok := "tok-" + disk.ID()
	f.state.Tokens = append(f.state.Tokens, config.Token{
		ID: "scoped-" + disk.ID(), Hash: disk.Hash([]byte(tok)), Created: time.Now(),
		Actions: []string{"docker.container.inspect", "docker.lifecycle.stop"}, Targets: []string{"container:" + first},
	})
	f.save()
	doc := check(t, f.req("GET", "/openapi.json", tok, "", nil), 200)
	paths := doc["paths"].(M)
	if paths["/workflows/docker.container/actions/inspect"] == nil || paths["/workflows/docker.lifecycle/actions/stop"] == nil {
		t.Fatal("granted actions missing from discovery")
	}
	for _, p := range []string{"/workflows/docker.container/actions/remove", "/workflows/docker.container/actions/list"} {
		if paths[p] != nil {
			t.Fatalf("ungranted action exposed: %s", p)
		}
	}
	check(t, f.req("POST", "/workflows/docker.container/actions/inspect", tok, "", M{"input": M{"target": first}}), 200)
	check(t, f.req("POST", "/workflows/docker.container/actions/inspect", tok, "", M{"input": M{"target": second}}), 403)
	check(t, f.req("POST", life+"plans", tok, "", M{"action": "stop", "input": M{"target": second}}), 403)
}

func TestPairedGrantsDiscoveryAndDispatch(t *testing.T) {
	f := setup(t)
	f.state.Tokens[0].Grants = []config.Grant{
		{Action: "docker.inspect.get", Targets: []string{"container:" + first}},
		{Action: "docker.lifecycle.stop", Targets: []string{second}},
		// This action cannot borrow a container ID from either other grant.
		{Action: "docker.container.update_image", Targets: []string{"network:web"}},
	}
	f.save()
	const inspect = "/workflows/docker.inspect/actions/get"
	doc := check(t, f.req("GET", "/openapi.json", f.admin, "", nil), 200)
	paths := doc["paths"].(M)
	if paths[inspect] == nil || paths[life+"actions/stop"] == nil || paths["/workflows/docker.container/actions/update_image"] != nil {
		t.Fatal("OpenAPI used the union of grant targets")
	}
	session := f.mcpInit(f.admin)
	tools := f.mcpResult(f.admin, session, "tools/list", M{})["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("MCP advertised %d tools, want only inspect and stop", len(tools))
	}
	check(t, f.req("POST", inspect, f.admin, "", M{"input": M{"target": first}}), 200)
	check(t, f.req("POST", inspect, f.admin, "", M{"input": M{"target": second}}), 403)
	for _, input := range []M{{"target": first}, {"targets": []string{first, second}}} {
		check(t, f.req("POST", life+"plans", f.admin, "", M{"action": "stop", "input": input}), 403)
	}
	input := M{"target": second}
	plan := f.plan("stop", input)
	check(t, f.call("stop", plan, "paired-stop", input), 200)
	if f.docker.States[first].State != "running" || f.docker.States[second].State == "running" {
		t.Fatal("stop dispatched to the wrong container")
	}
}

func TestDockerGroupDiscoveryAndDispatch(t *testing.T) {
	f := setup(t)
	f.state.Tokens[0].Groups = []string{"docker:read"}
	f.state.ContainerAllowlist = map[string][][]string{second: {{"/bin/true"}}}
	f.save()
	const inspect = "/workflows/docker.inspect/actions/get"
	const info = "/workflows/system.info/actions/get"
	paths := check(t, f.req("GET", "/openapi.json", f.admin, "", nil), 200)["paths"].(M)
	if paths[inspect] == nil || paths[info] != nil || paths[life+"actions/stop"] != nil {
		t.Fatal("OpenAPI did not restrict discovery to Docker reads")
	}
	session := f.mcpInit(f.admin)
	tools := f.mcpResult(f.admin, session, "tools/list", M{})["tools"].([]any)
	if len(tools) == 0 {
		t.Fatal("MCP did not advertise Docker reads")
	}
	for _, entry := range tools {
		tool := entry.(M)
		if !strings.HasPrefix(tool["name"].(string), "unraid_docker_") || tool["annotations"].(M)["readOnlyHint"] != true {
			t.Errorf("unexpected tool for docker:read: %v", tool["name"])
		}
	}
	for _, id := range []string{first, second} {
		check(t, f.req("POST", inspect, f.admin, "", M{"input": M{"target": id}}), 200)
	}
	check(t, f.req("POST", info, f.admin, "", M{"input": M{}}), 403)
	input := M{"target": second}
	check(t, f.req("POST", life+"plans", f.admin, "", M{"action": "stop", "input": input}), 403)
	f.state.Tokens[0].Groups = []string{"docker:write"}
	f.save()
	check(t, f.call("stop", f.plan("stop", input), "group-stop", input), 200)
	command := M{"action": "exec", "input": M{"target": second, "argv": []string{"/bin/true"}}}
	check(t, f.req("POST", "/workflows/docker.container/plans", f.admin, "", command), 403)
	f.state.Tokens[0].Groups = []string{"docker:exec"}
	f.save()
	tools = f.mcpResult(f.admin, session, "tools/list", M{})["tools"].([]any)
	foundExec := false
	for _, entry := range tools {
		switch entry.(M)["name"] {
		case "unraid_docker_container_exec":
			foundExec = true
		case "unraid_docker_inspect_get", "unraid_docker_lifecycle_stop":
			t.Fatal("MCP retained grants after switching to just Exec")
		}
	}
	if !foundExec {
		t.Fatal("MCP did not advertise explicitly granted and allowlisted Exec")
	}
}
