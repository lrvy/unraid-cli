//go:build linux || darwin

package docker_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/plans"
	"github.com/lrvy/unraid-cli/internal/runs"
	"github.com/lrvy/unraid-cli/internal/server"
	"github.com/lrvy/unraid-cli/internal/sim"
)

const lostStop = "docker.lifecycle.stop"

type lossGateway struct {
	base, owner, peer, ownerID string
	client                     *http.Client
}

func (g lossGateway) request(t *testing.T, method, path, token, key string, payload any, want int) []byte {
	t.Helper()
	var data []byte
	if payload != nil {
		var err error
		data, err = json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), method, g.base+"/api/v2"+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := g.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode != want {
		t.Fatalf("%s %s: HTTP %d, want %d (response read error %v)", method, path, resp.StatusCode, want, err)
	}
	return body
}

// Both the local Unix Engine model and the installed release use the same
// public Agent contract. The observer always bypasses the fault proxy.
func exerciseLostStop(t *testing.T, target string, readback bool, proxy *lostResponseProxy, restartAgent func() lossGateway,
	observe func() adapters.Container, startAgain func(), verifyStopCount func()) runs.Run {
	t.Helper()
	proxy.setReadbackAvailable(readback)
	before := observe()
	if before.ID != target || before.State != "running" || before.Started == "" {
		t.Fatal("expected a running fixture before preflight")
	}
	g := restartAgent()
	const wf = "/workflows/docker.lifecycle/"
	input := map[string]string{"target": target}
	var p plans.Plan
	if err := json.Unmarshal(g.request(t, "POST", wf+"plans", g.owner, "",
		map[string]any{"action": "stop", "input": input}, 200), &p); err != nil {
		t.Fatal(err)
	}
	if p.ID == "" || p.Action != lostStop || p.Owner != g.ownerID || !slices.Equal(p.Targets, []string{target}) || p.Versions[target] != before.Version {
		t.Fatal("preflight did not bind the observed running instance to this owner")
	}
	key := disk.ID()
	submit := map[string]any{"plan": p.ID, "input": input}
	original := g.request(t, "POST", wf+"actions/stop", g.owner, key, submit, 200)
	var rec runs.Run
	if err := json.Unmarshal(original, &rec); err != nil {
		t.Fatal(err)
	}
	stopped := observe()
	if stopped.ID != target || stopped.State != "exited" || stopped.Version == before.Version || stopped.Started != before.Started {
		t.Fatal("independent Engine readback did not confirm the exact fixture stopped")
	}
	want := "unknown"
	if readback {
		want = "succeeded"
	}
	if rec.ID != runs.ID(g.ownerID, key) || rec.RequestID != key || rec.Action != lostStop || rec.Owner != g.ownerID ||
		rec.Status != want || !slices.Equal(rec.Targets, []string{target}) || len(rec.Results) != 1 ||
		rec.Results[0].Target != target || rec.Results[0].Status != want {
		t.Fatalf("expected one %s receipt for the original request and target; got %s", want, rec.Status)
	}
	if readback {
		ev, ok := rec.Results[0].Evidence.(map[string]any)
		if !ok || ev["id"] != target || ev["state"] != "exited" || ev["version"] != stopped.Version || ev["started_at"] != stopped.Started {
			t.Fatal("receipt does not match the directly inspected stopped instance")
		}
	} else if rec.Results[0].Evidence != nil {
		t.Fatal("unobservable outcome has fabricated evidence")
	}
	once := func() {
		t.Helper()
		if a, c, d := proxy.counts(); a != 1 || c != 1 || d != 1 {
			t.Fatalf("stop attempts / upstream 204s / downstream disconnects = %d / %d / %d", a, c, d)
		}
		verifyStopCount()
	}
	once()
	// Recover observation and externally start the target again. Re-dispatching
	// the saved request now would stop a different running process.
	proxy.setReadbackAvailable(true)
	startAgain()
	running := observe()
	if running.ID != target || running.State != "running" || running.Started == before.Started {
		t.Fatal("independent restart did not produce a new running instance")
	}
	g = restartAgent()
	var expected map[string]any
	if err := json.Unmarshal(original, &expected); err != nil {
		t.Fatal(err)
	}
	same := func(reply []byte) {
		t.Helper()
		var got map[string]any
		if err := json.Unmarshal(reply, &got); err != nil || !reflect.DeepEqual(got, expected) {
			t.Fatal("durable receipt changed after Agent restart")
		}
	}
	// A token with the very same action and target grant still is not the owner.
	g.request(t, "GET", "/runs/"+rec.ID, g.peer, "", nil, 403)
	g.request(t, "GET", "/runs/by-request/"+key, g.peer, "", nil, 404)
	same(g.request(t, "GET", "/runs/"+rec.ID, g.owner, "", nil, 200))
	same(g.request(t, "GET", "/runs/by-request/"+key, g.owner, "", nil, 200))
	same(g.request(t, "POST", wf+"actions/stop", g.owner, key, submit, 200))
	if observed := observe(); observed != running {
		t.Fatal("lookup or replay altered the new container instance")
	}
	once()
	return rec
}

func TestAgentAcceptedStopLostResponse(t *testing.T) {
	for name, available := range map[string]bool{"inspect_available": true, "inspect_unavailable": false} {
		t.Run(name, func(t *testing.T) {
			engine := sim.StartEngine(t)
			target := strings.Repeat("a", 64)
			engine.Seed(target, "running")
			path := filepath.Join(filepath.Dir(engine.SocketPath()), "loss.sock")
			p := startLostResponseProxy(t, engine.SocketPath(), path, target)
			direct := adapters.NewDocker(engine.SocketPath())
			stateDir := t.TempDir()
			g := lossGateway{owner: disk.ID(), peer: disk.ID(), ownerID: disk.ID()}
			state := config.Default()
			state.Mode = config.RW
			for _, token := range []struct{ id, secret string }{{g.ownerID, g.owner}, {disk.ID(), g.peer}} {
				state.Tokens = append(state.Tokens, config.Token{ID: token.id, Hash: disk.Hash([]byte(token.secret)), Created: time.Now(),
					Actions: []string{lostStop}, Targets: []string{target}})
			}
			if err := config.Save(stateDir, state); err != nil {
				t.Fatal(err)
			}
			var active *httptest.Server
			t.Cleanup(func() {
				if active != nil {
					active.Close()
				}
			})
			restart := func() lossGateway {
				t.Helper()
				if active != nil {
					active.Close()
				}
				local, _ := adapters.NewFake()
				local.Docker = adapters.NewDocker(path)
				handler, err := server.NewWithAdapters(stateDir, "v0.1.0", local)
				if err != nil {
					t.Fatal(err)
				}
				active = httptest.NewTLSServer(handler)
				g.base, g.client = active.URL, active.Client()
				return g
			}
			exerciseLostStop(t, target, available, p, restart, func() adapters.Container {
				t.Helper()
				c, err := direct.Inspect(t.Context(), target)
				if err != nil {
					t.Fatal(err)
				}
				return c
			}, func() {
				if err := direct.Change(t.Context(), target, "start"); err != nil {
					t.Fatal(err)
				}
			}, func() {
				if got := engine.Calls("stop"); got != 1 {
					t.Fatalf("upstream Engine received %d stops", got)
				}
			})
		})
	}
}
