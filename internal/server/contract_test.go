package server

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

// Decode the schema as a client sees it, not by reaching into the catalog.
func publishedSchema(t *testing.T, wire any) (s catalog.Schema) {
	t.Helper()
	b, err := json.Marshal(wire)
	if err != nil || json.Unmarshal(b, &s) != nil {
		t.Fatal("invalid published schema")
	}
	return s
}

func TestCredentialInputMatchesOpenAPI(t *testing.T) {
	const action = "identity.users.password.set"
	f := setupDomains(t)
	f.state.Tokens[0].Actions = []string{action}
	f.save()
	doc := check(t, f.req("GET", "/openapi.json", f.admin, "", nil), 200)
	post := doc["paths"].(M)["/credentials"].(M)["post"].(M)
	schema := publishedSchema(t, post["requestBody"].(M)["content"].(M)["application/json"].(M)["schema"])
	var writeOnly []string
	for _, branch := range schema.OneOf {
		for _, name := range []string{"secret", "value"} {
			if prop := branch.Properties[name]; prop.WriteOnly && prop.MinLength != nil && *prop.MinLength == 1 {
				writeOnly = append(writeOnly, name)
			}
		}
	}
	if !reflect.DeepEqual(writeOnly, []string{"secret", "value"}) {
		t.Fatal("both aliases must be nonempty and write-only")
	}
	for _, tc := range []struct {
		name   string
		fields M
		valid  bool
	}{
		{"legacy", M{"secret": mockSecret}, true},
		{"typed", M{"value": mockSecret, "kind": "password"}, true},
		{"missing", M{}, false}, {"empty", M{"value": ""}, false},
		{"both", M{"secret": mockSecret, "value": mockSecret}, false},
		{"empty-alias", M{"secret": "", "value": mockSecret}, false},
		{"null-alias", M{"secret": mockSecret, "value": nil}, false},
		{"null-kind", M{"secret": mockSecret, "kind": nil}, false},
		{"unknown-kind", M{"secret": mockSecret, "kind": "other"}, false},
		{"unknown-field", M{"secret": mockSecret, "extra": 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := M{"action": action, "target": "user:alice"}
			maps.Copy(in, tc.fields)
			w := f.req("POST", "/credentials", f.admin, "", in)
			if strings.Contains(w.Body.String(), mockSecret) || schema.Valid(in) != tc.valid {
				t.Fatal("credential contract mismatch or disclosure")
			}
			if !tc.valid {
				check(t, w, 422)
				return
			}
			got := check(t, w, 200)
			if ref, ok := got["ref"].(string); !ok || ref == "" || len(got) != 1 {
				t.Fatal("expected only a credential reference")
			}
		})
	}
}

func TestCredentialKindCheckedBeforePasswordChange(t *testing.T) {
	const action = "identity.users.password.set"
	f := setupDomains(t)
	for _, tc := range []struct {
		kind, status string
		calls        int
	}{{"license_key", "failed", 0}, {"text", "failed", 0}, {"password", "succeeded", 1}} {
		ref := check(t, f.req("POST", "/credentials", f.admin, "", M{
			"action": action, "target": "user:alice", "kind": tc.kind, "value": mockSecret,
		}), 200)["ref"].(string)
		in := M{"target": "alice", "credential_ref": ref}
		got := f.domainApply(action, in, f.domainPlan(action, in), tc.kind)
		if got["status"] != tc.status || f.model.Calls["changeUser"] != tc.calls {
			t.Fatalf("%s credential: status=%v, native calls=%d", tc.kind, got["status"], f.model.Calls["changeUser"])
		}
	}
}

func TestMalformedReceiptSuppressedOnLookupAndReplay(t *testing.T) {
	f := setup(t)
	const key = "bad-evidence"
	in := M{"target": first}
	p := f.plan("stop", in)
	id := check(t, f.call("stop", p, key, in), 200)["id"].(string)
	rec, err := f.s.runs.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	rec.Results[0].Evidence.(M)["unexpected"] = mockSecret
	if err := f.s.runs.Save(rec); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/runs/" + id, "/runs/by-request/" + key} {
		w := f.req("GET", path, f.admin, "", nil)
		if got := check(t, w, 500); got["code"] != "internal" || strings.Contains(w.Body.String(), mockSecret) {
			t.Fatal("invalid receipt escaped lookup")
		}
	}
	w := f.call("stop", p, key, in)
	if got := check(t, w, 500); got["code"] != "internal" || strings.Contains(w.Body.String(), mockSecret) || len(f.docker.Calls) != 1 {
		t.Fatal("invalid receipt escaped replay or was redispatched")
	}
}
