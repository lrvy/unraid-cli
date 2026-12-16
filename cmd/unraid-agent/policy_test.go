package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/policy"
	"github.com/lrvy/unraid-cli/internal/server"
)

func TestLocalPolicy(t *testing.T) {
	dir := t.TempDir()
	set := func(args ...string) config.State {
		t.Helper()
		var out bytes.Buffer
		if err := policyCommand(dir, args, &out); err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(out.Bytes(), &fields); err != nil {
			t.Fatal(err)
		}
		if len(fields) != 3 || fields["mode"] == nil || fields["domains"] == nil || fields["policy_version"] == nil {
			t.Fatal("unexpected policy output fields")
		}
		var s config.State
		if err := json.Unmarshal(out.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	first := set("get")
	if first.Mode != config.RO || first.PolicyVersion != 1 {
		t.Fatalf("unexpected initial policy: %v", first)
	}
	file := filepath.Join(dir, "reader.token")
	if err := tokenCommand(dir, []string{"issue", "--out", file}, io.Discard); err != nil {
		t.Fatal(err)
	}
	before, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	only := set("set", "--only-write-domain", "docker")
	if only.PolicyVersion != before.PolicyVersion+1 {
		t.Fatal("policy version did not advance exactly once")
	}
	for _, action := range catalog.Actions {
		want := action.Domain() == "docker"
		if (only.Domains[action.Domain()] == config.RW) != want || (policy.Policy{State: only}).Visible(config.Token{}, catalog.Action{ID: action.ID, Effect: "write"}) != want {
			t.Fatalf("incorrect write scope for %s", action.ID)
		}
	}
	if same := set("set", "--only-write-domain", "docker"); !reflect.DeepEqual(same, only) {
		t.Fatal("repeat changed policy")
	}
	if got := set("get"); !reflect.DeepEqual(got, only) {
		t.Fatal("wrong readback")
	}
	for _, args := range [][]string{
		{"get", "extra"}, {"set"}, {"set", "--global", "inherit"}, {"set", "--global", "read_only", "--global", "read_write"},
		{"set", "--domain", "unknown=read_write"}, {"set", "--domain", "docker=wrong"}, {"set", "--domain", "docker=inherit", "--domain", "docker=read_only"},
		{"set", "--only-write-domain", "docker", "--domain", "vm=read_write"}, {"set", "--only-write-domain", "unknown"}, {"set", "--domain", "docker"}, {"set", "--bogus"},
	} {
		if err := policyCommand(dir, args, io.Discard); err == nil {
			t.Errorf("accepted invalid args %q", args)
		}
	}
	if got := set("get"); !reflect.DeepEqual(got, only) {
		t.Fatal("bad arguments changed policy")
	}
	next := set("set", "--global", "read_only", "--domain", "docker=inherit", "--domain", "vm=read_write")
	if next.Mode != config.RO || next.Domains["docker"] != "" || next.Domains["vm"] != config.RW || next.Domains["storage"] != config.RO || next.PolicyVersion != only.PolicyVersion+1 {
		t.Fatalf("unexpected policy: %v", next)
	}
	if (policy.Policy{State: next}).Visible(config.Token{}, catalog.Action{ID: "vm.lifecycle.start", Effect: "write"}) {
		t.Fatal("domain override bypassed the global ceiling")
	}
	last, err := config.Load(dir)
	if err != nil || !reflect.DeepEqual(before.Tokens, last.Tokens) {
		t.Fatal("existing token changed")
	}
}

func TestLocalPolicyInvalidatesPlan(t *testing.T) {
	dir := t.TempDir()
	id := strings.Repeat("a", 64)
	tokenFile := filepath.Join(dir, "operator.token")
	if err := tokenCommand(dir, []string{"issue", "--out", tokenFile, "--actions", "docker.lifecycle.stop", "--targets", id}, io.Discard); err != nil {
		t.Fatal(err)
	}
	secret, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	set := func(args ...string) {
		t.Helper()
		if err := policyCommand(dir, append([]string{"set"}, args...), io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	set("--only-write-domain", "docker")
	a, _ := adapters.NewFake()
	docker := a.Docker.(*adapters.FakeDocker)
	docker.States[id] = adapters.Container{ID: id, State: "running", Version: "1"}
	agent, err := server.NewWithAdapters(dir, "test", a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	type M = map[string]any
	call := func(method, path, key string, body M, want int) M {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, "/api/v2"+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(secret)))
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		agent.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: got %d want %d", path, w.Code, want)
		}
		var res M
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	const path = "/workflows/docker.lifecycle/"
	input := M{"target": id}
	plan := func() string {
		return call("POST", path+"plans", "", M{"action": "stop", "input": input}, 200)["id"].(string)
	}
	apply := func(p, key string, want int) M {
		return call("POST", path+"actions/stop", key, M{"input": input, "plan": p}, want)
	}
	old := plan()
	set("--domain", "vm=read_write")
	if response := apply(old, "stale", 409); response["code"] != "stale" || len(docker.Calls) != 0 {
		t.Fatal("stale plan reached native adapter")
	}
	valid := plan()
	set("--domain", "vm=read_write")
	receipt := apply(valid, "done", 200)
	if receipt["status"] != "succeeded" || len(docker.Calls) != 1 {
		t.Fatal("unchanged policy invalidated the plan")
	}
	set("--domain", "vm=read_only")
	if replay := apply(valid, "done", 200); !reflect.DeepEqual(receipt, replay) || len(docker.Calls) != 1 {
		t.Fatal("completed request dispatched twice")
	}
	if lookedUp := call("GET", "/runs/by-request/done", "", nil, 200); !reflect.DeepEqual(receipt, lookedUp) {
		t.Fatal("receipt lookup differed")
	}
}

// The helper gives each admin command its own process and file descriptor.
func TestAdminSubprocess(t *testing.T) {
	dir := os.Getenv("UNRAID_CLI_TEST_ADMIN_DIR")
	if dir == "" {
		return
	}
	var args []string
	if err := json.Unmarshal([]byte(os.Getenv("UNRAID_CLI_TEST_ADMIN_ARGS")), &args); err != nil {
		t.Fatal(err)
	}
	var err error
	switch args[0] {
	case "init-service":
		err = config.Init(dir)
	case "token":
		err = tokenCommand(dir, args[1:], io.Discard)
	case "policy":
		err = policyCommand(dir, args[1:], io.Discard)
	default:
		t.Fatal("unknown helper")
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentAdminProcesses(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh")
	var wg sync.WaitGroup
	run := func(args ...string) {
		t.Helper()
		b, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAdminSubprocess$")
			cmd.Env = append(os.Environ(), "UNRAID_CLI_TEST_ADMIN_DIR="+dir, "UNRAID_CLI_TEST_ADMIN_ARGS="+string(b), "GORACE=atexit_sleep_ms=0")
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("admin subprocess %s failed: %v %s", args[0], err, output)
			}
		})
	}
	const n = 6
	run("init-service")
	run("token", "init")
	for i := range n {
		run("token", "issue", "--out", filepath.Join(dir, fmt.Sprintf("reader-%d.token", i)))
	}
	for _, d := range []string{"docker", "vm", "storage"} {
		run("policy", "set", "--domain", d+"=read_write")
	}
	wg.Wait()
	s, err := config.Load(dir)
	// Initialization is idempotent. Each issued token and each changed domain advances the generation once.
	wantVersion := config.Default().PolicyVersion + n + 3
	if err != nil || len(s.Tokens) != n || len(s.Domains) != 3 || s.PolicyVersion != wantVersion {
		t.Fatalf("lost initial update, tokens=%d domains=%d version=%d err=%v", len(s.Tokens), len(s.Domains), s.PolicyVersion, err)
	}
	for _, token := range s.Tokens {
		run("token", "revoke", token.ID)
	}
	run("policy", "set", "--only-write-domain", "vm")
	wg.Wait()
	next, err := config.Load(dir)
	if err != nil || len(next.Tokens) != n || next.Domains["vm"] != config.RW || next.Domains["docker"] != config.RO || next.PolicyVersion != s.PolicyVersion+n+1 {
		t.Fatal("lost policy or token update")
	}
	for _, token := range next.Tokens {
		if token.Revoked == nil {
			t.Fatal("lost revocation")
		}
	}
}
