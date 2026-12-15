package server

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/config"
)

func TestPinRecreationGrantsAndReplay(t *testing.T) {
	f := setupDomains(t)
	const action = "hardware.cpu.pinning.update"
	const dockerUpdate = "docker.container.update"
	id := strings.Repeat("e", 64)
	const tmpl = "template:media"
	f.model.Versions[id] = "runtime"
	f.model.Versions[tmpl] = "template"
	in := M{"target": id, "template": "media", "recreate": true, "cpus": ""}
	planPath, applyPath := paths(action)
	request := M{"action": action, "input": in}
	recreationVisible := func(want bool) {
		t.Helper()
		out := check(t, f.req("GET", "/workflows/hardware.cpu.pinning", f.admin, "", nil), 200)
		action := out["actions"].([]any)[0].(M)
		props := action["input_schema"].(M)["properties"].(M)
		if (props["recreate"] != nil) != want || (props["template"] != nil) != want {
			t.Fatal("discovery offered incompatible pinning input")
		}
	}
	f.state.Tokens[0].Grants = []config.Grant{
		{Action: action, Targets: []string{id, tmpl}},
		{Action: dockerUpdate, Targets: []string{first}},
	}
	f.save()
	recreationVisible(false)
	check(t, f.req("POST", planPath, f.admin, "", request), 403)
	f.state.Tokens[0].Grants[1].Targets = []string{"container:" + id}
	f.save()
	recreationVisible(true)

	f.state.Tokens[0].Grants = nil
	f.state.Tokens[0].Actions = []string{action}
	f.state.Tokens[0].Targets = []string{id, tmpl}
	f.save()
	recreationVisible(false)
	check(t, f.req("POST", planPath, f.admin, "", request), 403)
	f.state.Tokens[0].Actions = []string{action, dockerUpdate}
	for _, targets := range [][]string{{id}, {tmpl}, {id, "template:other"}} {
		f.state.Tokens[0].Targets = targets
		f.save()
		check(t, f.req("POST", planPath, f.admin, "", request), 403)
	}
	f.state.Tokens[0].Targets = []string{id, tmpl}
	f.state.Domains["docker"] = config.RO
	f.save()
	check(t, f.req("POST", planPath, f.admin, "", request), 403)
	f.state.Domains["docker"] = config.RW
	f.save()
	recreationVisible(true)
	for _, bad := range []M{
		{"target": id, "recreate": true, "cpus": ""},
		{"target": id, "template": "media", "cpus": ""},
		{"target": id, "template": "media", "recreate": true, "cpus": "1"},
		{"target": "vm:" + vmID, "template": "media", "recreate": true, "cpus": ""},
	} {
		check(t, f.req("POST", planPath, f.admin, "", M{"action": action, "input": bad}), 422)
	}
	if len(f.model.Calls) != 0 {
		t.Fatal("denied request reached adapter")
	}
	plan := f.domainPlan(action, in)
	f.model.Versions[tmpl] = "concurrent-edit"
	check(t, f.req("POST", applyPath, f.admin, "stale", M{"input": in, "plan": plan}), 409)
	if f.model.Calls[action] != 0 {
		t.Fatal("stale template dispatched")
	}
	plan = f.domainPlan(action, in)
	run := f.domainApply(action, in, plan, "inherited-cpus")
	rows := run["results"].([]any)
	if run["status"] != "succeeded" || len(rows) != 2 || f.model.Calls[action] != 1 {
		t.Fatal("replacement failed", run)
	}
	for _, entry := range rows {
		row := entry.(M)
		ev := row["evidence"].(M)
		if row["status"] != "succeeded" || ev["target"] != id || ev["old_id"] != id || ev["new_id"] == id || ev["inherited"] != true || ev["effective_cpus"] == "" || ev["mounts_digest"] == "" || ev["siblings_digest"] == "" || ev["template_digest"] == "" {
			t.Fatal("replacement evidence", row)
		}
	}
	replay := f.domainApply(action, in, plan, "inherited-cpus")
	if f.model.Calls[action] != 1 || !reflect.DeepEqual(run["results"], replay["results"]) {
		t.Fatal("redispatched replacement")
	}
	f.state.Tokens[0].Actions = []string{action}
	f.save()
	check(t, f.req("GET", "/runs/by-request/inherited-cpus", f.admin, "", nil), 403)
}
