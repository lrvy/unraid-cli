//go:build linux && amd64 && integration

package native_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func guestWorkflowCLI(t *testing.T, ctx context.Context) func(...string) ([]byte, error) {
	t.Helper()
	return guestWorkflowCLIWithToken(t, ctx, os.Getenv("UNRAID_NATIVE_TOKEN_FILE"))
}

func guestWorkflowCLIWithToken(t *testing.T, ctx context.Context, token string) func(...string) ([]byte, error) {
	t.Helper()
	release, err := os.ReadFile("/etc/unraid-version")
	kernel, kernelErr := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil || kernelErr != nil || !slices.Contains(strings.Split(strings.TrimSpace(string(release)), "\n"), `version="7.4.1"`) || !strings.HasSuffix(strings.TrimSpace(string(kernel)), "-Unraid") {
		t.Fatal("requires the installed Unraid 7.4.1 guest")
	}
	server := os.Getenv("UNRAID_NATIVE_URL")
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("expected the guest HTTPS origin")
	}
	addr, err := netip.ParseAddr(u.Hostname())
	if err != nil || !addr.IsLoopback() {
		t.Fatal("expected guest loopback")
	}
	if token == "" {
		t.Fatal("supply the guest agent token file")
	}
	cli := os.Getenv("UNRAID_NATIVE_CLI")
	if cli == "" {
		cli = "unraid-cli"
	}
	return func(args ...string) ([]byte, error) {
		t.Helper()
		args = append([]string{"--server", server, "--token-file", token}, args...)
		cmd := exec.CommandContext(ctx, cli, args...)
		return cmd.Output()
	}
}

type keyEvidence struct {
	Ref        string `json:"ref"`
	KeyID      string `json:"key_id"`
	ExpiresAt  string `json:"expires_at"`
	Checkpoint string `json:"checkpoint"`
	HTTPStatus int    `json:"http_status"`
}

type keyRunReceipt struct {
	Action  string   `json:"action"`
	Status  string   `json:"status"`
	Targets []string `json:"targets"`
	Results []struct {
		Target   string      `json:"target"`
		Status   string      `json:"status"`
		Evidence keyEvidence `json:"evidence"`
	} `json:"results"`
}

func (r keyRunReceipt) verifiedKeyResult(action string, targets []string) (keyEvidence, bool) {
	if r.Action != action || r.Status != "succeeded" || len(targets) == 0 || len(r.Targets) != len(targets) || len(r.Results) != len(targets) {
		return keyEvidence{}, false
	}
	expected := slices.Sorted(slices.Values(targets))
	if !slices.Equal(expected, slices.Sorted(slices.Values(r.Targets))) {
		return keyEvidence{}, false
	}
	resultTargets := make([]string, 0, len(r.Results))
	first := r.Results[0].Evidence
	if first.Ref == "" || (action == "identity.apikeys.create" && first.KeyID == "") {
		return keyEvidence{}, false
	}
	for _, row := range r.Results {
		if row.Status != "succeeded" || row.Evidence.Ref != first.Ref || row.Evidence.KeyID != first.KeyID {
			return keyEvidence{}, false
		}
		resultTargets = append(resultTargets, row.Target)
	}
	slices.Sort(resultTargets)
	return first, slices.Equal(expected, resultTargets)
}

func TestKeyReceiptTargets(t *testing.T) {
	const action = "identity.apikeys.create"
	targets := []string{"apikey_name:Fixture Key", "apikey_permission:INFO:READ_ANY"}
	for _, scenario := range []string{"confirmed", "missing row", "duplicate", "wrong target", "different evidence", "partial"} {
		t.Run(scenario, func(t *testing.T) {
			body := `{"action":"identity.apikeys.create","status":"succeeded","targets":["apikey_name:Fixture Key","apikey_permission:INFO:READ_ANY"],"results":[{"target":"apikey_permission:INFO:READ_ANY","status":"succeeded","evidence":{"ref":"fixture-claim","key_id":"fixture-id"}},{"target":"apikey_name:Fixture Key","status":"succeeded","evidence":{"ref":"fixture-claim","key_id":"fixture-id"}}]}`
			var r keyRunReceipt
			if err := json.Unmarshal([]byte(body), &r); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "missing row":
				r.Results = r.Results[:1]
			case "duplicate":
				r.Results[1].Target = r.Results[0].Target
			case "wrong target":
				r.Targets[0] = "host"
			case "different evidence":
				r.Results[1].Evidence.Ref = "another"
			case "partial":
				r.Results[1].Status = "unknown"
			}
			_, ok := r.verifiedKeyResult(action, targets)
			if ok != (scenario == "confirmed") {
				t.Fatal("incorrect verification outcome")
			}
		})
	}
}

