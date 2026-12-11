package server

import (
	"testing"

	"github.com/lrvy/unraid-cli/internal/config"
)

func init() {
	const action = "identity.registration.status"
	domainWorkflowTests[action] = func(t *testing.T) {
		f := setupDomains(t)
		_, path := paths(action)
		body := M{"input": M{}}
		f.state.Mode = config.RO
		f.state.Tokens[1].Actions = []string{action}
		f.state.Tokens[1].Targets = []string{"user:other"}
		f.save()
		check(t, f.req("POST", path, "", "", body), 401)
		check(t, f.req("POST", path, f.reader, "", body), 403)
		if f.model.Calls["registrationStatus"] != 0 {
			t.Fatal("unauthorized registration read reached backend")
		}
		f.state.Tokens[1].Targets = []string{"host"}
		f.save()
		out := check(t, f.req("POST", path, f.reader, "", body), 200)
		if len(out) != 1 || out["state"] != "ENOKEYFILE" || f.model.Calls["registrationStatus"] != 1 {
			t.Fatal("invalid registration response")
		}
	}
}
