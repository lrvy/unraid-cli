package server

import (
	"maps"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func init() {
	domainWorkflowTests["storage.mover.run"] = testMoverRun
	domainWorkflowTests["storage.mover.settings.update"] = testMoverSettings
	domainWorkflowTests["storage.newperms.apply"] = testNewPerms
}

func testMoverRun(t *testing.T) {
	f := setupDomains(t)
	const action = "storage.mover.run"
	pre, apply := paths(action)
	body := M{"action": action, "input": M{}}
	f.state.Tokens[0].Targets = []string{"share:media"}
	f.save()
	check(t, f.req("POST", pre, f.admin, "", body), 403)
	if len(f.model.Calls) != 0 {
		t.Fatal("share grant reached host backend")
	}
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": M{"target": "media"}}), 422)
	plan := f.domainPlan(action, M{})
	f.model.ArrayState["shareMoverActive"] = "yes"
	check(t, f.req("POST", apply, f.admin, "stale", M{"plan": plan, "input": M{}}), 409)
	if f.model.Calls[action] != 0 {
		t.Fatal("started while busy")
	}
	f.model.ArrayState["shareMoverActive"] = "no"
	plan = f.domainPlan(action, M{})
	run := f.domainApply(action, M{}, plan, "mover")
	if run["status"] != "running" {
		t.Fatalf("mover status %v", run["status"])
	}
	id := run["id"].(string)
	f.model.Tasks[id] = "succeeded"
	a := f.s.Adapters
	f.restart()
	f.s.Adapters = a
	out := check(t, f.req("GET", "/runs/by-request/mover", f.admin, "", nil), 200)
	if out["status"] != "succeeded" || out["id"] != id || f.model.Calls[action] != 1 {
		t.Fatal("lost completed native mover task")
	}
	retry := f.domainApply(action, M{}, plan, "mover")
	if retry["id"] != id || retry["status"] != "succeeded" || f.model.Calls[action] != 1 {
		t.Fatal("replayed native mover")
	}
}

func testMoverSettings(t *testing.T) {
	f := setupDomains(t)
	const action = "storage.mover.settings.update"
	f.model.ArrayState["shareMoverSchedule"] = "0 3 * * *"
	f.model.ArrayState["shareMoverLogging"] = "no"
	f.model.ArrayState["shareMoverProgress"] = "no"
	in := M{"schedule": "15 3 * * 1", "logging": "yes", "progress": "yes"}
	ev := exerciseShareChange(t, f, action, "host", in)
	for k, v := range map[string]string{"shareMoverSchedule": "15 3 * * 1", "shareMoverLogging": "yes", "shareMoverProgress": "yes"} {
		if f.model.ArrayState[k] != v || ev["values"].(M)[k] != v {
			t.Fatalf("%s not applied", k)
		}
	}
}

func testNewPerms(t *testing.T) {
	f := setupDomains(t)
	f.model.ArrayState["fsState"] = "Started"
	const action = "storage.newperms.apply"
	other := maps.Clone(f.model.Configs["backup"])
	ev := exerciseShareChange(t, f, action, "share:media", M{"target": "media", "confirm": true})
	values := ev["values"].(M)
	if values["uid"] != "99" || values["gid"] != "100" || values["files"] != "1" || values["directories"] != "1" || values["state"] != "verified" || !maps.Equal(f.model.Configs["backup"], other) {
		t.Fatal("permission readback mismatch")
	}
}

func TestMoverScheduleInput(t *testing.T) {
	for _, s := range []string{"disabled", "0 */2 * * *", "55 23 * * *", "5 1 * * 6", "0 2 31 * *"} {
		if !catalog.ValidMoverSchedule(s) {
			t.Fatalf("schedule rejected %q", s)
		}
	}
	for _, s := range []string{"", "* * * * *", "3 2 * * *", "5 */5 * * *", "10 25 * * 7", "10 2 3 * 1", "0 2 * * * /bin/true", "0 2 * * *\nanything"} {
		if catalog.ValidMoverSchedule(s) {
			t.Fatalf("schedule accepted %q", s)
		}
	}
	f := setupDomains(t)
	for _, tc := range []struct {
		id    string
		input M
	}{{"storage.newperms.apply", M{"target": "media", "confirm": false}}, {"storage.mover.settings.update", M{"target": "host"}}, {"storage.mover.settings.update", M{"logging": "not-set"}}, {"storage.mover.run", M{"argv": []string{"anything"}}}} {
		p, _ := paths(tc.id)
		check(t, f.req("POST", p, f.admin, "", M{"action": tc.id, "input": tc.input}), 422)
	}
	if len(f.model.Calls) > 0 {
		t.Fatal("invalid input reached backend")
	}
}
