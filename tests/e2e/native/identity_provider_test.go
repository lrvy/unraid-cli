//go:build linux && amd64 && integration

package native_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// Read the persisted document independently of the Agent. Keep private or
// unrelated provider fields in memory only for a comparison with the baseline.
func splitProviderFile(id string) (map[string]any, map[string]any, bool) {
	b, err := identityReportFile("/boot/config/plugins/dynamix.my.servers/configs/oidc.json", 1<<20, false)
	defer clear(b)
	var doc map[string]any
	if err != nil || json.Unmarshal(b, &doc) != nil {
		return nil, nil, false
	}
	rows, ok := doc["providers"].([]any)
	if !ok {
		return nil, nil, false
	}
	others := make([]any, 0, len(rows))
	var match map[string]any
	for _, entry := range rows {
		row, ok := entry.(map[string]any)
		if !ok || row["id"] == nil {
			return nil, nil, false
		}
		if row["id"] == id {
			if match != nil {
				return nil, nil, false
			}
			match = row
		} else {
			others = append(others, row)
		}
	}
	doc["providers"] = others
	return doc, match, true
}

func officialTestAPI(ctx context.Context, key []byte, query string, variables any, data any) error {
	b, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return errors.New("invalid official request")
	}
	endpoint := os.Getenv("UNRAID_NATIVE_GRAPHQL_URL")
	if endpoint == "" {
		endpoint = "http://127.0.0.1/graphql"
	}
	u, e := url.Parse(endpoint)
	if e != nil || u.Scheme != "http" || u.User != nil || u.EscapedPath() != "/graphql" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid guest official endpoint")
	}
	addr, e := netip.ParseAddr(u.Hostname())
	if e != nil || !addr.IsLoopback() {
		return errors.New("guest loopback required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return errors.New("official request failed")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", string(bytes.TrimSpace(key)))
	client := &http.Client{Timeout: 35 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return errors.New("official request failed")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20+1))
	defer clear(body)
	var envelope struct {
		Data   json.RawMessage
		Errors []any
	}
	if err != nil || len(body) > 1<<20 || response.StatusCode != 200 || json.Unmarshal(body, &envelope) != nil || len(envelope.Errors) > 0 || json.Unmarshal(envelope.Data, data) != nil {
		return errors.New("official result unconfirmed")
	}
	return nil
}

