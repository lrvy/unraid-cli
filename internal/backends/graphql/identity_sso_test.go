package graphql

import (
	"bytes"
	"encoding/json"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"reflect"
	"testing"
)

func subjectFixture(rules []ssoRule, mode string) ssoDocument {
	return ssoDocument{providers: []map[string]json.RawMessage{{"id": json.RawMessage(`"unraid.net"`)}}, rules: effectiveSSORules{Rules: rules, Mode: mode}}
}
func TestSSOSubjectPreservesConjunctivePolicies(t *testing.T) {
	email := ssoRule{Claim: "email", Operator: "endsWith", Value: []string{"@tenant.invalid"}}
	sub := ssoRule{Claim: "sub", Operator: "equals", Value: []string{"legacy"}}
	d := subjectFixture([]ssoRule{email}, "and")
	if d.applySubject("next", true) == nil {
		t.Fatal("introducing a conjunct would narrow access for unrelated subjects")
	}
	d = subjectFixture([]ssoRule{email, sub}, "and")
	if d.applySubject("legacy", false) == nil {
		t.Fatal("dropping a conjunct would widen access for unrelated subjects")
	}
	d = subjectFixture([]ssoRule{email, {Claim: "sub", Operator: "equals", Value: []string{"keep", "drop"}}}, "and")
	if e := d.applySubject("drop", false); e != nil || !reflect.DeepEqual(d.rules.Rules, []ssoRule{email, {Claim: "sub", Operator: "equals", Value: []string{"keep"}}}) {
		t.Fatal("failed to preserve rules for another subject")
	}
}

func TestSSOCustomProviderCannotInheritSiblingSecret(t *testing.T) {
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal([]byte(`{"id":"first","name":"First","issuer":"https://idp.invalid","clientId":"app","clientSecret":"fixture-secret","scopes":["openid"],"authorizationRules":[]}`), &cfg); err != nil {
		t.Fatal(err)
	}
	d := ssoDocument{config: map[string]json.RawMessage{}, providers: []map[string]json.RawMessage{cfg}}
	in := catalog.M{"target": "second", "name": "Second", "issuer": "https://idp.invalid", "client_id": "app"}
	if d.applyProvider(catalog.SSOProviderAdd, in, "") == nil || len(d.providers) != 1 {
		t.Fatal("tuple fallback would inherit another credential")
	}
	in["client_id"] = "another-app"
	if err := d.applyProvider(catalog.SSOProviderAdd, in, ""); err != nil {
		t.Fatal(err)
	}
	newRow := d.providers[1]
	if newRow["clientSecret"] != nil || string(newRow["authorizationRules"]) != "[]" {
		t.Fatal("new client inherited a credential or an authorization rule")
	}
	out, err := d.document(true, "")
	if err != nil || bytes.Contains(out["providers"], []byte("fixture-secret")) {
		t.Fatal("saving public metadata would transmit a stored credential")
	}
}

func TestSSOCustomSubjectUpdateRejectsUnknownRuleFields(t *testing.T) {
	raw := `{"id":"custom","name":"Custom","clientId":"client","issuer":"https://idp.invalid","scopes":["openid"],"authorizationRules":[{"claim":"sub","operator":"equals","value":["existing"],"additionalCondition":true}]}`
	var row map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &row) != nil {
		t.Fatal("invalid fixture")
	}
	d := ssoDocument{providers: []map[string]json.RawMessage{row}}
	if d.applyProvider(catalog.SSOProviderUpdate, catalog.M{"target": "custom", "allow_subject": "other"}, "") == nil {
		t.Fatal("provider update would discard an unknown authorization condition")
	}
}
