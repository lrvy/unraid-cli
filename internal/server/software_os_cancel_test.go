package server

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
)

func init() { domainWorkflowTests[catalog.OSCancel] = testSoftwareOSCancel }

func testSoftwareOSCancel(t *testing.T) {
	const action = catalog.OSCancel
	f := setupDomains(t)
	in := M{"from_version": "7.4.1", "to_version": "7.4.2"}
	pre, apply := paths(action)
	body := M{"action": action, "input": in}
	f.model.OS["installed"] = "7.4.1"
	f.model.OS["staged"] = "7.4.2"
	f.model.OS["boot_id"] = "74ead5d3-f18f-4e98-a11b-b93438c63bfe"
	f.model.OS["restored_sha256"] = strings.Repeat("b", 64)
	f.model.OS["registration_sha256"] = strings.Repeat("c", 64)
	f.state.Tokens[0].Actions = []string{"software.os_update.apply"}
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
	for _, bad := range []M{{}, {"from_version": "7.4.1"}, {"to_version": "7.4.2"}, {"from_version": "file:/boot", "to_version": "7.4.2"}, {"from_version": "7.4.1", "to_version": "7.4.2", "confirm_all_plugins": true}} {
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": bad}), 422)
	}
	if f.model.Calls["osCancelVersion"] != 0 {
		t.Fatal("denied scope reached native adapter")
	}
	plan := f.domainPlan(action, in)
	f.model.OS["registration_sha256"] = strings.Repeat("d", 64)
	check(t, f.req("POST", apply, f.admin, "stale-cancel", M{"plan": plan, "input": in}), 409)
	if f.model.Calls["cancelOS"] != 0 {
		t.Fatal("stale cancel was invoked")
	}
	plan = f.domainPlan(action, in)
	run := f.domainApply(action, in, plan, "cancel-release")
	if run["status"] != "succeeded" || f.model.OS["staged"] != "" || f.model.OS["installed"] != "7.4.1" {
		t.Fatal(run)
	}
	row := run["results"].([]any)[0].(M)
	evidence := row["evidence"].(M)
	want := M{"boot_id": f.model.OS["boot_id"], "from_version": "7.4.1", "to_version": "7.4.2", "restored_sha256": f.model.OS["restored_sha256"], "registration_sha256": f.model.OS["registration_sha256"]}
	if row["target"] != "host" || !reflect.DeepEqual(evidence["values"], want) || !catalog.OSCancelEvidence().Valid(evidence) {
		t.Fatal(row)
	}
	f.restart()
	if got := check(t, f.req("GET", "/runs/by-request/cancel-release", f.admin, "", nil), 200); !reflect.DeepEqual(got, run) {
		t.Fatal("receipt changed after restart")
	}
	if !reflect.DeepEqual(f.domainApply(action, in, plan, "cancel-release"), run) {
		t.Fatal("replay did not preserve the original cancellation")
	}
}
