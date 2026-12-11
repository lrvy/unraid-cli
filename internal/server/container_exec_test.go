package server

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/config"
)

type recordingContainerExec struct {
	adapters.DockerAPI
	targets []string
	argv    [][]string
	result  adapters.ExecResult
}

func (e *recordingContainerExec) RunContainer(_ context.Context, id string, argv []string, _ time.Duration, rules [][]string) (adapters.ExecResult, error) {
	if !reflect.DeepEqual(rules, [][]string{argv}) {
		return adapters.ExecResult{}, adapters.ErrNotApplied
	}
	e.targets = append(e.targets, id)
	e.argv = append(e.argv, argv)
	return e.result, nil
}

func TestA5ContainerScopeAndReceipts(t *testing.T) {
	f := setup(t)
	const id = "docker.container.exec"
	planPath, applyPath := paths(id)
	engine := &recordingContainerExec{DockerAPI: f.docker}
	f.s.Docker = engine
	argv := []string{"/usr/bin/printf", "%s", "one argument"}
	in := M{"target": first, "argv": argv, "timeout": 3}
	request := M{"action": id, "input": in}
	plan := func(expected int) M { return check(t, f.req("POST", planPath, f.admin, "", request), expected) }
	in["argv"] = []string{}
	plan(422)
	in["argv"] = argv
	f.state.Allowlist = [][]string{argv}
	f.save()
	plan(403)
	f.state.ContainerAllowlist = map[string][][]string{first: {argv}}
	f.state.Tokens[0].Actions = []string{"system.exec.host"}
	f.save()
	plan(403)
	f.state.Tokens[0].Actions = []string{id}
	f.state.Tokens[0].Targets = []string{second}
	f.save()
	plan(403)
	f.state.Tokens[0].Targets = []string{first}
	f.state.Mode = config.RO
	f.save()
	plan(403)
	f.state.Mode = config.RW
	f.save()
	in["target"] = second
	plan(403)
	in["target"] = first
	in["argv"] = []string{"/usr/bin/printf", "different"}
	plan(403)
	in["argv"] = argv
	if len(engine.targets) != 0 || f.docker.Inspections != 0 || len(f.exec.Calls) != 0 {
		t.Fatal("denied command reached a backend")
	}
	zero, seven := 0, 7
	for _, tc := range []struct {
		status string
		result adapters.ExecResult
	}{
		{"succeeded", adapters.ExecResult{ExitCode: &zero, Stdout: "ok"}},
		{"failed", adapters.ExecResult{ExitCode: &seven, Stderr: "error"}},
		{"failed", adapters.ExecResult{Timeout: true}},
		{"succeeded", adapters.ExecResult{ExitCode: &zero, Truncated: true}},
	} {
		engine.result = tc.result
		p := plan(200)["id"].(string)
		body := M{"input": in, "plan": p}
		res := check(t, f.req("POST", applyPath, f.admin, p, body), 200)
		row := res["results"].([]any)[0].(M)
		ev := row["evidence"].(M)
		if row["target"] != first || res["status"] != tc.status || ev["stdout"] != tc.result.Stdout || ev["stderr"] != tc.result.Stderr || ev["truncated"] != tc.result.Truncated || ev["timeout"] != tc.result.Timeout {
			t.Fatal("unexpected command receipt")
		}
		if tc.result.Timeout && (ev["timeout_reason"] == nil || ev["exit_code"] != nil) {
			t.Fatal("wrong timeout evidence")
		}
		if tc.result.ExitCode != nil && ev["exit_code"] != float64(*tc.result.ExitCode) {
			t.Fatal("missing observed exit code")
		}
		retry := check(t, f.req("POST", applyPath, f.admin, p, body), 200)
		if !reflect.DeepEqual(res, retry) {
			t.Fatal("retry changed command receipt")
		}
	}
	if len(engine.targets) != 4 || len(f.exec.Calls) != 0 {
		t.Fatal("command routed to the wrong target")
	}
	f.state.Allowlist = nil
	f.state.Tokens[0].Actions = nil
	f.state.Tokens[0].Targets = nil
	f.save()
	check(t, f.req("POST", "/workflows/system.exec/actions/host", f.admin, "wrong", M{"input": M{"argv": argv}}), 403)
	if len(f.exec.Calls) != 0 {
		t.Fatal("container approval authorized host execution")
	}
}
