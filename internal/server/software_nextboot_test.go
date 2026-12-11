package server

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

func init() {
	domainWorkflowTests["software.plugin.download"] = func(t *testing.T) {
		f := setupDomains(t)
		const action = "software.plugin.download"
		input := M{"target": "sample", "target_version": "7.4.2"}
		pre, apply := paths(action)
		f.model.Installed["sample"] = true
		f.state.Tokens[0].Targets = []string{"plugin:sibling"}
		f.save()
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": input}), 403)
		f.state.Tokens[0].Targets = []string{"plugin:sample"}
		f.save()
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": M{"target": "sample", "target_version": "force"}}), 422)
		plan := f.domainPlan(action, input)
		f.model.Versions["plugin:sample"] = "new-registration"
		check(t, f.req("POST", apply, f.admin, "stale", M{"input": input, "plan": plan}), 409)
		if f.model.Calls["changePlugin"] != 0 {
			t.Fatal("stale download invoked manager")
		}
		plan = f.domainPlan(action, input)
		run := f.domainApply(action, input, plan, "nextboot")
		if run["status"] != "succeeded" || f.model.Nextboot["sample"].Version != "2" || f.model.Versions["plugin:sample"] != "new-registration" {
			t.Fatal(run)
		}
		if replay := f.domainApply(action, input, plan, "nextboot"); !reflect.DeepEqual(replay, run) || f.model.Calls["changePlugin"] != 1 {
			t.Fatal("repeat changed staged result", replay)
		}
	}
	domainWorkflowTests["software.plugins.nextboot.get"] = func(t *testing.T) {
		f := setupDomains(t)
		_, route := paths("software.plugins.nextboot.get")
		f.model.Nextboot = map[string]adapters.NextbootPlugin{"sample": {ID: "sample", Version: "3", SHA256: strings.Repeat("f", 64)}, "sibling": {ID: "sibling", Version: "9", SHA256: strings.Repeat("e", 64)}}
		f.state.Tokens[0].Targets = []string{"plugin:sample"}
		f.save()
		check(t, f.req("POST", route, f.admin, "", M{"input": M{"target": "sibling"}}), 403)
		got := check(t, f.req("POST", route, f.admin, "", M{"input": M{"target": "sample"}}), 200)
		rows := got["items"].([]any)
		if len(rows) != 1 || rows[0].(M)["id"] != "sample" || rows[0].(M)["version"] != "3" {
			t.Fatal(got)
		}
	}
}
