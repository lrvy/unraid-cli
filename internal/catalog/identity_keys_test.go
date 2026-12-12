package catalog

import (
	"slices"
	"testing"
)

func TestOfficialKeyDelegationScopes(t *testing.T) {
	a, _ := Find("identity.apikeys", "create")
	for _, tc := range []struct{ role, resource, action string }{{"ADMIN", "", ""}, {"CONNECT", "", ""}, {"", "API_KEY", "READ_ANY"}, {"", "API_KEY", "CREATE_ANY"}, {"", "CONFIG", "UPDATE_ANY"}} {
		p := []any{}
		r := []any{}
		if tc.role != "" {
			r = append(r, tc.role)
		} else {
			p = append(p, M{"resource": tc.resource, "actions": []any{tc.action}})
		}
		if _, err := a.Targets(M{"target": "Fixture", "roles": r, "permissions": p}); err == nil {
			t.Fatal("reserved official authorization can be remotely delegated", tc)
		}
	}
	targets, err := a.Targets(M{"target": "Fixture", "roles": []any{"VIEWER"}, "permissions": []any{M{"resource": "INFO", "actions": []any{"READ_ANY"}}}})
	if err != nil || !slices.Equal(targets, []string{"apikey_name:Fixture", "apikey_permission:INFO:READ_ANY", "apikey_role:VIEWER"}) {
		t.Fatal("missing or unstable delegated resource grants", err)
	}
	if HasIdentityGrantTargets(a, []string{"apikey_name:Fixture"}) {
		t.Fatal("key issuance visible without delegation rights")
	}
}
