package server

import (
	"slices"
	"strings"
	"testing"
)

func init() {
	for _, action := range []string{"identity.users.create", "identity.users.update", "identity.users.password.set", "identity.users.delete"} {
		domainWorkflowTests[action] = func(t *testing.T) {
			f := setupDomains(t)
			user := "alice"
			if action == "identity.users.create" {
				user = "newuser"
			}
			in := M{"target": user}
			switch action {
			case "identity.users.create", "identity.users.password.set":
				ref := check(t, f.req("POST", "/credentials", f.admin, "", M{"action": action, "target": "user:" + user, "secret": mockSecret}), 200)
				in["credential_ref"] = ref["ref"]
			case "identity.users.update":
				in["description"] = "May"
			case "identity.users.delete":
				in["confirm"] = true
			}
			pre, apply := paths(action)
			f.state.Tokens[0].Targets = []string{"user:other"}
			f.save()
			check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
			if f.model.Calls["changeUser"] != 0 {
				t.Fatal("denied request reached writer")
			}
			f.state.Tokens[0].Targets = []string{"user:" + user}
			f.save()
			plan := f.domainPlan(action, in)
			f.model.Versions["user:"+user] = "changed"
			check(t, f.req("POST", apply, f.admin, "stale", M{"plan": plan, "input": in}), 409)
			if f.model.Calls["changeUser"] != 0 {
				t.Fatal("stale plan reached writer")
			}
			r := f.domainApply(action, in, f.domainPlan(action, in), "apply")
			if r["status"] != "succeeded" || f.model.Calls["changeUser"] != 1 || slices.Contains(f.model.Names, user) != (action != "identity.users.delete") {
				t.Fatal("account state mismatch")
			}
			switch action {
			case "identity.users.create", "identity.users.password.set":
				if !f.model.UserMatches(user, "", mockSecret) {
					t.Fatal("simulated backend did not receive scoped password")
				}
			case "identity.users.update":
				if !f.model.UserMatches(user, "May", "") {
					t.Fatal("simulated description not changed")
				}
			}
			got := f.req("GET", "/runs/by-request/apply", f.admin, "", nil)
			if got.Code != 200 || strings.Contains(got.Body.String(), mockSecret) {
				t.Fatal("invalid receipt")
			}
		}
	}
}
