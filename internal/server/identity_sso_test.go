package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/backends"
	"github.com/lrvy/unraid-cli/internal/backends/graphql"
	"github.com/lrvy/unraid-cli/internal/capabilities"
	"github.com/lrvy/unraid-cli/internal/catalog"
)

const fixtureSubject = "operator-02"
const oldSubject = "operator-01"

type oidcFixture struct {
	*domainsFixture
	mu                               sync.Mutex
	doc                              M
	writes                           int
	dropSecret                       bool
	expectedSecretID, expectedSecret string
	file                             string
}

func (f *oidcFixture) persist() {
	b, e := json.Marshal(f.doc)
	if e != nil {
		f.t.Fatal(e)
	}
	if e = os.WriteFile(f.file, b, 0600); e != nil {
		f.t.Fatal(e)
	}
}
func setupSSO(t *testing.T, action string) *oidcFixture {
	d := setupDomains(t)
	dir := t.TempDir()
	t.Setenv("PATHS_CONFIG_MODULES", dir)
	t.Setenv("PATHS_OIDC_JSON", "")
	f := &oidcFixture{domainsFixture: d, file: filepath.Join(dir, "oidc.json")}
	seed := []any{oldSubject}
	if action == catalog.SSORevoke {
		seed = append(seed, fixtureSubject)
	}
	builtin := M{"id": "unraid.net", "name": "Unraid.net", "clientId": "CONNECT_SERVER_SSO", "issuer": "https://account.unraid.net", "scopes": []any{"openid", "profile", "email"}, "usePkce": true, "authorizationRuleMode": "or", "authorizationRules": []any{M{"claim": "sub", "operator": "equals", "value": seed}}}
	sibling := M{"id": "secondary", "name": "Secondary", "clientSecret": "synthetic-oidc-secret", "clientId": "registered", "scopes": []any{"openid"}, "issuer": "https://secondary.invalid", "authorizationRules": []any{}}
	f.doc = M{"providers": []any{builtin, sibling}, "defaultAllowedOrigins": []any{"https://lab.invalid"}}
	f.persist()
	official := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("X-API-Key") != "fixture-official-key" {
			t.Error("wrong official transport")
			w.WriteHeader(403)
			return
		}
		var req struct {
			Query     string
			Variables M
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			w.WriteHeader(400)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		providers := f.doc["providers"].([]any)
		data := M{}
		switch {
		case strings.Contains(req.Query, "AgentSSOProviders"):
			data["oidcProviders"] = []M{{"id": "server:unraid.net", "name": "Unraid.net"}, {"id": "server:secondary", "name": "Secondary"}}
		case strings.Contains(req.Query, "AgentSSOProvider("):
			if req.Variables["id"] != "unraid.net" {
				t.Error("incorrect scoped provider ID")
			}
			data["oidcProvider"] = M{"id": "server:unraid.net", "name": "Unraid.net"}
		case strings.Contains(req.Query, "AgentSSOConfig"):
			var rows []M
			for _, entry := range providers {
				p := entry.(M)
				var rules []M
				for _, v := range p["authorizationRules"].([]any) {
					r := v.(M)
					rules = append(rules, M{"claim": r["claim"], "operator": "EQUALS", "value": r["value"]})
				}
				rows = append(rows, M{"id": "server:" + p["id"].(string), "name": p["name"], "clientId": p["clientId"], "issuer": p["issuer"], "scopes": p["scopes"], "authorizationRuleMode": "OR", "authorizationRules": rules})
			}
			data["oidcConfiguration"] = M{"providers": rows, "defaultAllowedOrigins": f.doc["defaultAllowedOrigins"]}
		case strings.Contains(req.Query, "AgentSSOSubject"):
			f.writes++
			input := req.Variables["input"].(M)
			if len(input) != 1 || input["sso"] == nil {
				t.Error("another settings namespace selected")
				w.WriteHeader(400)
				return
			}
			doc := input["sso"].(M)
			rows := doc["providers"].([]any)
			if len(rows) == 0 || rows[0].(M)["usePkce"] != true || !reflect.DeepEqual(f.doc["defaultAllowedOrigins"], doc["defaultAllowedOrigins"]) {
				t.Error("unrelated settings or builtin PKCE changed")
				w.WriteHeader(400)
				return
			}
			for _, v := range rows {
				row := v.(M)
				if value, supplied := row["clientSecret"]; supplied {
					if f.expectedSecretID == "" || row["id"] != f.expectedSecretID || value != f.expectedSecret {
						t.Error("unexpected credential sent to official API")
						w.WriteHeader(400)
						return
					}
					if f.dropSecret {
						delete(row, "clientSecret")
					}
					continue
				}
				for _, old := range providers {
					previous := old.(M)
					if saved, ok := previous["clientSecret"]; !f.dropSecret && ok && previous["id"] == row["id"] {
						row["clientSecret"] = saved
					}
				}
			}
			f.doc = doc
			f.persist()
			data["updateSettings"] = M{"restartRequired": false}
		default:
			t.Error("unexpected GraphQL operation")
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(M{"data": data})
	}))
	t.Cleanup(official.Close)
	t.Setenv("UNRAID_GRAPHQL_URL", official.URL)
	t.Setenv("UNRAID_GRAPHQL_API_KEY", "fixture-official-key")
	facts := capabilities.Simulated()
	facts["graphql"] = capabilities.Fact{Available: true, Reachable: true, Version: graphql.VerifiedVersion}
	f.s.registry = capabilities.New(time.Minute, func(context.Context) map[string]capabilities.Fact { return facts })
	f.s.resolver = backends.NewResolver(backends.LocalBackend{Adapters: f.s.Adapters}, graphql.NewFromEnv())
	return f
}
func ssoWorkflowTest(t *testing.T, action string) {
	f := setupSSO(t, action)
	in := M{"target": "unraid.net"}
	pre, invoke := paths(action)
	if action == catalog.SSOProviders {
		f.state.Tokens[0].Targets = []string{"oidc:secondary"}
		f.save()
		check(t, f.req("POST", invoke, f.admin, "", M{"input": in}), 403)
		f.state.Tokens[0].Targets = []string{"oidc:unraid.net"}
		f.save()
		rows := check(t, f.req("POST", invoke, f.admin, "", M{"input": in}), 200)["items"].([]any)
		if len(rows) != 1 || !reflect.DeepEqual(rows[0], M{"id": "unraid.net", "name": "Unraid.net"}) {
			t.Fatal("unexpected scoped provider metadata")
		}
		f.state.Tokens[0].Targets = nil
		f.save()
		rows = check(t, f.req("POST", invoke, f.admin, "", M{"input": M{}}), 200)["items"].([]any)
		if len(rows) != 2 {
			t.Fatal("missing unrestricted provider")
		}
		return
	}
	in["subject"] = fixtureSubject
	scopes := []string{"oidc:unraid.net", "oidc_subject:" + fixtureSubject, "oidc_config:all"}
	f.state.Tokens[0].Targets = scopes[:2]
	f.save()
	check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
	f.state.Tokens[0].Targets = []string{scopes[0], scopes[2]}
	f.save()
	check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
	f.state.Tokens[0].Targets = scopes
	f.save()
	stale := f.domainPlan(action, in)
	f.mu.Lock()
	f.doc["defaultAllowedOrigins"] = []any{"https://changed.invalid"}
	f.persist()
	f.mu.Unlock()
	check(t, f.req("POST", invoke, f.admin, "stale", M{"input": in, "plan": stale}), 409)
	plan := f.domainPlan(action, in)
	res := f.domainApply(action, in, plan, "sso-test")
	if res["status"] != "succeeded" {
		t.Fatal("verified subject mutation did not succeed", res["status"])
	}
	f.domainApply(action, in, plan, "sso-test")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writes != 1 {
		t.Fatal("unexpected write count", f.writes)
	}
	rules := f.doc["providers"].([]any)[0].(M)["authorizationRules"].([]any)
	users := rules[0].(M)["value"].([]any)
	want := []any{oldSubject}
	if action == catalog.SSOAllow {
		want = append(want, fixtureSubject)
	}
	if !reflect.DeepEqual(users, want) {
		t.Fatal("incorrect persisted authorization rule")
	}
}
func init() {
	for _, id := range []string{catalog.SSOProviders, catalog.SSOAllow, catalog.SSORevoke} {
		domainWorkflowTests[id] = func(t *testing.T) { ssoWorkflowTest(t, id) }
	}
}
func TestSSOMissingSiblingCredentialDoesNotConfirmWrite(t *testing.T) {
	f := setupSSO(t, catalog.SSOAllow)
	in := M{"target": "unraid.net", "subject": fixtureSubject}
	f.dropSecret = true
	result := f.domainApply(catalog.SSOAllow, in, f.domainPlan(catalog.SSOAllow, in), "unconfirmed")
	if result["status"] != "unknown" {
		t.Fatal("unverified settings were declared successful")
	}
}

