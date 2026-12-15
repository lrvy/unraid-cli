package catalog

import "slices"

// ValidTokenTarget reports whether target is a syntactically valid grant for
// at least one of the granted actions. Local administration uses it so a
// mistyped target is rejected at issue time instead of silently hiding
// actions from /openapi.json.
func ValidTokenTarget(actions []string, target string) bool {
	for _, a := range Actions {
		if !slices.Contains(actions, a.ID) {
			continue
		}
		if a.ValidScope(target) || (a.ID == "identity.share_access.update" && (Action{Target: "share"}).ValidScope(target)) {
			return true
		}
	}
	return false
}
