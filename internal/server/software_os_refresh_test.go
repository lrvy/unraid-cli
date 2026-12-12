package server

import (
	"reflect"
	"testing"

	"github.com/lrvy/unraid-cli/internal/config"
)

func init() {
	domainWorkflowTests["software.os_update.refresh"] = testSoftwareOSRefresh
}

func testSoftwareOSRefresh(t *testing.T) {
	const action = "software.os_update.refresh"
	f := setupDomains(t)
	f.model.OS["installed"] = "7.4.1"
	pre, apply := paths(action)
	body := M{"action": action, "input": M{}}

	// Neither a read-only release check grant nor a different target may contact the release service.
	f.state.Tokens[0].Actions = []string{"software.os_update.check"}
	f.save()
	check(t, f.req("POST", pre, f.admin, "", body), 403)
	f.state.Tokens[0].Actions = []string{action}
	f.state.Tokens[0].Targets = []string{"plugin:sample"}
	f.save()
	check(t, f.req("POST", pre, f.admin, "", body), 403)
	f.state.Tokens[0].Targets = []string{"host"}
	f.state.Mode = config.RO
	f.save()
	check(t, f.req("POST", pre, f.admin, "", body), 403)
	f.state.Mode = config.RW
	f.save()

	// The endpoint and credentials are selected by the stock check on the host.
	for _, in := range []M{{"url": "https://example.invalid"}, {"altUrl": "https://example.invalid"}, {"version": "7.4.1"}, {"update_exp": "unused"}} {
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 422)
	}
	plan := f.domainPlan(action, M{})
	f.model.Versions["host"] = "new-host-generation"
	check(t, f.req("POST", apply, f.admin, "stale-refresh", M{"plan": plan, "input": M{}}), 409)
	if f.model.Calls["refreshOS"] != 0 {
		t.Fatal("stale or denied refresh contacted the provider")
	}

	plan = f.domainPlan(action, M{})
	before := f.model.Versions["host"]
	run := f.domainApply(action, M{}, plan, "os-refresh")
	if run["status"] != "succeeded" || !reflect.DeepEqual(run["targets"], []any{"host"}) {
		t.Fatal(run)
	}
	rows := run["results"].([]any)
	if len(rows) != 1 || rows[0].(M)["status"] != "succeeded" || rows[0].(M)["target"] != "host" {
		t.Fatal(rows)
	}
	evidence := rows[0].(M)["evidence"].(M)
	want := M{"installed": "7.4.1", "report_current_version": "7.4.1", "report_branch": "stable", "report_version": "7.4.1",
		"report_available": "false", "report_eligible": "true", "report_status": "up_to_date"}
	if evidence["ref"] != "os-release:7.4.1:7.4.1" || !reflect.DeepEqual(evidence["values"], want) {
		t.Fatal(evidence)
	}
	got := check(t, f.req("GET", "/runs/by-request/os-refresh", f.admin, "", nil), 200)
	replayed := f.domainApply(action, M{}, plan, "os-refresh")
	if !reflect.DeepEqual(got, run) || !reflect.DeepEqual(replayed, run) || f.model.Calls["refreshOS"] != 1 {
		t.Fatal("receipt lookup or replay changed the result")
	}
	if f.model.Versions["host"] != before || f.model.Calls["osChange"] != 0 || f.model.OS["report_status"] != "up_to_date" {
		t.Fatal("refresh did not exclusively update the report")
	}

	// A verified stock error envelope is a failed refresh with a public receipt.
	f.model.Fail[action] = true
	plan = f.domainPlan(action, M{})
	failed := f.domainApply(action, M{}, plan, "failed-os-refresh")
	row := failed["results"].([]any)[0].(M)
	failure := row["evidence"].(M)
	failureValues := M{"installed": "7.4.1", "report_current_version": "7.4.1", "report_branch": "stable", "report_status": "failed"}
	if failed["status"] != "failed" || row["status"] != "failed" || row["target"] != "host" ||
		failure["ref"] != "os-release:7.4.1:failed" || !reflect.DeepEqual(failure["values"], failureValues) {
		t.Fatal(failed)
	}
	lookup := check(t, f.req("GET", "/runs/by-request/failed-os-refresh", f.admin, "", nil), 200)
	if !reflect.DeepEqual(lookup, failed) || !reflect.DeepEqual(f.domainApply(action, M{}, plan, "failed-os-refresh"), failed) || f.model.Calls["refreshOS"] != 2 {
		t.Fatal("failed refresh was redispatched or changed its evidence")
	}
}
