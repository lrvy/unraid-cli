package catalog

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

const (
	SSOProviderAdd    = "identity.sso.providers.add"
	SSOProviderUpdate = "identity.sso.providers.update"
	SSOProviderRemove = "identity.sso.providers.remove"
)

func SSOProviderWrite(id string) bool {
	return id == SSOProviderAdd || id == SSOProviderUpdate || id == SSOProviderRemove
}

func SSOProviderScope(key string) bool {
	id, ok := strings.CutPrefix(key, "oidc:")
	return ok && ssoProviderID.Valid(id) && !strings.EqualFold(id, "unraid.net")
}

func SSOProviderDiscovery(a Action, grants []string) bool {
	return HasIdentityGrantTargets(a, grants)
}

var ssoConfigGrant = fixedGrant("oidc_config:all")

func (a Action) ssoProviderGrants() []grantRule {
	rules := []grantRule{ssoConfigGrant}
	if a.ID == SSOProviderAdd {
		rules = append(rules, qualifiedGrant("oidc_issuer", grantDigest, ssoIssuerDigest))
	}
	if a.ID != SSOProviderRemove {
		rules = append(rules, a.fieldGrant("oidc_scope", "scopes"), a.fieldGrant("oidc_subject", "allow_subject"))
	}
	if a.ID == SSOProviderUpdate {
		rules = append(rules, a.fieldGrant("oidc_subject", "revoke_subject"))
	}
	return rules
}

func ssoIssuerDigest(input M) ([]string, error) {
	raw, _ := input["issuer"].(string)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.ContainsAny(raw, "#%\\") || strings.Contains(u.Path, "/.well-known") || strings.HasSuffix(raw, "/") || strings.Contains(u.Path, "//") {
		return nil, errors.New("expected an HTTPS OIDC issuer")
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if segment == "." || segment == ".." {
			return nil, errors.New("unexpected path segment in OIDC issuer")
		}
	}
	return []string{fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))}, nil
}

func validateSSOProviderInput(action string, input M) error {
	if scopes, ok := input["scopes"].([]any); ok && !slices.Contains(scopes, any("openid")) {
		return errors.New("OIDC requires the openid scope")
	}
	if action == SSOProviderRemove && input["confirm"] != true {
		return errors.New("confirmation required")
	}
	if _, allow := input["allow_subject"]; allow && input["revoke_subject"] != nil {
		return errors.New("choose a single subject operation")
	}
	if action == SSOProviderUpdate && len(input) == 1 {
		return errors.New("expected a provider change")
	}
	return nil
}

func ssoProviderActions() []Action {
	name := pattern(`^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,63}$`)
	type spec struct {
		id       string
		fields   map[string]Schema
		required []string
	}
	items := []spec{
		{SSOProviderAdd, map[string]Schema{"name": name, "issuer": pattern(`^https://[^[:space:][:cntrl:]]{1,1000}$`), "client_id": pattern(`^[A-Za-z0-9][A-Za-z0-9._:@/-]{0,255}$`), "allow_subject": ssoSubjectID, "credential_ref": uuid}, []string{"target", "name", "issuer", "client_id"}},
		{SSOProviderUpdate, map[string]Schema{"name": name, "credential_ref": uuid, "allow_subject": ssoSubjectID, "revoke_subject": ssoSubjectID}, []string{"target"}},
		{SSOProviderRemove, map[string]Schema{"confirm": Bool}, []string{"target", "confirm"}},
	}
	var actions []Action
	for _, v := range items {
		v.fields["target"] = ssoProviderID
		if v.id != SSOProviderRemove {
			v.fields["scopes"] = array(pattern(`^(openid|profile|email|groups)$`), 4)
		}
		actions = append(actions, Action{ID: v.id, Effect: "write", Target: "oidc", Backend: "graphql", Preflight: true, Input: Object(v.fields, v.required...), Output: runSchema(Object(map[string]Schema{"ref": Str}, "ref")), Evidence: "Custom provider configuration verified in official GraphQL and persisted settings"})
	}
	return actions
}
