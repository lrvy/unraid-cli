package graphql

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

// Check the proposed public change against the exact configuration used to
// version the plan. Planning never consumes a credential reference.
func (g *GraphQLBackend) SSOProviderVersion(ctx context.Context, a catalog.Action, input catalog.M) (string, error) {
	d, err := g.ssoSnapshot(ctx)
	if err != nil {
		return "", err
	}
	version, err := d.fingerprint()
	if err != nil {
		return "", err
	}
	public := maps.Clone(input)
	delete(public, "credential_ref")
	if err := d.applyProvider(a.ID, public, ""); err != nil {
		return "", err
	}
	return version, nil
}

// Create a discovery-based client. The named issuer is explicitly approved on
// the token before dispatch. An existing provider's endpoints and client ID are
// immutable here, so an edit cannot redirect a stored client credential.
func (d *ssoDocument) applyProvider(action string, input catalog.M, secret string) error {
	id, _ := input["target"].(string)
	if !catalog.SSOProviderScope("oidc:" + id) {
		return unavailable
	}
	_, usesSecret := input["credential_ref"]
	if usesSecret != (secret != "") || len(secret) > 4096 || !utf8.ValidString(secret) || strings.ContainsFunc(secret, unicode.IsControl) {
		return unavailable
	}
	index := -1
	name, _ := input["name"].(string)
	for i, row := range d.providers {
		var provider ssoProviderConfig
		b, err := json.Marshal(row)
		if err != nil || json.Unmarshal(b, &provider) != nil {
			return unavailable
		}
		if provider.ID == id {
			index = i
		} else if strings.EqualFold(provider.ID, id) || (name != "" && strings.EqualFold(provider.Name, name)) {
			return unavailable
		}
		// The official handler inherits secrets by client tuple when an ID is
		// new. An add must never inherit another provider's credential.
		if action == catalog.SSOProviderAdd && provider.ClientID == input["client_id"] && provider.Issuer == input["issuer"] && provider.AuthorizationEndpoint == "" && provider.TokenEndpoint == "" {
			return unavailable
		}
	}
	if action == catalog.SSOProviderRemove {
		if index < 0 || input["confirm"] != true {
			return unavailable
		}
		d.providers = slices.Delete(d.providers, index, index+1)
		return nil
	}
	if action == catalog.SSOProviderAdd {
		if index >= 0 {
			return unavailable
		}
		b, err := json.Marshal(map[string]any{"id": id, "name": name, "clientId": input["client_id"], "issuer": input["issuer"], "scopes": []string{"openid", "profile", "email"}, "authorizationRules": []ssoRule{}})
		var row map[string]json.RawMessage
		if err != nil || json.Unmarshal(b, &row) != nil {
			return unavailable
		}
		index = len(d.providers)
		d.providers = append(d.providers, row)
	} else if action != catalog.SSOProviderUpdate || index < 0 {
		return unavailable
	}
	row := d.providers[index]
	if name != "" {
		row["name"], _ = json.Marshal(name)
	}
	if scopes, ok := input["scopes"].([]any); ok {
		row["scopes"], _ = json.Marshal(scopes)
	}
	if usesSecret {
		row["clientSecret"], _ = json.Marshal(secret)
	}
	for _, field := range []string{"allow_subject", "revoke_subject"} {
		if sub, ok := input[field].(string); ok {
			if d.selectRules(index) != nil || d.applySubject(sub, field == "allow_subject") != nil {
				return unavailable
			}
		}
	}
	return nil
}
