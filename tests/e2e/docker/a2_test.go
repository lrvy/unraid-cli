//go:build linux && amd64 && integration

package docker_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func testA2DomainCeilings(t *testing.T, s managementSession, admin func(...string) []byte) {
	socket := requireAcceptanceGuest(t)
	const label = "a2-ceilings"
	id := s.docker(t, "create", "--network=none", "--pull=never", "--name", "a2-"+disk.ID(),
		"--label", acceptanceLabel+"="+label, "cli-test-image:local", "/fixture")
	if !containerID.MatchString(id) || id == s.target || id == s.sibling {
		t.Fatal("unexpected A2 fixture identity")
	}
	t.Cleanup(func() {
		if !os.SameFile(socket, requireAcceptanceGuest(t)) || s.docker(t, "inspect", "--format",
			`{{index .Config.Labels "com.unraid-cli.acceptance"}}`, id) != label {
			t.Fatal("A2 fixture identity changed before cleanup")
		}
		s.docker(t, "rm", "--force", id)
	})

	// Only the temporary Agent instance owns this policy.
	var prior struct {
		Mode    string
		Domains map[string]string
	}
	mustLive(t, json.Unmarshal(admin("policy", "get"), &prior))
	if prior.Mode != "read_write" || prior.Domains["docker"] != "read_write" || prior.Domains["storage"] != "read_only" {
		t.Fatal("unexpected initial policy on private acceptance Agent")
	}
	t.Cleanup(func() { admin("policy", "set", "--only-write-domain", "docker") })
	call, tokenFile := s.issueWithToken(t, []string{"docker.inspect.get", "docker.lifecycle.start", "storage.array.start"}, []string{id, "host"})
	token, err := os.ReadFile(tokenFile)
	mustLive(t, err)
	request := func(method, path, key string, body map[string]any, want int) []byte {
		t.Helper()
		var data []byte
		if body != nil {
			payload, err := json.Marshal(body)
			mustLive(t, err)
			data = payload
		}
		req, err := http.NewRequestWithContext(t.Context(), method, s.agentURL+"/api/v2"+path, bytes.NewReader(data))
		mustLive(t, err)
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := s.agentClient.Do(req)
		mustLive(t, err)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s %s: expected HTTP %d, observed %d", method, path, want, resp.StatusCode)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		mustLive(t, err)
		return raw
	}
	const dockerPath = "/workflows/docker.lifecycle/actions/start"
	const storagePath = "/workflows/storage.array/actions/start"
	discovery := func(dockerWritable bool) {
		t.Helper()
		var doc struct{ Paths map[string]json.RawMessage }
		mustLive(t, json.Unmarshal(request("GET", "/openapi.json", "", nil, 200), &doc))
		if doc.Paths["/workflows/docker.inspect/actions/get"] == nil || (doc.Paths[dockerPath] != nil) != dockerWritable || doc.Paths[storagePath] != nil {
			t.Fatal("OpenAPI disagrees with global or domain write ceiling")
		}
	}
	deny := func(path string, input map[string]any) {
		t.Helper()
		key := disk.ID()
		request("POST", path, key, map[string]any{"input": input}, 403)
		request("GET", "/runs/by-request/"+key, "", nil, 404)
	}
	// The full installation exposes native mdState. The minimal release-kernel
	// appliance has no emhttp array state and can check only Docker state here.
	mdState := func() string {
		t.Helper()
		raw, err := os.ReadFile("/var/local/emhttp/var.ini")
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		mustLive(t, err)
		for line := range strings.SplitSeq(string(raw), "\n") {
			if strings.HasPrefix(line, "mdState=") {
				return line
			}
		}
		return ""
	}
	arrayState := mdState()
	inspect := func(target string) string { return s.docker(t, "inspect", "--format", "{{json .State}}", target) }
	before, siblingBefore := inspect(id), inspect(s.sibling)
	since := time.Now().UTC().Format(time.RFC3339Nano)
	events := func() []string {
		return strings.Fields(s.docker(t, "events", "--since", since, "--until", time.Now().UTC().Format(time.RFC3339Nano),
			"--filter", "type=container", "--filter", "event=start", "--filter", "container="+id, "--filter", "container="+s.sibling, "--format", "{{.Actor.ID}}"))
	}
	admin("policy", "set", "--global", "read_only", "--domain", "docker=read_write", "--domain", "storage=read_only")
	discovery(false)
	deny(dockerPath, map[string]any{"target": id})
	deny(storagePath, map[string]any{})
	admin("policy", "set", "--global", "read_write")
	discovery(true)
	deny(storagePath, map[string]any{})
	deny(dockerPath, map[string]any{"target": s.sibling})
	if mdState() != arrayState || inspect(id) != before || inspect(s.sibling) != siblingBefore || len(events()) != 0 {
		t.Fatal("a refused direct request changed native state")
	}
	out := call(t, 0, "docker.lifecycle", "start", map[string]any{"target": id}, true)
	var rec liveReceipt
	mustLive(t, json.Unmarshal(out, &rec))
	if rec.Status != "succeeded" || !slices.Equal(rec.Targets, []string{id}) || len(rec.Results) != 1 ||
		rec.Results[0].Evidence.ID != id || rec.Results[0].Evidence.State != "running" || !slices.Equal(events(), []string{id}) ||
		s.docker(t, "inspect", "--format", "{{.State.Running}}", id) != "true" || inspect(s.sibling) != siblingBefore || mdState() != arrayState {
		t.Fatal("authorized Docker start did not produce exactly one target change")
	}
}
