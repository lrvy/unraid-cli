package server

import "testing"

func init() {
	const action = "identity.account.status"
	domainWorkflowTests[action] = func(t *testing.T) {
		f := setupDomains(t)
		_, path := paths(action)
		body := M{"input": M{}}
		f.state.Tokens[0].Targets = []string{"user:other"}
		f.save()
		check(t, f.req("POST", path, f.admin, "", body), 403)
		if f.model.Calls["accountStatus"] != 0 {
			t.Fatal("unauthorized request reached account backend")
		}
		f.state.Tokens[0].Targets = []string{"host"}
		f.save()
		got := check(t, f.req("POST", path, f.admin, "", body), 200)
		if got["credential_configured"] != false || got["last_connection_status"] != "PRE_INIT" || got["observed_at"] != "2023-11-14T22:13:20Z" || len(got) != 3 || f.model.Calls["accountStatus"] != 1 {
			t.Fatal("unexpected account status or call count")
		}
	}
}
