//go:build linux && amd64 && integration

package docker_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

type batchContainer struct {
	ID, Name, Label string
	State           struct {
		Status, StartedAt, FinishedAt string
		Pid                           int
		Paused                        bool
	}
}

func testBatch(t *testing.T, s managementSession) {
	t.Helper()
	originalSocket := requireAcceptanceGuest(t)
	if !containerID.MatchString(s.target) || !containerID.MatchString(s.sibling) || s.target == s.sibling {
		t.Fatal("batch fixture requires two distinct original container IDs")
	}
	expectedNames := map[string]string{s.target: "/" + targetName, s.sibling: "/" + siblingName}
	// Collection tokens can address every eligible container on the daemon.
	// Check the entire inventory before every request; a label-filtered list
	// would hide an unrelated container eligible for the same operation.
	snapshot := func(t *testing.T) map[string]batchContainer {
		t.Helper()
		socket, err := os.Lstat(dockerSocket)
		mustLive(t, err)
		if socket.Mode().Type() != os.ModeSocket || !os.SameFile(originalSocket, socket) {
			t.Fatal("Docker socket changed during batch acceptance")
		}
		ids := strings.Fields(s.docker(t, "container", "ls", "--all", "--no-trunc", "--format", "{{.ID}}"))
		if len(ids) != 2 || ids[0] == ids[1] || expectedNames[ids[0]] == "" || expectedNames[ids[1]] == "" {
			t.Fatal("refusing batch operation: Engine inventory must contain exactly the two authorized fixtures")
		}
		containers := make(map[string]batchContainer, len(ids))
		const format = `{"ID":{{json .Id}},"Name":{{json .Name}},"Label":{{json (index .Config.Labels "com.unraid-cli.acceptance")}},"State":{{json .State}}}`
		for _, id := range ids {
			raw := s.docker(t, "container", "inspect", "--format", format, id)
			var row batchContainer
			mustLive(t, json.Unmarshal([]byte(raw), &row))
			if row.ID != id || row.Name != expectedNames[id] || row.Label != "docker" {
				t.Fatal("refusing batch operation: container ID, canonical name, or dedicated label changed")
			}
			containers[id] = row
		}
		return containers
	}
	verbs := []string{"stop_all", "start_all", "pause_all", "unpause_all"}
	actions := make([]string, 0, len(verbs))
	for _, verb := range verbs {
		actions = append(actions, "docker.containers."+verb)
	}
	snapshot(t)
	scoped := s.issue(t, actions, []string{s.target})
	batch := s.issue(t, actions, nil)

	t.Run("scoped_token_denied", func(t *testing.T) {
		before := snapshot(t)
		if before[s.target].State.Status != "running" || before[s.sibling].State.Status != "running" {
			t.Fatal("two running containers required for stop denial check")
		}
		denial := scoped(t, 2, "docker.containers", "stop_all", map[string]any{}, true)
		// The CLI normally rejects this at filtered action discovery. A backend
		// 403 is also an explicit scope denial if discovery has already run.
		if !bytes.Contains(denial, []byte("unknown or unauthorized action")) && !bytes.Contains(denial, []byte("HTTP 403")) {
			t.Fatal("individual target token did not receive an authorization denial")
		}
		if !maps.Equal(before, snapshot(t)) {
			t.Fatal("denied batch altered an Engine container")
		}
	})

	transitions := []struct{ verb, before, after string }{
		{"stop_all", "running", "exited"},
		{"start_all", "exited", "running"},
		{"pause_all", "running", "paused"},
		{"unpause_all", "paused", "running"},
	}
	for _, step := range transitions {
		t.Run(step.verb, func(t *testing.T) {
			before := snapshot(t)
			for _, row := range before {
				if row.State.Status != step.before {
					t.Fatalf("%s requires both fixtures to be %s", step.verb, step.before)
				}
			}
			doc := batch(t, 0, "docker.containers", step.verb, map[string]any{}, true)
			var receipt liveReceipt
			mustLive(t, json.Unmarshal(doc, &receipt))
			if receipt.ID == "" || !recordID.MatchString(receipt.RequestID) || receipt.Action != "docker.containers."+step.verb ||
				receipt.Status != "succeeded" || !slices.Equal(receipt.Targets, []string{"*"}) || len(receipt.Results) != 2 {
				t.Fatalf("%s did not return a completed collection receipt with two results", step.verb)
			}
			after := snapshot(t)
			seen := make(map[string]bool, len(after))
			for _, result := range receipt.Results {
				row, ok := after[result.Target]
				if !ok || seen[result.Target] {
					t.Fatal("batch returned an unexpected or duplicate container")
				}
				seen[result.Target] = true
				if result.Status != "succeeded" || result.Evidence.ID != row.ID || result.Evidence.Version == "" ||
					result.Evidence.State != step.after || row.State.Status != step.after ||
					result.Evidence.Started != row.State.StartedAt || row.State.Paused != (step.after == "paused") {
					t.Fatalf("%s receipt disagrees with Engine state for fixture %s", step.verb, row.Name)
				}
				previous := before[row.ID].State
				if step.verb == "start_all" {
					started, err := time.Parse(time.RFC3339Nano, row.State.StartedAt)
					mustLive(t, err)
					earlier, err := time.Parse(time.RFC3339Nano, previous.StartedAt)
					mustLive(t, err)
					if !started.After(earlier) || row.State.Pid <= 0 {
						t.Fatal("start_all did not start a new process for each fixture")
					}
				} else if previous.StartedAt != row.State.StartedAt {
					t.Fatalf("%s unexpectedly restarted fixture %s", step.verb, row.Name)
				}
				if (step.verb == "pause_all" || step.verb == "unpause_all") && (row.State.Pid <= 0 || row.State.Pid != previous.Pid) {
					t.Fatalf("%s changed the fixture process identity", step.verb)
				}
			}
		})
	}
	for _, row := range snapshot(t) {
		if row.State.Status != "running" || row.State.Paused || row.State.Pid <= 0 {
			t.Fatal("both fixtures must be running after batch acceptance")
		}
	}
}
