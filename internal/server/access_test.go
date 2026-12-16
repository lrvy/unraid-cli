package server

import (
	"github.com/lrvy/unraid-cli/internal/config"
	"strings"
	"testing"
	"time"
)

func TestA1Access(t *testing.T) {
	f := setup(t)
	for _, token := range []string{"", "invalid"} {
		check(t, f.req("GET", "/info", token, "", nil), 401)
		check(t, f.req("POST", life+"actions/stop", token, "key", M{"input": M{"target": first}}), 401)
	}
	check(t, f.req("GET", "/domains", f.reader, "", nil), 200)
	check(t, f.req("POST", life+"actions/stop", f.reader, "key", M{"input": M{"target": first}}), 403)
	if len(f.docker.Calls)+f.docker.Inspections != 0 {
		t.Fatal("denied call reached backend")
	}
	meta := check(t, f.upload(f.reader, "system.info.get", "host", strings.NewReader(`"payload"`)), 200)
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
	f := setupDomains(t)
	f.s.Docker = f.docker
	f.state.Domains = map[string]string{"docker": config.RW, "storage": config.RO}
	f.state.Mode = config.RO
	f.save()
	input := M{"target": first}
	storagePlans, storageAction := paths("storage.array.start")
	readOnly := check(t, f.req("GET", "/openapi.json", f.admin, "", nil), 200)["paths"].(M)
	if readOnly[life+"actions/stop"] != nil || readOnly[storageAction] != nil || readOnly["/workflows/docker.inspect/actions/get"] == nil {
		t.Fatal("global read-only mode not reflected in discovery")
	}
	check(t, f.call("stop", "unneeded", "key", input), 403)
	if f.docker.Inspections+len(f.docker.Calls) != 0 {
		t.Fatal("denied dispatch")
	}
	f.state.Mode = config.RW
	f.save()
	check(t, f.req("POST", storagePlans, f.admin, "", M{"action": "start", "input": M{}}), 403)
	check(t, f.req("POST", storageAction, f.admin, "storage", M{"input": M{}}), 403)
	if len(f.model.Calls) != 0 {
		t.Fatal("storage read-only override reached native storage")
	}
	for _, tc := range []struct {
		token string
		want  bool
	}{{f.reader, false}, {f.admin, true}} {
		doc := check(t, f.req("GET", "/openapi.json", tc.token, "", nil), 200)
		_, ok := doc["paths"].(M)[life+"actions/stop"]
		if ok != tc.want || doc["paths"].(M)[storageAction] != nil {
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
	m := check(t, f.upload(f.reader, "system.info.get", "host", strings.NewReader(`"payload"`)), 200)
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
