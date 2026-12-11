//go:build linux && amd64 && integration

package native_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Only the opt-in guest tests below read private local state. Keep raw values,
// provider metadata and malformed JSON out of test diagnostics.
func identityReportFile(path string, limit int64, private bool) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || (private && st.Mode().Perm()&0077 != 0) {
		return nil, errors.New("unsafe report source")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) > limit {
		clear(b)
		return nil, errors.New("report source unavailable")
	}
	return b, nil
}

func nativeConnectProjection(t *testing.T) map[string]any {
	t.Helper()
	out := map[string]any{"credential_configured": false}
	cfg, cfgErr := identityReportFile("/boot/config/plugins/dynamix.my.servers/configs/connect.json", 1<<20, false)
	if cfgErr == nil {
		defer clear(cfg)
		var item *struct {
			Key *string `json:"apikey"`
		}
		if json.Unmarshal(cfg, &item) != nil || item == nil {
			t.Fatal("unavailable: local Connect configuration is invalid")
		}
		out["credential_configured"] = item.Key != nil && strings.TrimSpace(*item.Key) != ""
	} else if !errors.Is(cfgErr, os.ErrNotExist) {
		t.Fatal("unavailable: cannot safely read local Connect configuration")
	}

	b, err := identityReportFile("/var/local/emhttp/connectStatus.json", 64<<10, false)
	if errors.Is(err, os.ErrNotExist) {
		if cfgErr == nil {
			return out
		}
		plugin, e1 := os.Stat("/usr/local/emhttp/plugins/dynamix.my.servers/include/state.php")
		configs, e2 := os.Stat("/boot/config/plugins/dynamix.my.servers/configs")
		state, e3 := os.Stat("/var/local/emhttp/var.ini")
		if e1 == nil && plugin.Mode().IsRegular() && e2 == nil && configs.IsDir() && e3 == nil && state.Mode().IsRegular() {
			return out
		}
	}
	if err != nil {
		t.Fatal("unavailable: local Connect transport observation missing or unreadable")
	}
	defer clear(b)
	var event struct {
		Status    string `json:"connectionStatus"`
		Timestamp int64  `json:"timestamp"`
	}
	if json.Unmarshal(b, &event) != nil || !slices.Contains([]string{"PRE_INIT", "CONNECTING", "CONNECTED", "PING_FAILURE", "ERROR_RETRYING"}, event.Status) || event.Timestamp <= 0 || event.Timestamp > 253402300799999 {
		t.Fatal("unavailable: invalid Connect transport observation")
	}
	out["last_connection_status"] = event.Status
	out["observed_at"] = time.UnixMilli(event.Timestamp).UTC().Format(time.RFC3339Nano)
	return out
}

func TestNativeIdentityAccountReport(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_ACCOUNT_REPORT_E2E") != "1" {
		t.Skip("set UNRAID_NATIVE_ACCOUNT_REPORT_E2E=1 in the isolated guest")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cli := guestWorkflowCLI(t, ctx)
	for range 3 {
		before := nativeConnectProjection(t)
		raw, err := cli("call", "identity.account.status", "--input", `{"target":"host"}`)
		if err != nil {
			t.Fatalf("unavailable: guest account-status request failed (HTTP %d)", keyCLIHTTPStatus(err))
		}
		// A map permits an exact key-set comparison, including optional keys.
		// Never format unexpected fields, values, or CLI stderr in a failure.
		var actual map[string]any
		if json.Unmarshal(raw, &actual) != nil {
			clear(raw)
			t.Fatal("invalid guest account-status JSON")
		}
		clear(raw)
		after := nativeConnectProjection(t)
		if maps.Equal(before, after) {
			if len(actual) != len(before) {
				t.Fatal("account report contains missing or unexpected fields")
			}
			for key, expected := range before {
				switch v := actual[key].(type) {
				case bool, string:
					if v == expected {
						continue
					}
				}
				t.Fatal("account report differs from the local Connect projection")
			}
			return
		}
	}
	t.Fatal("unavailable: Connect observation changed during each HTTPS read")
}

type reportedProvider struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

var guestProviderID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func providerDigest(t *testing.T, items []reportedProvider, id string, official bool) [sha256.Size]byte {
	t.Helper()
	if items == nil || (id != "" && len(items) != 1) {
		t.Fatal("invalid provider list or scoped provider unavailable")
	}
	seen := make(map[string]bool, len(items))
	for i := range items {
		p := &items[i]
		if prefix, bare, ok := strings.Cut(p.ID, ":"); official && ok && prefix != "" {
			p.ID = bare
		}
		if !guestProviderID.MatchString(p.ID) || strings.TrimSpace(p.Name) == "" || seen[p.ID] || (id != "" && p.ID != id) {
			t.Fatal("invalid or unexpected provider row")
		}
		seen[p.ID] = true
	}
	// This release always includes its protected built-in provider in the
	// unfiltered administrative list, including on a fresh installation.
	if id == "" && !seen["unraid.net"] {
		t.Fatal("unavailable: protected provider missing from full list")
	}
	slices.SortFunc(items, func(a, b reportedProvider) int { return strings.Compare(a.ID, b.ID) })
	payload, err := json.Marshal(items)
	if err != nil {
		t.Fatal("cannot compare provider metadata")
	}
	defer clear(payload)
	return sha256.Sum256(payload)
}

