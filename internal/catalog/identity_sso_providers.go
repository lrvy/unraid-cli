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
	if !slices.Contains(grants, "oidc_config:all") || !slices.ContainsFunc(grants, SSOProviderScope) {
		return false
	}
	return a.ID != SSOProviderAdd || slices.ContainsFunc(grants, func(s string) bool {
		return pattern(`^oidc_issuer:[0-9a-f]{64}$`).Valid(s)
	})
}

func ssoProviderTargets(a Action, input M) ([]string, error) {
	id, _ := input["target"].(string)
	keys := []string{"oidc:" + id, "oidc_config:all"}
	if !SSOProviderScope(keys[0]) {
		return nil, errors.New("expected a custom OIDC provider")
	}
	if a.ID == SSOProviderAdd {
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
		keys = append(keys, fmt.Sprintf("oidc_issuer:%x", sha256.Sum256([]byte(raw))))
	}
	if scopes, ok := input["scopes"].([]any); ok {
		var selected []string
		for _, v := range scopes {
			scope := v.(string)
			if slices.Contains(selected, scope) {
				return nil, errors.New("duplicate identity scope")
			}
			selected = append(selected, scope)
			keys = append(keys, "oidc_scope:"+scope)
		}
		if !slices.Contains(selected, "openid") {
			return nil, errors.New("OIDC requires the openid scope")
		}
	}
	if a.ID == SSOProviderRemove && input["confirm"] != true {
		return nil, errors.New("confirmation required")
	}
	if _, allow := input["allow_subject"]; allow && input["revoke_subject"] != nil {
		return nil, errors.New("choose a single subject operation")
	}
	for _, field := range []string{"allow_subject", "revoke_subject"} {
		if sub, ok := input[field].(string); ok {
			keys = append(keys, "oidc_subject:"+sub)
		}
	}
	if a.ID == SSOProviderUpdate && len(input) == 1 {
		return nil, errors.New("expected a provider change")
	}
	return keys, nil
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
