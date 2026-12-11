//go:build linux && amd64 && integration

package docker_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func testA4PartialBatch(t *testing.T, s managementSession, trusted []string) {
	originalSocket := requireAcceptanceGuest(t)
	const action = "docker.lifecycle.start"
	const label = "a4-partial"
	create := func(mount string) string {
		args := []string{"create", "--network=none", "--pull=never", "--label", acceptanceLabel + "=" + label}
		if mount != "" {
			args = append(args, "--mount", "type=bind,source="+mount+",target=/fixture,readonly")
		}
		id := s.docker(t, append(args, "cli-test-image:local", "/fixture")...)
		if !containerID.MatchString(id) || id == s.target || id == s.sibling {
			t.Fatal("unexpected A4 fixture ID")
		}
		t.Cleanup(func() {
			current := requireAcceptanceGuest(t)
			if !os.SameFile(originalSocket, current) || s.docker(t, "inspect", "--format",
				`{{index .Config.Labels "com.unraid-cli.acceptance"}}`, id) != label {
				t.Fatal("A4 fixture identity changed before cleanup")
			}
			s.docker(t, "rm", "--force", id)
		})
		return id
	}
	// Use the real executable from the suite's private image. Only this
	// container sees the dedicated host copy at its entry point.
	program := filepath.Join(t.TempDir(), "fixture")
	good := create("")
	s.docker(t, "cp", good+":/fixture", program)
	mustLive(t, os.Chmod(program, 0755))
	denied := create(program)
	ids := []string{good, denied}
	slices.Sort(ids)
	_, token := s.issueWithToken(t, []string{action}, ids)
	input, err := json.Marshal(map[string][]string{"targets": ids})
	mustLive(t, err)
	cli := func(args ...string) []byte {
		t.Helper()
		cmd := append([]string{"--server", s.agentURL, "--token-file", token, "--json"}, args...)
		body, _ := liveCommand(t, trusted, 0, liveCLI, cmd...)
		return body
	}
	type engineState struct {
		Status, Error, StartedAt string
		Pid                      int
	}
	inspect := func(id string) engineState {
		t.Helper()
		var state engineState
		mustLive(t, json.Unmarshal([]byte(s.docker(t, "inspect", "--format", "{{json .State}}", id)), &state))
		return state
	}
	for _, id := range ids {
		state := inspect(id)
		if state.Status != "created" || state.Pid != 0 || state.Error != "" {
			t.Fatal("both A4 targets must be clean newly created fixtures")
		}
	}
	var plan struct {
		ID, Action string
		Targets    []string
		Versions   map[string]string
	}
	mustLive(t, json.Unmarshal(cli("plan", action, "--input", string(input)), &plan))
	if plan.ID == "" || plan.Action != action || !slices.Equal(plan.Targets, ids) ||
		len(plan.Versions) != 2 || plan.Versions[good] == "" || plan.Versions[denied] == "" {
		t.Fatal("preflight did not bind both full Engine IDs")
	}
	// Take away all executable bits only after preflight, without changing
	// either container's Docker configuration. OCI must reject this start.
	mustLive(t, os.Chmod(program, 0600))
	since := time.Now()
	raw := cli("call", action, "--apply", "--plan", plan.ID, "--input", string(input))
	var result liveReceipt
	mustLive(t, json.Unmarshal(raw, &result))
	if result.ID == "" || !recordID.MatchString(result.RequestID) || result.Status != "partial" ||
		result.Action != action || !slices.Equal(result.Targets, ids) || len(result.Results) != 2 {
		t.Fatal("expected partial receipt for exactly the two preflighted Engine targets")
	}
	running, refused := inspect(good), inspect(denied)
	if running.Status != "running" || running.Pid <= 0 || refused.Status == "running" || refused.Pid != 0 ||
		!strings.Contains(strings.ToLower(refused.Error), "permission denied") {
		t.Fatal("Engine did not report one running process and the expected entrypoint permission denial")
	}
	seen := map[string]bool{}
	for _, row := range result.Results {
		want, state := "succeeded", running
		if row.Target == denied {
			want, state = "failed", refused
		}
		if !slices.Contains(ids, row.Target) || seen[row.Target] || row.Status != want ||
			row.Evidence.ID != row.Target || row.Evidence.Version == "" ||
			row.Evidence.State != state.Status || row.Evidence.Started != state.StartedAt {
			t.Fatalf("per-ID %s result does not match Engine state and start time", row.Status)
		}
		seen[row.Target] = true
	}
	starts := func() []string {
		t.Helper()
		list := s.docker(t, "events", "--since", since.UTC().Format(time.RFC3339Nano),
			"--until", time.Now().UTC().Format(time.RFC3339Nano), "--filter", "type=container",
			"--filter", "event=start", "--filter", "container="+good, "--filter", "container="+denied,
			"--format", "{{.Actor.ID}}")
		return strings.Fields(list)
	}
	if !slices.Equal(starts(), []string{good}) {
		t.Fatal("Engine event history did not show exactly one successful start")
	}
	// If the gateway were to redispatch after fixing the refusal, the second
	// container could now start. The original run must remain terminal.
	mustLive(t, os.Chmod(program, 0755))
	var expected map[string]any
	mustLive(t, json.Unmarshal(raw, &expected))
	sameReceipt := func(doc []byte) {
		t.Helper()
		var got map[string]any
		mustLive(t, json.Unmarshal(doc, &got))
		if !reflect.DeepEqual(got, expected) {
			t.Fatal("lookup or replay changed the partial receipt")
		}
	}
	sameReceipt(cli("run", "lookup", result.ID))
	sameReceipt(cli("run", "lookup", result.RequestID))
	sameReceipt(cli("call", action, "--apply", "--request-id", result.RequestID, "--input", string(input)))
	if !slices.Equal(starts(), []string{good}) || inspect(good) != running || inspect(denied) != refused {
		t.Fatal("lookup or idempotent replay changed native state or emitted another start")
	}
	s.docker(t, "start", denied)
	if recovered := inspect(denied); recovered.Status != "running" || recovered.Pid <= 0 {
		t.Fatal("restoring the executable did not clear the fixture's native start refusal")
	}
}