func officialProviderReport(t *testing.T, ctx context.Context, client *http.Client, endpoint, id string, key []byte) [sha256.Size]byte {
	t.Helper()
	const version = "info { versions { core { api } } }"
	payload := map[string]any{"query": "query GuestProviders { " + version + " oidcProviders { id name } }"}
	if id != "" {
		payload["query"] = "query GuestProvider($id:PrefixedID!) { " + version + " oidcProvider(id:$id) { id name } }"
		payload["variables"] = map[string]string{"id": id}
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		t.Fatal("unavailable: cannot build guest GraphQL read")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", string(bytes.TrimSpace(key)))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("unavailable: guest GraphQL connection failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unavailable: guest GraphQL returned HTTP %d", resp.StatusCode)
	}
	const limit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	defer clear(body)
	var result struct {
		Data struct {
			Info struct {
				Versions struct {
					Core struct {
						API string `json:"api"`
					} `json:"core"`
				} `json:"versions"`
			} `json:"info"`
			One  *reportedProvider  `json:"oidcProvider"`
			Many []reportedProvider `json:"oidcProviders"`
		} `json:"data"`
		Errors []any `json:"errors"`
	}
	if err != nil || len(body) > limit || json.Unmarshal(body, &result, json.RejectUnknownMembers(true)) != nil || len(result.Errors) != 0 {
		t.Fatal("unavailable: official GraphQL did not confirm version and provider metadata")
	}
	const commit = "023a3ca0cd8161120df1c068abe84b2cd3285b37"
	release, rev, ok := strings.Cut(result.Data.Info.Versions.Core.API, "+")
	if !ok || release != "4.37.12" || len(rev) < 8 || !strings.HasPrefix(commit, rev) {
		t.Fatal("unavailable: guest GraphQL build differs from the pinned 7.4.1 API")
	}
	if id != "" {
		if result.Data.One == nil {
			t.Fatal("unavailable: requested provider absent in official GraphQL")
		}
		return providerDigest(t, []reportedProvider{*result.Data.One}, id, true)
	}
	return providerDigest(t, result.Data.Many, id, true)
}

func TestNativeIdentitySSOProviderReport(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_SSO_REPORT_E2E") != "1" {
		t.Skip("set UNRAID_NATIVE_SSO_REPORT_E2E=1 in the isolated guest")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cli := guestWorkflowCLI(t, ctx)
	endpoint := os.Getenv("UNRAID_NATIVE_GRAPHQL_URL")
	if endpoint == "" {
		endpoint = "http://127.0.0.1/graphql"
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.EscapedPath() != "/graphql" || strings.ContainsAny(endpoint, "?#") {
		t.Fatal("unavailable: expected a guest loopback GraphQL endpoint")
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || !ip.IsLoopback() {
		t.Fatal("unavailable: official GraphQL must be on guest loopback")
	}
	path := os.Getenv("UNRAID_NATIVE_GRAPHQL_KEY_FILE")
	if path == "" {
		path = os.Getenv("UNRAID_GRAPHQL_API_KEY_FILE")
	}
	if !filepath.IsAbs(path) {
		t.Fatal("unavailable: supply the path to a private official key file in the guest")
	}
	key, err := identityReportFile(path, 4096, true)
	defer clear(key)
	if err != nil || len(bytes.TrimSpace(key)) == 0 {
		t.Fatal("unavailable: cannot safely read official key file")
	}
	client := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	id := os.Getenv("UNRAID_NATIVE_SSO_PROVIDER")
	input := map[string]string{}
	if id != "" {
		if !guestProviderID.MatchString(id) {
			t.Fatal("invalid provider scope")
		}
		input["target"] = id
	}
	encoded, _ := json.Marshal(input)
	for range 3 {
		before := officialProviderReport(t, ctx, client, endpoint, id, key)
		raw, err := cli("call", "identity.sso.providers.list", "--input", string(encoded))
		if err != nil {
			t.Fatalf("unavailable: guest provider-list request failed (HTTP %d)", keyCLIHTTPStatus(err))
		}
		var list struct {
			Items []reportedProvider `json:"items"`
		}
		if json.Unmarshal(raw, &list, json.RejectUnknownMembers(true)) != nil {
			clear(raw)
			t.Fatal("guest provider list has unexpected fields or invalid JSON")
		}
		clear(raw)
		actual := providerDigest(t, list.Items, id, false)
		after := officialProviderReport(t, ctx, client, endpoint, id, key)
		if before == after {
			if actual != after {
				t.Fatal("guest provider report differs from official metadata")
			}
			return
		}
	}
	t.Fatal("unavailable: provider metadata changed during each HTTPS read")
}