func TestNativeSSOProviderLifecycle(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_SSO_CRUD_E2E") != "1" {
		t.Skip("requires a dedicated isolated OIDC provider fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	cli := guestWorkflowCLI(t, ctx)
	id := os.Getenv("UNRAID_NATIVE_TEST_PROVIDER")
	if !regexp.MustCompile(`^ucli-[a-z2-7]{18}$`).MatchString(id) {
		t.Fatal("fresh test provider ID required")
	}
	addr, err := netip.ParseAddrPort(os.Getenv("UNRAID_NATIVE_ISSUER_ADDR"))
	if err != nil || addr.Addr().String() != "127.0.0.1" || addr.Port() < 1024 {
		t.Fatal("dedicated guest loopback issuer port required")
	}
	listener, err := net.Listen("tcp4", addr.String())
	if err != nil {
		t.Fatal("dedicated guest issuer port unavailable")
	}
	issuer := "https://" + addr.String()
	fixture := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"RS256"}})
	}))
	fixture.Listener.Close()
	fixture.Listener = listener
	fixture.Config.ErrorLog = log.New(io.Discard, "", 0)
	fixture.StartTLS()
	defer fixture.Close()

	key, err := identityReportFile(os.Getenv("UNRAID_NATIVE_GRAPHQL_KEY_FILE"), 4096, true)
	defer clear(key)
	if err != nil || len(bytes.TrimSpace(key)) == 0 {
		t.Fatal("private test API key required")
	}
	before, previous, ok := splitProviderFile(id)
	if !ok || previous != nil {
		t.Fatal("could not confirm absence of the fresh test provider")
	}
	// Stock settings rechecks discovery for all configured issuers. Restrict
	// this scenario to a guest with the one built-in provider and blocked egress.
	base := before["providers"].([]any)
	if len(base) != 1 || base[0].(map[string]any)["id"] != "unraid.net" {
		t.Fatal("requires a guest with only the installed built-in provider")
	}
	const add = "identity.sso.providers.add"
	const update = "identity.sso.providers.update"
	const remove = "identity.sso.providers.remove"
	sub := id + "-sub"
	clientID := id + "-client"
	scope := "oidc:" + id
	hash := sha256.Sum256([]byte(issuer))
	common := []string{scope, "oidc_config:all"}
	write := func(call func(...string) ([]byte, error), action string, input map[string]any, targets []string) bool {
		input["target"] = id
		b, _ := json.Marshal(input)
		request := disk.ID()
		raw, e := call("call", action, "--input", string(b), "--apply", "--request-id", request)
		var receipt keyRunReceipt
		if e != nil || json.Unmarshal(raw, &receipt) != nil {
			t.Logf("provider receipt HTTP %d", keyCLIHTTPStatus(e))
			raw, e = call("run", "lookup", request)
			if e != nil || json.Unmarshal(raw, &receipt) != nil {
				return false
			}
		}
		_, ok := receipt.verifiedKeyResult(action, targets)
		if !ok {
			t.Logf("provider receipt verified=false rows=%d", len(receipt.Results))
		}
		return ok
	}
	official := func(checkCtx context.Context, wantName string, wantRules bool) bool {
		const query = `query FixtureProvider {oidcConfiguration {providers {id name clientId issuer scopes authorizationRules {claim operator value}}}}`
		var result struct {
			Config struct {
				Providers []struct {
					ID, Name, ClientID, Issuer string
					Scopes                     []string
					Rules                      []struct {
						Claim, Operator string
						Value           []string
					} `json:"authorizationRules"`
				}
			} `json:"oidcConfiguration"`
		}
		if officialTestAPI(checkCtx, key, query, nil, &result) != nil || result.Config.Providers == nil {
			return false
		}
		found := 0
		for _, p := range result.Config.Providers {
			pid := p.ID
			if _, bare, ok := strings.Cut(pid, ":"); ok {
				pid = bare
			}
			if pid != id {
				continue
			}
			found++
			if p.Name != wantName || p.ClientID != clientID || p.Issuer != issuer || !slices.Equal(p.Scopes, []string{"openid", "profile", "email"}) {
				return false
			}
			if wantRules {
				if len(p.Rules) != 1 || p.Rules[0].Claim != "sub" || !strings.EqualFold(p.Rules[0].Operator, "equals") || !slices.Equal(p.Rules[0].Value, []string{sub}) {
					return false
				}
			} else if len(p.Rules) > 0 {
				return false
			}
		}
		if wantName == "" {
			return found == 0
		}
		return found == 1
	}
	check := func(checkCtx context.Context, wantName string, wantRules bool) bool {
		siblings, row, ok := splitProviderFile(id)
		if !ok || !reflect.DeepEqual(siblings, before) {
			return false
		}
		if wantName == "" {
			return row == nil && official(checkCtx, "", false)
		}
		rules := []any{}
		if wantRules {
			rules = []any{map[string]any{"claim": "sub", "operator": "equals", "value": []any{sub}}}
		}
		return row != nil && row["name"] == wantName && row["clientId"] == clientID && row["issuer"] == issuer &&
			reflect.DeepEqual(row["scopes"], []any{"openid", "profile", "email"}) && reflect.DeepEqual(row["authorizationRules"], rules) &&
			official(checkCtx, wantName, wantRules)
	}
	// A fresh request without the exact issuer grant must be refused before
	// any mutation. Both official and saved state independently remain absent.
	bad, _ := json.Marshal(map[string]string{"target": id, "issuer": issuer + "/unapproved", "client_id": clientID, "name": "Fixture"})
	_, err = cli("plan", add, "--input", string(bad))
	if keyCLIHTTPStatus(err) != 403 || !check(ctx, "", false) {
		t.Fatal("ungranted issuer was not denied with unchanged native state")
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(t.Context()), 90*time.Second)
		defer stop()
		other, row, ok := splitProviderFile(id)
		if ok && row == nil && reflect.DeepEqual(other, before) {
			return
		}
		if !ok || !reflect.DeepEqual(other, before) || row == nil || row["issuer"] != issuer || row["clientId"] != clientID {
			t.Error("could not verify fixture ownership for provider cleanup")
			return
		}
		if !write(guestWorkflowCLI(t, cleanup), remove, map[string]any{"confirm": true}, common) || !check(cleanup, "", false) {
			// The stock full-document writer has no compare-and-swap. Only use
			// its cleanup path in this isolated one-provider fixture with exact
			// ownership and an unchanged sibling document checked again.
			other, row, ok = splitProviderFile(id)
			if !ok || row == nil || row["issuer"] != issuer || row["clientId"] != clientID || !reflect.DeepEqual(other, before) {
				t.Error("fixture cleanup requires review")
				return
			}
			for _, entry := range other["providers"].([]any) {
				delete(entry.(map[string]any), "clientSecret")
			}
			var res struct {
				Update *struct{} `json:"updateSettings"`
			}
			if officialTestAPI(cleanup, key, `mutation FixtureCleanup($input:JSON!){updateSettings(input:$input){restartRequired}}`, map[string]any{"input": map[string]any{"sso": other}}, &res) != nil || res.Update == nil || !check(cleanup, "", false) {
				t.Error("native fixture cleanup was not confirmed")
				return
			}
			t.Error("fixture required native cleanup after Agent removal failed")
		}
	}()
	first, second := "CLI "+id, "Edited "+id
	addGrants := append(slices.Clone(common), "oidc_issuer:"+hex.EncodeToString(hash[:]), "oidc_subject:"+sub)
	if !write(cli, add, map[string]any{"issuer": issuer, "client_id": clientID, "name": first, "allow_subject": sub}, addGrants) || !check(ctx, first, true) {
		t.Fatal("provider creation did not match native state")
	}
	updateGrants := append(slices.Clone(common), "oidc_subject:"+sub)
	if !write(cli, update, map[string]any{"name": second, "revoke_subject": sub}, updateGrants) || !check(ctx, second, false) {
		t.Fatal("provider update did not match native state")
	}
	if !write(cli, remove, map[string]any{"confirm": true}, common) || !check(ctx, "", false) {
		t.Fatal("provider removal did not restore the native baseline")
	}
}
