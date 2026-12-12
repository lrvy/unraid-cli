//go:build linux && amd64 && integration

package native_test

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func TestNativeIsolatedSSOSubjectRules(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_SSO_SUBJECT_E2E") != "1" {
		t.Skip("requires the private official API and synthetic subject")
	}
	isolatedA6Process(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cli := guestWorkflowCLI(t, ctx)
	const provider = "unraid.net"
	const subject = "fixture-private-subject"
	const allow = "identity.sso.subject.allow"
	const revoke = "identity.sso.subject.revoke"
	key, err := identityReportFile("/fixture/official", 4096, true)
	defer clear(key)
	if err != nil {
		t.Fatal("private official key unavailable")
	}
	before, base, ok := splitProviderFile(provider)
	if !ok || base == nil || len(before["providers"].([]any)) != 0 || !reflect.DeepEqual(base["authorizationRules"], []any{}) {
		t.Fatal("expected a fresh, isolated built-in provider")
	}
	officialRules := func(want bool) bool {
		const query = `query SyntheticSubjects {oidcProvider(id:"unraid.net") {authorizationRules { claim operator value }}}`
		var res struct {
			Provider *struct {
				Rules []struct {
					Claim, Operator string
					Value           []string
				} `json:"authorizationRules"`
			} `json:"oidcProvider"`
		}
		if officialTestAPI(ctx, key, query, nil, &res) != nil || res.Provider == nil || res.Provider.Rules == nil {
			return false
		}
		rules := res.Provider.Rules
		if !want {
			return len(rules) == 0
		}
		return len(rules) == 1 && rules[0].Claim == "sub" && rules[0].Operator == "EQUALS" && slices.Equal(rules[0].Value, []string{subject})
	}
	state := func(want bool) bool {
		other, row, ok := splitProviderFile(provider)
		if !ok || !reflect.DeepEqual(other, before) || row == nil {
			return false
		}
		expected := []any{}
		if want {
			expected = []any{map[string]any{"claim": "sub", "operator": "equals", "value": []any{subject}}}
		}
		if !reflect.DeepEqual(row["authorizationRules"], expected) {
			return false
		}
		row["authorizationRules"] = []any{}
		return reflect.DeepEqual(row, base) && officialRules(want)
	}
	if !state(false) {
		t.Fatal("initial provider rule observation failed")
	}
	bad, _ := json.Marshal(map[string]string{"target": provider, "subject": subject + "-ungranted"})
	_, err = cli("call", allow, "--input", string(bad), "--apply", "--request-id", disk.ID())
	if keyCLIHTTPStatus(err) != 403 || !state(false) {
		t.Fatal("ungranted subject did not leave the provider unchanged")
	}
	for _, action := range []string{allow, revoke} {
		req := disk.ID()
		input, _ := json.Marshal(map[string]string{"target": provider, "subject": subject})
		raw, err := cli("call", action, "--input", string(input), "--apply", "--request-id", req)
		if err != nil {
			t.Fatalf("subject rule call returned HTTP %d", keyCLIHTTPStatus(err))
		}
		var r keyRunReceipt
		if json.Unmarshal(raw, &r) != nil {
			t.Fatal("invalid rule receipt")
		}
		e, ok := r.verifiedKeyResult(action, []string{"oidc:" + provider, "oidc_subject:" + subject, "oidc_config:all"})
		if !ok || e.Ref != "oidc:unraid.net:subject-rule-verified" || !state(action == allow) {
			t.Fatal("receipt and independent native rule observation differ")
		}
	}
}
