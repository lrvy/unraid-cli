package catalog

import (
	"reflect"
	"testing"
)

func TestSSOSubjectActionsUseExactResourceScopes(t *testing.T) {
	for _, id := range []string{SSOAllow, SSORevoke} {
		a, ok := Find("identity.sso.subject", id)
		if !ok || a.Backend != "graphql" || !a.Preflight {
			t.Fatal("missing official write action", id)
		}
		got, err := a.Targets(M{"target": "unraid.net", "subject": "account-42"})
		if err != nil || !reflect.DeepEqual(got, []string{"oidc:unraid.net", "oidc_subject:account-42", "oidc_config:all"}) {
			t.Fatal("resource scopes differ")
		}
		for _, bad := range []M{
			{"target": "other", "subject": "account-42"},
			{"target": "unraid.net", "subject": "*"},
			{"target": "unraid.net", "subject": "account-42", "redirect_uri": "https://untrusted.invalid"},
			{"target": "unraid.net", "subject": "account-42", "clientSecret": "unsupported"},
		} {
			if _, err := a.Targets(bad); err == nil {
				t.Error("invalid SSO input accepted")
			}
		}
	}
}

func TestSSOCustomProviderRequiresExactApprovedIssuer(t *testing.T) {
	add, ok := Find("identity.sso.providers", SSOProviderAdd)
	if !ok {
		t.Fatal("custom provider add missing")
	}
	input := M{"target": "custom", "name": "My IdP", "client_id": "client", "issuer": "https://idp.example.invalid/tenant", "allow_subject": "acct-2"}
	keys, err := add.Targets(input)
	if err != nil || len(keys) != 4 || keys[0] != "oidc:custom" || keys[1] != "oidc_config:all" || keys[3] != "oidc_subject:acct-2" || !pattern(`^oidc_issuer:[0-9a-f]{64}$`).Valid(keys[2]) {
		t.Fatal("issuer and subject not bound to action")
	}
	if !SSOProviderDiscovery(add, keys) || SSOProviderDiscovery(add, nil) || SSOProviderDiscovery(add, keys[:2]) {
		t.Fatal("provider add discovery must require an approved issuer")
	}
	for _, target := range []string{"unraid.net", "UNRAID.NET", "*", "../vendor", "a:b"} {
		input["target"] = target
		if _, err := add.Targets(input); err == nil {
			t.Fatal("protected or invalid target accepted")
		}
	}
	input["target"] = "custom"
	for _, issuer := range []string{"http://idp.invalid", "https://account@idp.invalid", "https://idp.invalid?", "https://idp.invalid/#", "https://idp.invalid/../other", "https://idp.invalid/.well-known/openid-configuration", "https://idp.invalid/a%2fb"} {
		input["issuer"] = issuer
		if _, err := add.Targets(input); err == nil {
			t.Fatal("invalid issuer accepted")
		}
	}
	input["issuer"] = "https://idp.example.invalid/tenant-two"
	next, err := add.Targets(input)
	if err != nil || next[2] == keys[2] {
		t.Fatal("changed issuer shares an approval")
	}
	input["clientSecret"] = "unprotected-field"
	if _, err := add.Targets(input); err == nil {
		t.Fatal("bare credential allowed")
	}
	update, _ := Find("identity.sso.providers", SSOProviderUpdate)
	for _, in := range []M{{"target": "custom"}, {"target": "unraid.net", "name": "renamed"}, {"target": "custom", "issuer": "https://idp.invalid"}, {"target": "custom", "allow_subject": "a", "revoke_subject": "b"}, {"target": "custom", "authorization_endpoint": "https://idp.invalid"}} {
		if _, err := update.Targets(in); err == nil {
			t.Fatal("invalid provider update accepted")
		}
	}
	remove, _ := Find("identity.sso.providers", SSOProviderRemove)
	if _, err := remove.Targets(M{"target": "custom", "confirm": false}); err == nil {
		t.Fatal("unconfirmed removal accepted")
	}
}
