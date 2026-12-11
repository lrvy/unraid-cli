package server

import (
	"strings"
	"testing"
)

func init() {
	domainWorkflowTests["software.plugins.inactive.get"] = func(t *testing.T) { testInactivePlugin(t, true) }
	domainWorkflowTests["software.plugin.inactive.delete"] = func(t *testing.T) { testInactivePlugin(t, false) }
}

func testInactivePlugin(t *testing.T, read bool) {
	f := setupDomains(t)
	id := "retired"
	digest := strings.Repeat("a", 64)
	f.model.Configs["archive:error"] = map[string]string{id: digest, "sibling": digest}
	f.model.Configs["archive:stale"] = map[string]string{id: digest}
	input := M{"target": id, "state": "error"}
	action := "software.plugin.inactive.delete"
	if read {
		action = "software.plugins.inactive.get"
	} else {
		input["sha256"] = digest
		input["confirm"] = true
	}
	pre, apply := paths(action)
	location := pre
	body := M{"input": input, "action": action}
	if read {
		location = apply
		delete(body, "action")
	}
	f.state.Tokens[0].Targets = []string{"plugin:sibling"}
	f.save()
	check(t, f.req("POST", location, f.admin, "", body), 403)
	f.state.Tokens[0].Targets = []string{"plugin:" + id}
	f.save()
	if read {
		out := check(t, f.req("POST", apply, f.admin, "", body), 200)
		items := out["items"].([]any)
		if len(items) != 1 || items[0].(M)["id"] != id || items[0].(M)["state"] != "error" || items[0].(M)["sha256"] != digest {
			t.Fatal(out)
		}
		return
	}
	plan := f.domainPlan(action, input)
	f.model.Configs["archive:error"][id] = strings.Repeat("b", 64)
	check(t, f.req("POST", apply, f.admin, "stale", M{"plan": plan, "input": input}), 409)
	if f.model.Calls["deleteInactive"] != 0 {
		t.Fatal("stale archive was deleted")
	}
	f.model.Configs["archive:error"][id] = digest
	out := f.domainApply(action, input, f.domainPlan(action, input), "confirmed")
	if out["status"] != "succeeded" || f.model.Configs["archive:error"][id] != "" || f.model.Configs["archive:stale"][id] != digest || f.model.Configs["archive:error"]["sibling"] != digest {
		t.Fatal(out)
	}
}
