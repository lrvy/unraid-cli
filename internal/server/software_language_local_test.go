package server

import "testing"

func init() {
	for _, id := range []string{"software.language.local.add", "software.language.local.remove"} {
		domainWorkflowTests[id] = func(t *testing.T) {
			const target = "lang-de_DE"
			f := setupDomains(t)
			in := M{"target": target}
			key := "plugin:" + target
			f.model.Versions[key] = "approved"
			if id == "software.language.local.remove" {
				add := "software.language.local.add"
				got := f.domainApply(add, in, f.domainPlan(add, in), "install")
				if got["status"] != "succeeded" {
					t.Fatal(got)
				}
			}
			pre, exec := paths(id)
			f.state.Tokens[0].Targets = []string{"plugin:lang-fr_FR"}
			f.save()
			check(t, f.req("POST", pre, f.admin, "", M{"action": id, "input": in}), 403)
			f.state.Tokens[0].Targets = []string{key}
			f.save()
			plan := f.domainPlan(id, in)
			f.model.Versions[key] = "new-generation"
			check(t, f.req("POST", exec, f.admin, "stale", M{"plan": plan, "input": in}), 409)
			before := f.model.Calls["changePlugin"]
			plan = f.domainPlan(id, in)
			run := f.domainApply(id, in, plan, "ok")
			if run["status"] != "succeeded" || f.model.Installed[target] != (id == "software.language.local.add") {
				t.Fatal(run)
			}
			again := f.domainApply(id, in, plan, "ok")
			if again["id"] != run["id"] || f.model.Calls["changePlugin"] != before+1 {
				t.Fatal(again)
			}
			if id == "software.language.local.add" {
				_, read := paths("software.languages.get")
				got := check(t, f.req("POST", read, f.admin, "", M{"input": in}), 200)
				rows := got["items"].([]any)
				if len(rows) != 1 || rows[0].(M)["source"] != "local" {
					t.Fatal(got)
				}
			}
		}
	}
}
