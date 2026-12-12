package catalog

import "errors"

const (
	SSOProviders = "identity.sso.providers.list"
	SSOAllow     = "identity.sso.subject.allow"
	SSORevoke    = "identity.sso.subject.revoke"
)

var ssoProviderID = pattern(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
var ssoSubjectID = pattern(`^[A-Za-z0-9][A-Za-z0-9._@|:-]{0,254}$`)

func isSSOSubjectAction(id string) bool { return id == SSOAllow || id == SSORevoke }
func ssoSubjectTargets(a Action, m M) ([]string, error) {
	p, ok := m["target"].(string)
	sub, good := m["subject"].(string)
	if !ok || p != "unraid.net" || !good || !ssoSubjectID.Valid(sub) {
		return nil, errors.New("invalid Unraid.net provider or subject")
	}
	return []string{"oidc:" + p, "oidc_subject:" + sub, "oidc_config:all"}, nil
}
func ssoActions() []Action {
	p := Object(map[string]Schema{"id": ssoProviderID, "name": Str}, "id", "name")
	out := Object(map[string]Schema{"items": {Type: "array", Items: &p}}, "items")
	actions := []Action{{ID: SSOProviders, Effect: "read", Target: "oidc", Backend: "graphql", Input: Object(map[string]Schema{"target": ssoProviderID}), Output: out, Evidence: "Configured OIDC provider IDs and names from official GraphQL"}}
	for _, id := range []string{SSOAllow, SSORevoke} {
		actions = append(actions, Action{ID: id, Effect: "write", Target: "oidc", Backend: "graphql", Preflight: true, Input: Object(map[string]Schema{"target": pattern(`^unraid\.net$`), "subject": ssoSubjectID}, "target", "subject"), Output: runSchema(Object(map[string]Schema{"ref": Str}, "ref")), Evidence: "Exact subject membership read back from the native provider and persisted OIDC settings"})
	}
	return actions
}