// Do not copy the response body, claim reference, request UUID or arbitrary
// strings into test logs. The CLI emits a fixed final line on an HTTP error.
var cliHTTPStatus = regexp.MustCompile(`(?m)^agent returned HTTP ([1-5][0-9]{2})$`)

func keyCLIHTTPStatus(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if match := cliHTTPStatus.FindSubmatch(exit.Stderr); len(match) == 2 {
			status, _ := strconv.Atoi(string(match[1]))
			return status
		}
	}
	return 0
}

func (r keyRunReceipt) logKeyFailure(t *testing.T, checkpoint string, httpStatus int) {
	t.Helper()
	status := r.Status
	switch status {
	case "succeeded", "pending", "running", "failed", "unknown", "partial":
	default:
		status = "unavailable"
	}
	for _, row := range r.Results {
		switch row.Evidence.Checkpoint {
		case "mutation_response", "mutation_metadata", "mutation_identity", "mutation_credential", "lookup_response", "lookup_metadata", "lookup_present", "lookup_missing", "lookup_identity", "lookup_grants", "lookup_stability":
			checkpoint = row.Evidence.Checkpoint
			if code := row.Evidence.HTTPStatus; code >= 100 && code <= 599 {
				httpStatus = code
			}
		}
	}
	t.Logf("checkpoint=%s http_status=%d rows=%d status=%s", checkpoint, httpStatus, len(r.Results), status)
}

