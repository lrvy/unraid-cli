package server

import (
	"github.com/lrvy/unraid-cli/internal/catalog"
	"testing"
)

func init() {
	for _, action := range []string{catalog.FSCheckStart, catalog.FSCheckCancel} {
		domainWorkflowTests[action] = func(t *testing.T) { testDiskFSCheckHTTP(t, action) }
	}
}
func TestDiskFSCheckHTTP(t *testing.T) {
	for _, a := range []string{catalog.FSCheckStart, catalog.FSCheckCancel} {
		t.Run(a, func(t *testing.T) { testDiskFSCheckHTTP(t, a) })
	}
}
func testDiskFSCheckHTTP(t *testing.T, action string) {
	f := setupDomains(t)
	key, id := "disk:serial-1", "serial-1"
	f.model.ArrayState["startMode"] = "Maintenance"
	f.model.ArrayState["mdState"] = "STARTED"
	input := M{"target": id}
	if action == catalog.FSCheckStart {
		input["mode"] = "check"
	} else {
		f.model.Tasks["fscheck:"+id] = "original-check"
	}
	planPath, applyPath := paths(action)
	body := M{"action": action, "input": input}
	check(t, f.req("POST", planPath, f.reader, "", body), 403)
	f.state.Tokens[0].Actions = []string{action}
	f.state.Tokens[0].Targets = []string{"disk:other"}
	f.save()
	check(t, f.req("POST", planPath, f.admin, "", body), 403)
	f.state.Tokens[0].Targets = []string{key}
	f.save()
	check(t, f.req("POST", planPath, f.admin, "", M{"action": action, "input": M{"target": id, "mode": "-L"}}), 422)
	if len(f.model.Calls) != 0 {
		t.Fatal("invalid call reached adapter")
	}
	stale := f.domainPlan(action, input)
	checkDiskAdminPlan(t, f, stale, key)
	f.model.Versions[key] = "disk-generation-two"
	check(t, f.req("POST", applyPath, f.admin, "stale", M{"input": input, "plan": stale}), 409)
	p := f.domainPlan(action, input)
	r := f.domainApply(action, input, p, "fscheck-request")
	want := "running"
	if action == catalog.FSCheckCancel {
		want = "succeeded"
	}
	ev := adminReceipt(t, r, key, want)
	if ev["ref"] != r["id"] || ev["values"].(M)["disk_id"] != id || f.model.Calls[action] != 1 {
		t.Fatal("missing evidence", r)
	}
	if action == catalog.FSCheckStart {
		f.model.Tasks["fscheck-result:"+r["id"].(string)] = "succeeded"
	}
	got := check(t, f.req("GET", "/runs/by-request/fscheck-request", f.admin, "", nil), 200)
	if got["id"] != r["id"] || got["status"] != "succeeded" {
		t.Fatal("receipt not refreshed", got)
	}
	if repeat := f.domainApply(action, input, p, "fscheck-request"); repeat["id"] != r["id"] || f.model.Calls[action] != 1 {
		t.Fatal("repeat dispatched twice")
	}
}
