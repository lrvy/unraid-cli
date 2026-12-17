package server

import (
	"context"
	"encoding/json"
	"github.com/lrvy/unraid-cli/internal/backends"
	"github.com/lrvy/unraid-cli/internal/backends/graphql"
	"github.com/lrvy/unraid-cli/internal/capabilities"
	"github.com/lrvy/unraid-cli/internal/runs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testKeyID = "ef4c295e-49cb-477e-b6db-a4dacf4d29fa"

func graphWorkflowTest(t *testing.T, action string) {
	f := setupDomains(t)
	secret := strings.Repeat("a", 64)
	meta := M{"id": "fixture:" + testKeyID, "name": "Fixture Key", "roles": []string{"VIEWER"}, "permissions": []M{}, "description": "test", "createdAt": "2024-01-01T00:00:00Z"}
	var key M
	if action != "identity.apikeys.create" {
		key = meta
	}
	var writes atomic.Int32
	handler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("X-API-Key") != "fixture-key" {
			t.Error("wrong official authorization or method")
			w.WriteHeader(403)
			return
		}
		var in struct {
			Query     string                     `json:"query"`
			Variables map[string]json.RawMessage `json:"variables"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			w.WriteHeader(400)
			return
		}
		var data M
		switch {
		case strings.Contains(in.Query, "AgentKeyList"):
			if strings.Contains(in.Query, " key ") {
				t.Error("key list requested a secret")
			}
			items := []M{}
			if key != nil {
				items = append(items, key)
			}
			data = M{"apiKeys": items}
		case strings.Contains(in.Query, "query AgentKey("):
			if string(in.Variables["id"]) != "\""+testKeyID+"\"" || strings.Contains(in.Query, " key ") {
				t.Error("wrong ID or excessive returned fields")
			}
			data = M{"apiKey": key}
		case strings.Contains(in.Query, "AgentKeyCreate"):
			writes.Add(1)
			var p M
			_ = json.Unmarshal(in.Variables["input"], &p)
			if p["name"] != "Fixture Key" || p["overwrite"] != false || p["description"] == nil {
				t.Error("incorrect create request")
			}
			key = meta
			key["description"] = p["description"]
			key["roles"] = p["roles"]
			key["permissions"] = p["permissions"]
			data = M{"apiKey": M{"create": M{"id": meta["id"], "name": key["name"], "roles": key["roles"], "permissions": key["permissions"], "createdAt": key["createdAt"], "description": key["description"], "key": secret}}}
		case strings.Contains(in.Query, "AgentKeyUpdate"):
			writes.Add(1)
			var p M
			_ = json.Unmarshal(in.Variables["input"], &p)
			if p["id"] != testKeyID {
				t.Error("wrong update ID")
			}
			key["roles"] = p["roles"]
			key["permissions"] = p["permissions"]
			data = M{"apiKey": M{"update": M{"id": key["id"]}}}
		case strings.Contains(in.Query, "AgentKeyDelete"):
			writes.Add(1)
			var p struct{ IDs []string }
			_ = json.Unmarshal(in.Variables["input"], &p)
			if !slices.Equal(p.IDs, []string{testKeyID}) {
				t.Error("wrong delete IDs")
			}
			key = nil
			data = M{"apiKey": M{"delete": true}}
		case strings.Contains(in.Query, "query AgentOnboarding"):
			done := f.model.Versions["onboarding"] != ""
			status := "INCOMPLETE"
			if done {
				status = "COMPLETED"
			}
			data = M{"customization": M{"onboarding": M{"completed": done, "completedAtVersion": f.model.Versions["onboarding"], "status": status}}}
		case strings.Contains(in.Query, "mutation AgentCompleteOnboarding"):
			writes.Add(1)
			f.model.Versions["onboarding"] = "7.4.1"
			data = M{"onboarding": M{"completeOnboarding": M{"completed": true, "completedAtVersion": "7.4.1", "status": "COMPLETED"}}}
		default:
			t.Error("unexpected GraphQL document")
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(M{"data": data})
	}))
	defer handler.Close()
	t.Setenv("UNRAID_GRAPHQL_URL", handler.URL)
	t.Setenv("UNRAID_GRAPHQL_API_KEY", "fixture-key")
	graph := graphql.NewFromEnv()
	facts := capabilities.Simulated()
	facts["graphql"] = capabilities.Fact{Available: true, Reachable: true, Version: graphql.VerifiedVersion}
	f.s.registry = capabilities.New(time.Minute, func(context.Context) map[string]capabilities.Fact { return facts })
	f.s.resolver = backends.NewResolver(backends.LocalBackend{Adapters: f.s.Adapters}, graph)
	pre, invoke := paths(action)
	in := M{"target": testKeyID}
	target := "apikey:" + testKeyID
	switch action {
	case "identity.apikeys.create", "identity.apikeys.update":
		if action == "identity.apikeys.create" {
			in["target"] = "Fixture Key"
			target = "apikey_name:Fixture Key"
		}
		in["roles"] = []string{"GUEST"}
		in["permissions"] = []M{{"resource": "INFO", "actions": []string{"READ_ANY"}}}
	case "identity.apikeys.delete":
		in["confirm"] = true
	case "identity.onboarding.complete":
		in = M{}
		target = "host"
	}
	f.state.Tokens[0].Targets = []string{"user:other"}
	f.save()
	if action == "identity.apikeys.list" {
		check(t, f.req("POST", invoke, f.admin, "", M{"input": in}), 403)
		f.state.Tokens[0].Targets = []string{target}
		f.save()
		rec := f.req("POST", invoke, f.admin, "", M{"input": in})
		res := check(t, rec, 200)
		row := res["items"].([]any)[0].(M)
		if row["id"] != testKeyID || row["name"] != "Fixture Key" || len(row) != 4 {
			t.Fatal("unscoped metadata")
		}
		return
	}
	check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
	f.state.Tokens[0].Targets = []string{target}
	f.save()
	if action == "identity.apikeys.create" || action == "identity.apikeys.update" {
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
		f.state.Tokens[0].Targets = append(f.state.Tokens[0].Targets, "apikey_role:GUEST", "apikey_permission:INFO:READ_ANY")
		f.save()
	}
	if writes.Load() != 0 {
		t.Fatal("denied request wrote")
	}
	plan := f.domainPlan(action, in)
	res := f.domainApply(action, in, plan, "keyflow")
	if res["status"] != "succeeded" || writes.Load() != 1 {
		t.Fatal("native write was not verified", action, res["status"])
	}
	r := f.req("GET", "/runs/by-request/keyflow", f.admin, "", nil)
	if r.Code != 200 || strings.Contains(r.Body.String(), secret) {
		t.Fatal("receipt exposed key")
	}
	res = f.domainApply(action, in, plan, "keyflow")
	if writes.Load() != 1 {
		t.Fatal("duplicate mutation")
	}
	if action == "identity.apikeys.create" {
		ev := res["results"].([]any)[0].(M)["evidence"].(M)
		if ev["key_id"] != testKeyID {
			t.Fatal("missing issued ID")
		}
		claim := "/issued-keys/" + ev["ref"].(string) + "/claim"
		f.state.Tokens[0].Targets = []string{target}
		f.save()
		check(t, f.req("POST", claim, f.admin, "", M{"target": target}), 404)
		f.state.Tokens[0].Targets = nil
		f.save()
		if check(t, f.req("POST", claim, f.admin, "", M{"target": target}), 200)["key"] != secret {
			t.Fatal("incorrect issued secret")
		}
		check(t, f.req("POST", claim, f.admin, "", M{"target": target}), 404)
	}
}
func init() {
	for _, action := range []string{"identity.apikeys.list", "identity.apikeys.create", "identity.apikeys.update", "identity.apikeys.delete", "identity.onboarding.complete"} {
		domainWorkflowTests[action] = func(t *testing.T) { graphWorkflowTest(t, action) }
	}
	domainWorkflowTests["identity.registration.install_key"] = func(t *testing.T) {
		f := setupDomains(t)
		const a = "identity.registration.install_key"
		secret := `{"name":"Pro.key","contents":"Zml4dHVyZQ=="}`
		ref := check(t, f.req("POST", "/credentials", f.admin, "", M{"target": "host", "action": a, "value": secret, "kind": "license_key"}), 200)
		in := M{"credential_ref": ref["ref"]}
		pre, _ := paths(a)
		f.state.Tokens[0].Targets = []string{"user:other"}
		f.save()
		check(t, f.req("POST", pre, f.admin, "", M{"action": a, "input": in}), 403)
		if f.model.Calls["installRegistrationKey"] != 0 {
			t.Fatal("unauthorized installation")
		}
		f.state.Tokens[0].Targets = []string{"host"}
		f.save()
		res := f.domainApply(a, in, f.domainPlan(a, in), "license-fixture")
		if res["status"] != "succeeded" || f.model.Versions["registration"] == "" {
			t.Fatal("missing registration")
		}
	}
}

func TestOfficialKeyCheckpointsStayWithinResponseSchema(t *testing.T) {
	for _, action := range []string{"identity.apikeys.create", "identity.apikeys.update", "identity.apikeys.delete"} {
		a, ok := actionID(action)
		if !ok {
			t.Fatal("missing action", action)
		}
		r := runs.Run{ID: "fixture", RequestID: "request", Owner: "subject", Action: action, Targets: []string{"host"}, InputHash: "fixture", Status: "unknown", Created: time.Now()}
		for _, stage := range []string{"lookup_response", "mutation_reply_with_untrusted_payload"} {
			r.Results = []runs.Result{{Target: "host", Status: "unknown", Evidence: graphql.KeyCheckpoint{Checkpoint: stage, HTTPStatus: 403}}}
			w := httptest.NewRecorder()
			actionReply(w, a, r)
			if stage == "lookup_response" {
				got := check(t, w, 200)
				e := got["results"].([]any)[0].(M)["evidence"].(M)
				if len(e) != 2 || e["checkpoint"] != stage || e["http_status"] != float64(403) {
					t.Fatal("unexpected diagnostic projection")
				}
			} else if w.Code != 500 || strings.Contains(w.Body.String(), stage) {
				t.Fatal("unrecognized checkpoint escaped output schema")
			}
		}
	}
}
