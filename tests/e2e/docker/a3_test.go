//go:build linux && amd64 && integration

package docker_test

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/plans"
)

func testA3RejectedPlans(t *testing.T, s managementSession, trusted []string, cert, key string) {
	socket := requireAcceptanceGuest(t)
	const action = "docker.lifecycle.start"
	const label = "a3-plans"
	name := "a3-" + disk.ID()
	id := s.docker(t, "create", "--network=none", "--pull=never", "--name", name,
		"--label", acceptanceLabel+"="+label, "cli-test-image:local", "/fixture")
	if !containerID.MatchString(id) || id == s.target || id == s.sibling {
		t.Fatal("unexpected A3 fixture ID")
	}
	t.Cleanup(func() {
		if !os.SameFile(socket, requireAcceptanceGuest(t)) || s.docker(t, "inspect", "--format",
			`{{index .Config.Labels "com.unraid-cli.acceptance"}}`, id) != label {
			t.Fatal("A3 fixture identity changed before cleanup")
		}
		s.docker(t, "rm", "--force", id)
	})

	// Policy revisions and receipts belong to this temporary Agent instance.
	// The guest's shared management Agent retains its original policy and grants.
	stateDir := t.TempDir()
	admin := func(args ...string) []byte {
		body, _ := liveCommand(t, trusted, 0, liveAgent, append([]string{"--state-dir", stateDir}, args...)...)
		return body
	}
	admin("token", "init")
	admin("policy", "set", "--only-write-domain", "docker")
	token := filepath.Join(stateDir, "a3.token")
	admin("token", "issue", "--actions", action, "--targets", id, "--out", token)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	mustLive(t, err)
	addr := listener.Addr().String()
	mustLive(t, listener.Close())
	base := "https://" + addr
	process := exec.Command(liveAgent, "--state-dir", stateDir, "--adapters", "native", "--listen", addr, "--tls-cert", cert, "--tls-key", key)
	process.Env = trusted
	mustLive(t, process.Start())
	t.Cleanup(func() { _ = process.Process.Kill(); _ = process.Wait() })
	ready := false
	for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); {
		response, e := s.agentClient.Get(base + "/api/v2/info")
		if e == nil {
			response.Body.Close()
			if response.StatusCode != http.StatusUnauthorized {
				t.Fatal("private A3 Agent accepted anonymous startup probe")
			}
			ready = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		t.Fatal("private A3 Agent did not become ready")
	}
	cli := func(t *testing.T, wantExit int, args ...string) ([]byte, string) {
		t.Helper()
		opts := append([]string{"--json", "--server", base, "--token-file", token}, args...)
		return liveCommand(t, trusted, wantExit, liveCLI, opts...)
	}
	input := `{"target":"` + id + `"}`
	makePlan := func(t *testing.T) plans.Plan {
		t.Helper()
		b, _ := cli(t, 0, "plan", action, "--input", input)
		var p plans.Plan
		mustLive(t, json.Unmarshal(b, &p))
		if p.ID == "" || p.Action != action || !slices.Equal(p.Targets, []string{id}) || p.Versions[id] == "" || !p.Expires.After(time.Now()) {
			t.Fatal("target or expiry missing from live plan")
		}
		return p
	}
	since := time.Now()
	startEvents := func(t *testing.T) []string {
		t.Helper()
		return strings.Fields(s.docker(t, "events", "--since", since.UTC().Format(time.RFC3339Nano),
			"--until", time.Now().UTC().Format(time.RFC3339Nano), "--filter", "type=container", "--filter", "event=start",
			"--filter", "container="+id, "--format", "{{.Actor.ID}}"))
	}
	current := func(t *testing.T) string {
		t.Helper()
		return s.docker(t, "inspect", "--format", `{{.Id}} {{.Name}} {{json .State}}`, id)
	}
	rejected := func(t *testing.T, p plans.Plan, status string) {
		t.Helper()
		before := current(t)
		requestID := disk.ID()
		_, message := cli(t, 3, "call", action, "--input", input, "--plan", p.ID, "--apply", "--request-id", requestID)
		if !strings.Contains(message, "agent returned HTTP "+status) {
			t.Fatalf("expected HTTP %s for rejected original plan", status)
		}
		_, lookup := cli(t, 3, "run", "lookup", requestID)
		if !strings.Contains(lookup, "agent returned HTTP 404") {
			t.Fatal("rejected request unexpectedly produced a run")
		}
		if current(t) != before || len(startEvents(t)) != 0 {
			t.Fatal("rejected plan changed native container state or emitted a start")
		}
	}

	t.Run("changed_target", func(t *testing.T) {
		old := makePlan(t)
		s.docker(t, "rename", id, name+"-renamed")
		if s.docker(t, "inspect", "--format", "{{.Name}}", id) != "/"+name+"-renamed" {
			t.Fatal("target rename not observed")
		}
		newer := makePlan(t)
		if newer.Versions[id] == old.Versions[id] || newer.PolicyVersion != old.PolicyVersion {
			t.Fatal("target version did not change independently of policy")
		}
		rejected(t, old, "409")
	})
	t.Run("changed_policy", func(t *testing.T) {
		old := makePlan(t)
		admin("policy", "set", "--domain", "docker=read_only")
		admin("policy", "set", "--domain", "docker=read_write")
		newer := makePlan(t)
		if newer.PolicyVersion <= old.PolicyVersion || newer.Versions[id] != old.Versions[id] {
			t.Fatal("policy revision did not change independently of target")
		}
		rejected(t, old, "409")
	})
	if os.Getenv("UNRAID_CLI_A3_WAIT_EXPIRY") == "1" {
		t.Run("expired", func(t *testing.T) {
			p := makePlan(t)
			remaining := time.Until(p.Expires)
			if remaining < 4*time.Minute || remaining > 6*time.Minute {
				t.Fatalf("unexpected native plan lifetime %s", remaining)
			}
			t.Logf("waiting for original plan expiry at %s", p.Expires.UTC().Format(time.RFC3339))
			select {
			case <-time.After(remaining + 100*time.Millisecond):
			case <-t.Context().Done():
				t.Fatal("interrupted before original plan expired")
			}
			rejected(t, p, "410")
		})
	}

	// Positive control for the event filter and the scope used in all denials.
	p := makePlan(t)
	raw, _ := cli(t, 0, "call", action, "--input", input, "--plan", p.ID, "--apply")
	var result liveReceipt
	mustLive(t, json.Unmarshal(raw, &result))
	if result.Status != "succeeded" || len(result.Results) != 1 || result.Results[0].Evidence.ID != id ||
		s.docker(t, "inspect", "--format", "{{.State.Running}}", id) != "true" || !slices.Equal(startEvents(t), []string{id}) {
		t.Fatal("fresh plan did not produce exactly one native start for the fixture")
	}
}