// The fixture has no roles. Verify its one explicitly delegated permission
// against the local official endpoint and remove only the newly returned ID.
func TestNativeOfficialKeyLifecycle(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_KEY_E2E") != "1" {
		t.Skip("requires the disposable guest")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cli := guestWorkflowCLI(t, ctx)
	rawURL := os.Getenv("UNRAID_NATIVE_GRAPHQL_URL")
	if rawURL == "" {
		rawURL = "http://127.0.0.1/graphql"
	}
	u, e := url.Parse(rawURL)
	if e != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "/graphql" {
		t.Fatal("expected local official GraphQL endpoint")
	}
	addr, e := netip.ParseAddr(u.Hostname())
	if e != nil || !addr.IsLoopback() {
		t.Fatal("official API must use guest loopback")
	}
	name := "Agent Acceptance " + rand.Text()
	perm := []map[string]any{{"resource": "INFO", "actions": []string{"READ_ANY"}}}
	mutate := func(requestID, action string, input map[string]any, targets ...string) (keyEvidence, bool) {
		t.Helper()
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal("invalid fixture input")
		}
		b, err := cli("call", action, "--input", string(data), "--apply", "--request-id", requestID)
		var r keyRunReceipt
		if err != nil || json.Unmarshal(b, &r) != nil {
			callStatus := keyCLIHTTPStatus(err)
			b, err = cli("run", "lookup", requestID)
			r = keyRunReceipt{}
			if err != nil || json.Unmarshal(b, &r) != nil {
				r.logKeyFailure(t, "receipt_unavailable", callStatus)
				return keyEvidence{}, false
			}
		}
		got, ok := r.verifiedKeyResult(action, targets)
		if !ok {
			r.logKeyFailure(t, "receipt_verification", 0)
		}
		return got, ok
	}
	const infoTarget = "apikey_permission:INFO:READ_ANY"
	created, ok := mutate(disk.ID(), "identity.apikeys.create", map[string]any{"target": name, "roles": []string{}, "permissions": perm}, "apikey_name:"+name, infoTarget)
	if !ok || created.KeyID == "" || created.Ref == "" {
		t.Fatal("isolated fixture key creation was not confirmed")
	}
	deleted := false
	deleteRequest := disk.ID()
	idTarget := "apikey:" + created.KeyID
	del := func() bool {
		_, ok := mutate(deleteRequest, "identity.apikeys.delete", map[string]any{"target": created.KeyID, "confirm": true}, idTarget)
		return ok
	}
	defer func() {
		if !deleted && !del() {
			t.Error("fixture key cleanup requires review")
		}
	}()
	path := filepath.Join(t.TempDir(), "official.key")
	if _, e := cli("credential", "claim", created.Ref, "--target", "apikey_name:"+name, "--out", path); e != nil {
		t.Fatal("key claim failed")
	}
	st, e := os.Stat(path)
	if e != nil || st.Mode().Perm() != 0600 {
		t.Fatal("claimed key is not a private file")
	}
	secret, e := os.ReadFile(path)
	if e != nil || len(bytes.TrimSpace(secret)) != 64 {
		t.Fatal("invalid issued credential")
	}
	defer clear(secret)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	probe := func(query string) (allowed, denied bool) {
		t.Helper()
		data, _ := json.Marshal(map[string]string{"query": query})
		req, e := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(data))
		if e != nil {
			t.Fatal("cannot build official request")
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", string(bytes.TrimSpace(secret)))
		resp, e := client.Do(req)
		if e != nil {
			t.Fatal("official API connection failed")
		}
		defer resp.Body.Close()
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return false, true
		}
		if resp.StatusCode != 200 {
			t.Fatal("unexpected official response status", resp.StatusCode)
		}
		var result struct {
			Data struct {
				Customization struct {
					Type string `json:"__typename"`
				}
				Info struct {
					Versions struct{ Core struct{ API string } }
				}
			}
			Errors []struct{ Extensions struct{ Code string } }
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil {
			t.Fatal("invalid official response")
		}
		if len(result.Errors) > 0 {
			for _, er := range result.Errors {
				if er.Extensions.Code == "FORBIDDEN" || er.Extensions.Code == "UNAUTHENTICATED" {
					return false, true
				}
			}
			return false, false
		}
		return result.Data.Info.Versions.Core.API != "" || result.Data.Customization.Type == "Customization", false
	}
	const version = "query GuestKeyCheck { info { versions { core { api } } } }"
	if yes, _ := probe(version); !yes {
		t.Fatal("issued INFO grant did not authorize version read")
	}
	if _, denied := probe("query GuestDeniedCheck { apiKeys { id } }"); !denied {
		t.Fatal("issued INFO-only key did not yield an explicit denial for key list")
	}
	query := func() string {
		t.Helper()
		data, _ := json.Marshal(map[string]string{"target": created.KeyID})
		raw, e := cli("call", "identity.apikeys.list", "--input", string(data))
		var list struct{ Items []struct{ ID, Name string } }
		if e != nil || json.Unmarshal(raw, &list) != nil || len(list.Items) != 1 || list.Items[0].ID != created.KeyID {
			t.Fatal("failed named key readback")
		}
		return list.Items[0].Name
	}
	if query() != name {
		t.Fatal("named key differs from creation")
	}
	const customization = "query GuestCustomizationGrant { customization { __typename } }"
	if _, denied := probe(customization); !denied {
		t.Fatal("initial fixture key did not deny customization access")
	}
	updated := append(perm, map[string]any{"resource": "CUSTOMIZATIONS", "actions": []string{"READ_ANY"}})
	if _, ok := mutate(disk.ID(), "identity.apikeys.update", map[string]any{"target": created.KeyID, "roles": []string{}, "permissions": updated}, idTarget, infoTarget, "apikey_permission:CUSTOMIZATIONS:READ_ANY"); !ok || query() != name {
		t.Fatal("grant update or named readback failed")
	}
	if yes, _ := probe(customization); !yes {
		t.Fatal("updated key did not authorize customization read")
	}
	deleted = del()
	if !deleted {
		t.Fatal("delete did not confirm absence")
	}
	// The 4.37.12 authentication path reads an asynchronously reloaded key
	// index. Require sustained explicit denials on independently sent requests.
	started := time.Now()
	denials := 0
	for time.Since(started) < 15*time.Second {
		allowed, denied := probe(version)
		if denied {
			denials++
			if denials == 3 {
				t.Logf("official API confirmed revocation across %d reads after %s", denials, time.Since(started).Round(time.Millisecond))
				return
			}
		} else {
			denials = 0
			if !allowed {
				t.Fatal("unexpected official response during revocation verification")
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("revocation verification timed out")
		case <-time.After(250 * time.Millisecond):
		}
	}
	t.Fatal("deleted key remained usable or did not yield sustained authorization denial")
}