func providerWorkflowTest(t *testing.T, action string) {
	f := setupSSO(t, action)
	target := "secondary"
	in := M{"target": target}
	const issuer = "https://sso.example.invalid/tenant"
	const rotated = "synthetic-new-provider-credential"
	if action == catalog.SSOProviderAdd {
		target = "third"
		in = M{"target": target, "name": "Third", "issuer": issuer, "client_id": "third-client", "allow_subject": fixtureSubject}
	} else if action == catalog.SSOProviderUpdate {
		in["name"] = "Renamed"
		in["scopes"] = []any{"openid", "groups"}
		in["allow_subject"] = fixtureSubject
	} else {
		in["confirm"] = true
	}
	var grants = []string{"oidc:" + target, "oidc_config:all"}
	if action == catalog.SSOProviderAdd {
		grants = append(grants, fmt.Sprintf("oidc_issuer:%x", sha256.Sum256([]byte(issuer))))
	}
	if action == catalog.SSOProviderUpdate {
		grants = append(grants, "oidc_scope:openid", "oidc_scope:groups")
	}
	if action != catalog.SSOProviderRemove {
		grants = append(grants, "oidc_subject:"+fixtureSubject)
	}
	pre, invoke := paths(action)
	for i := range grants {
		f.state.Tokens[0].Targets = slices.Delete(slices.Clone(grants), i, i+1)
		f.save()
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
	}
	f.state.Tokens[0].Targets = nil
	f.save()
	check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
	f.state.Tokens[0].Targets = grants
	f.save()
	if action != catalog.SSOProviderRemove {
		getRef := check(t, f.req("POST", "/credentials", f.admin, "", M{"action": action, "target": grants[0], "secret": rotated}), 200)
		in["credential_ref"] = getRef["ref"]
		f.mu.Lock()
		f.expectedSecretID, f.expectedSecret = target, rotated
		f.mu.Unlock()
	}
	stale := f.domainPlan(action, in)
	f.mu.Lock()
	f.doc["defaultAllowedOrigins"] = []any{"https://changed.invalid"}
	f.persist()
	builtin, _ := json.Marshal(f.doc["providers"].([]any)[0])
	f.mu.Unlock()
	check(t, f.req("POST", invoke, f.admin, "stale-provider", M{"input": in, "plan": stale}), 409)
	plan := f.domainPlan(action, in)
	res := f.domainApply(action, in, plan, "provider-fixture")
	raw, _ := json.Marshal(res)
	if res["status"] != "succeeded" || strings.Contains(string(raw), rotated) || strings.Contains(string(raw), "synthetic-oidc-secret") {
		t.Fatal("invalid provider receipt or disclosure")
	}
	f.domainApply(action, in, plan, "provider-fixture")
	f.mu.Lock()
	defer f.mu.Unlock()
	rows := f.doc["providers"].([]any)
	unchanged, _ := json.Marshal(rows[0])
	if f.writes != 1 || string(unchanged) != string(builtin) {
		t.Fatal("unexpected replay or built-in provider change")
	}
	switch action {
	case catalog.SSOProviderAdd:
		if len(rows) != 3 || rows[1].(M)["clientSecret"] != "synthetic-oidc-secret" {
			t.Fatal("unrelated provider or credential changed")
		}
		created := rows[2].(M)
		if created["id"] != target || created["issuer"] != issuer || created["clientId"] != "third-client" || created["clientSecret"] != rotated || !reflect.DeepEqual(created["authorizationRules"].([]any)[0].(M)["value"], []any{fixtureSubject}) {
			t.Fatal("provider add not persisted correctly")
		}
	case catalog.SSOProviderUpdate:
		if len(rows) != 2 || rows[1].(M)["name"] != "Renamed" || !reflect.DeepEqual(rows[1].(M)["scopes"], []any{"openid", "groups"}) || rows[1].(M)["issuer"] != "https://secondary.invalid" || rows[1].(M)["clientSecret"] != rotated {
			t.Fatal("provider update not persisted correctly")
		}
	case catalog.SSOProviderRemove:
		if len(rows) != 1 {
			t.Fatal("provider not removed")
		}
	}
}

