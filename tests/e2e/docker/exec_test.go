//go:build linux && amd64 && integration

package docker_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/config"
)

// execCreates counts native events only for the two known fixtures. A positive
// event for the allowed operation also exercises the event query used for denials.
func execCreates(t *testing.T, s managementSession, since time.Time) map[string]int {
	t.Helper()
	output := s.docker(t, "events", "--since", since.UTC().Format(time.RFC3339Nano),
		"--until", time.Now().UTC().Format(time.RFC3339Nano),
		"--filter", "type=container", "--filter", "container="+s.target, "--filter", "container="+s.sibling,
		"--format", `{"ID":{{json .Actor.ID}},"Action":{{json .Action}}}`)
	counts := map[string]int{}
	for line := range strings.SplitSeq(output, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event struct{ ID, Action string }
		mustLive(t, json.Unmarshal([]byte(line), &event))
		verb, _, _ := strings.Cut(event.Action, ":")
		if verb == "exec_create" {
			counts[event.ID]++
		}
	}
	return counts
}

func testContainerExec(t *testing.T, s managementSession, stateDir string) {
	t.Helper()
	requireAcceptanceGuest(t)
	const action = "docker.container.exec"
	argv := []string{"/usr/bin/printf", "%s", "one argument"}
	fixtureRules := [][]string{argv, {"/usr/bin/fixture-check", "nonzero"}, {"/usr/bin/fixture-check", "large-output"}, {"/usr/bin/fixture-check", "deadline"}}
	input := func(id string, command []string) map[string]any {
		return map[string]any{"target": id, "argv": command, "timeout": 15}
	}
	fixtureState := func(t *testing.T, id, name string) string {
		t.Helper()
		const template = `{"ID":{{json .Id}},"Name":{{json .Name}},"Label":{{json (index .Config.Labels "com.unraid-cli.acceptance")}},"State":{{json .State.Status}},"Pid":{{json .State.Pid}},"Started":{{json .State.StartedAt}}}`
		result := s.docker(t, "container", "inspect", "--format", template, id)
		var identity struct {
			ID, Name, Label, State, Started string
			Pid                             int
		}
		mustLive(t, json.Unmarshal([]byte(result), &identity))
		if !containerID.MatchString(id) || identity.ID != id || identity.Name != "/"+name || identity.Label != "docker" || identity.State != "running" || identity.Pid <= 0 || identity.Started == "" {
			t.Fatal("container exec requires the original running, labeled fixture")
		}
		return result
	}
	if s.target == s.sibling {
		t.Fatal("two distinct labeled fixtures are required")
	}
	targetState := fixtureState(t, s.target, targetName)
	siblingState := fixtureState(t, s.sibling, siblingName)
	state, err := config.Load(stateDir)
	mustLive(t, err)
	if len(state.ContainerAllowlist[s.target]) != 0 || len(state.ContainerAllowlist[s.sibling]) != 0 {
		t.Fatal("unexpected pre-existing fixture exec rules")
	}
	call, token := s.issueWithToken(t, []string{action}, []string{s.target, s.sibling})
	siblingOnly, siblingToken := s.issueWithToken(t, []string{action}, []string{s.sibling})
	since := time.Now()
	assertDenied := func(t *testing.T, do managementCall, tokenPath, id string, command []string, visible bool) {
		t.Helper()
		in := input(id, command)
		stderr := string(do(t, 2, "docker.container", "exec", in, true))
		if visible {
			requestID, message, ok := strings.Cut(stderr, "\n")
			if !ok || !recordID.MatchString(requestID) || message != "agent returned HTTP 403" {
				t.Fatal("expected a request ID and a CLI preflight denial")
			}
		} else if stderr != "unknown or unauthorized action" {
			t.Fatal("expected the CLI to reject the action during discovery")
		}

		// Exercise authorization independently of OpenAPI filtering, with the
		// CLI's own token, the same input and the agent's private test CA.
		body, err := json.Marshal(map[string]any{"action": "exec", "input": in})
		mustLive(t, err)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.agentURL+"/api/v2/workflows/docker.container/plans", bytes.NewReader(body))
		mustLive(t, err)
		key, err := os.ReadFile(tokenPath)
		mustLive(t, err)
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(key)))
		req.Header.Set("Content-Type", "application/json")
		resp, err := s.agentClient.Do(req)
		mustLive(t, err)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("direct container exec preflight HTTP %d, want 403", resp.StatusCode)
		}
		var denial struct{ Code, Message string }
		mustLive(t, json.NewDecoder(resp.Body).Decode(&denial))
		if denial.Code != "forbidden" || denial.Message != "not authorized" {
			t.Fatal("expected a scope or command-policy denial from the agent")
		}
	}
	t.Run("no_rule", func(t *testing.T) { assertDenied(t, call, token, s.target, argv, false) })

	// Install only the exact fixture commands in the guest's private agent state. Keep
	// the host command policy and the sibling's command policy independent.
	err = config.WithLockedState(stateDir, func(st config.State) error {
		if len(st.ContainerAllowlist[s.target]) != 0 {
			return errors.New("fixture target already has an exec rule")
		}
		if st.ContainerAllowlist == nil {
			st.ContainerAllowlist = map[string][][]string{}
		}
		st.ContainerAllowlist[s.target] = fixtureRules
		st.PolicyVersion++
		return config.Save(stateDir, st)
	})
	mustLive(t, err)
	t.Cleanup(func() {
		err := config.WithLockedState(stateDir, func(st config.State) error {
			rules := slices.DeleteFunc(st.ContainerAllowlist[s.target], func(rule []string) bool {
				return slices.ContainsFunc(fixtureRules, func(fixture []string) bool { return slices.Equal(fixture, rule) })
			})
			if len(rules) == 0 {
				delete(st.ContainerAllowlist, s.target)
			} else {
				st.ContainerAllowlist[s.target] = rules
			}
			st.PolicyVersion++
			return config.Save(stateDir, st)
		})
		if err != nil {
			t.Error("could not remove the temporary fixture exec rule")
		}
	})
	t.Run("different_argument", func(t *testing.T) {
		assertDenied(t, call, token, s.target, []string{"/usr/bin/printf", "%s", "other argument"}, true)
	})
	t.Run("sibling_has_no_rule", func(t *testing.T) { assertDenied(t, call, token, s.sibling, argv, true) })
	t.Run("token_lacks_target", func(t *testing.T) { assertDenied(t, siblingOnly, siblingToken, s.target, argv, false) })
	t.Run("no_denied_exec_created", func(t *testing.T) {
		if len(execCreates(t, s, since)) != 0 {
			t.Fatal("denied command created a native exec instance")
		}
	})
	for _, tc := range []struct {
		name, status, stdout, stderr string
		command                      []string
		seconds, exit                int
		truncated, timedOut          bool
	}{
		{"allowed_read_only_command", "succeeded", "one argument", "", argv, 15, 0, false, false},
		{"nonzero_exit", "failed", "", "fixture exit seven", fixtureRules[1], 15, 7, false, false},
		{"output_truncation", "succeeded", strings.Repeat("x", 64<<10), "", fixtureRules[2], 15, 0, true, false},
		{"command_deadline", "failed", "fixture started", "", fixtureRules[3], 5, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := time.Now()
			data := input(s.target, tc.command)
			data["timeout"] = tc.seconds
			raw := call(t, 0, "docker.container", "exec", data, true)
			var receipt struct {
				ID, Action, Status string
				RequestID          string `json:"request_id"`
				Targets            []string
				Results            []struct {
					Target, Status string
					Evidence       struct {
						ExitCode           *int `json:"exit_code"`
						Stdout, Stderr     *string
						Timeout, Truncated *bool
						TimeoutReason      string `json:"timeout_reason"`
					}
				}
			}
			mustLive(t, json.Unmarshal(raw, &receipt))
			if receipt.ID == "" || !recordID.MatchString(receipt.RequestID) || receipt.Action != action || !slices.Equal(receipt.Targets, []string{s.target}) || len(receipt.Results) != 1 {
				t.Fatal("invalid scoped exec receipt")
			}
			row := receipt.Results[0]
			if receipt.Status != tc.status || row.Status != tc.status || row.Target != s.target {
				t.Fatalf("exec reported run %q, target %q", receipt.Status, row.Status)
			}
			ev := row.Evidence
			if ev.Stdout == nil || *ev.Stdout != tc.stdout || ev.Stderr == nil || *ev.Stderr != tc.stderr {
				t.Fatal("unexpected exec output streams or capture length")
			}
			if ev.Timeout == nil || *ev.Timeout != tc.timedOut || ev.Truncated == nil || *ev.Truncated != tc.truncated {
				t.Fatal("unexpected timeout or truncation state")
			}
			if tc.timedOut {
				if ev.ExitCode != nil || ev.TimeoutReason == "" {
					t.Fatal("missing timeout reason or unverified exit code")
				}
			} else if ev.ExitCode == nil || *ev.ExitCode != tc.exit {
				t.Fatal("unexpected native exit code")
			}
			counts := execCreates(t, s, started)
			if len(counts) != 1 || counts[s.target] != 1 {
				t.Fatal("expected exactly one native exec on the approved target")
			}
			// Engine removes completed execs from the container's active exec IDs.
			for end := time.Now().Add(6 * time.Second); ; {
				var active []string
				mustLive(t, json.Unmarshal([]byte(s.docker(t, "inspect", "--format", "{{json .ExecIDs}}", s.target)), &active))
				if len(active) == 0 {
					break
				}
				if time.Now().After(end) {
					t.Fatal("fixture command still active after returning its receipt")
				}
				time.Sleep(100 * time.Millisecond)
			}
		})
	}
	if fixtureState(t, s.target, targetName) != targetState || fixtureState(t, s.sibling, siblingName) != siblingState {
		t.Fatal("read-only exec changed a fixture's primary process or lifecycle state")
	}
}
