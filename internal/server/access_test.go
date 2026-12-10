package server

import (
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/policy"
	"strings"
	"testing"
	"time"
)

func TestA1Access(t *testing.T) {
	f := setup(t)
	for _, token := range []string{"", "invalid"} {
		check(t, f.req("GET", "/info", token, "", nil), 401)
	}
	check(t, f.req("GET", "/domains", f.reader, "", nil), 200)
	check(t, f.req("POST", life+"actions/stop", f.reader, "key", M{"input": M{"target": first}}), 403)
	if len(f.docker.Calls)+f.docker.Inspections != 0 {
		t.Fatal("denied call reached backend")
	}
	meta := check(t, f.req("POST", "/artifacts", f.reader, "", "payload"), 200)
	path := "/artifacts/" + meta["id"].(string)
	if w := f.req("GET", path, f.reader, "", nil); w.Code != 200 || w.Body.String() != `"payload"` {
		t.Fatal("download mismatch")
	}
	check(t, f.req("GET", path, f.admin, "", nil), 403)
	now := time.Now()
	f.state.Tokens[1].Revoked = &now
	f.save()
	for _, p := range []string{"/info", path} {
		check(t, f.req("GET", p, f.reader, "", nil), 401)
	}
}
func TestA2GlobalCeiling(t *testing.T) {
	f := setup(t)
	f.state.Domains = map[string]string{"docker": config.RW, "storage": config.RO}
	f.state.Mode = config.RO
	f.save()
	input := M{"target": first}
	check(t, f.call("stop", "unneeded", "key", input), 403)
	if f.docker.Inspections+len(f.docker.Calls) != 0 {
		t.Fatal("denied dispatch")
	}
	f.state.Mode = config.RW
	f.save() // Storage has no M1 adapter: verify its authorization at the policy boundary.
	if (policy.Policy{State: f.state}).Allowed(f.state.Tokens[0], catalog.Action{ID: "storage.array.start", Effect: "write"}, "array") {
		t.Fatal("storage override ignored")
	}
	for _, tc := range []struct {
		token string
		want  bool
	}{{f.reader, false}, {f.admin, true}} {
		doc := check(t, f.req("GET", "/openapi.json", tc.token, "", nil), 200)
		_, ok := doc["paths"].(M)[life+"actions/stop"]
		if ok != tc.want {
			t.Fatal("unfiltered OpenAPI")
		}
	}
	check(t, f.call("stop", f.plan("stop", input), "key", input), 200)
	f.state.Tokens[0].Targets = []string{first}
	f.save()
	check(t, f.req("POST", life+"plans", f.admin, "", M{"action": "start", "input": M{"targets": []string{first, second}}}), 403)
}
func TestBoundFilesAndSecrets(t *testing.T) {
	f := setup(t)
	now := time.Now()
	f.s.Now = func() time.Time { return now }
	m := check(t, f.req("POST", "/artifacts", f.reader, "", "payload"), 200)
	now = now.Add(time.Hour)
	check(t, f.req("GET", "/artifacts/"+m["id"].(string), f.reader, "", nil), 410)
	secret := "synthetic protected input"
	w := f.req("POST", "/credentials", f.admin, "", M{"action": "docker.lifecycle.stop", "target": first, "secret": secret})
	ref := check(t, w, 200)["ref"].(string)
	if strings.Contains(w.Body.String(), secret) {
		t.Fatal("credential disclosed")
	}
	take := func(target string) (string, bool) {
		return f.s.vault.take(ref, "operator", "docker.lifecycle.stop", target, now)
	}
	if _, ok := take(second); ok {
		t.Fatal("wrong scope accepted")
	}
	if s, ok := take(first); !ok || s != secret {
		t.Fatal("missing credential")
	}
	if _, ok := take(first); ok {
		t.Fatal("credential reused")
	}
}