func init() {
	for _, id := range []string{catalog.SSOProviderAdd, catalog.SSOProviderUpdate, catalog.SSOProviderRemove} {
		domainWorkflowTests[id] = func(t *testing.T) { providerWorkflowTest(t, id) }
	}
}

func TestSSOCustomRotationRequiresPersistentCredential(t *testing.T) {
	f := setupSSO(t, catalog.SSOProviderUpdate)
	f.state.Tokens[0].Targets = []string{"oidc:secondary", "oidc_config:all"}
	f.save()
	ref := check(t, f.req("POST", "/credentials", f.admin, "", M{"action": catalog.SSOProviderUpdate, "target": "oidc:secondary", "secret": "synthetic-rotation"}), 200)
	in := M{"target": "secondary", "credential_ref": ref["ref"]}
	f.mu.Lock()
	f.expectedSecretID, f.expectedSecret, f.dropSecret = "secondary", "synthetic-rotation", true
	f.mu.Unlock()
	res := f.domainApply(catalog.SSOProviderUpdate, in, f.domainPlan(catalog.SSOProviderUpdate, in), "unconfirmed-rotation")
	raw, _ := json.Marshal(res)
	if res["status"] != "unknown" || strings.Contains(string(raw), "synthetic-rotation") {
		t.Fatal("rotation without persisted credential returned a successful receipt or exposed credential bytes")
	}
}
