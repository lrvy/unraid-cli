package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func testUIRuntime(t *testing.T) (adminRuntime, string, serviceCfg) {
	t.Helper()
	dir := t.TempDir()
	c := serviceCfg{"enable", filepath.Join(dir, "state"), "127.0.0.1:9443", "", "", ""}
	original := []byte("# local settings\nCUSTOM_FLAG='preserve this'\n")
	b, e := renderServiceConfig(original, c)
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, "service.cfg")
	if e = os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
	if e = config.Init(c.StateDir); e != nil {
		t.Fatal(e)
	}
	return adminRuntime{path, filepath.Join(dir, "webui.lock"), func(op string) error { return nil }}, path, c
}
func callUI(t *testing.T, a adminRuntime, args map[string]any) (map[string]any, error) {
	t.Helper()
	b, e := json.Marshal(args)
	if e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	e = a.webui(bytes.NewReader(b), &out)
	if e != nil {
		return nil, e
	}
	var result map[string]any
	if e = json.Unmarshal(out.Bytes(), &result); e != nil {
		t.Fatal("invalid UI response", e)
	}
	return result, nil
}

func TestUIEndpointAtomicRollback(t *testing.T) {
	a, path, _ := testUIRuntime(t)
	initial, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	state, e := callUI(t, a, map[string]any{"op": "state"})
	if e != nil {
		t.Fatal(e)
	}
	key := filepath.Join(t.TempDir(), "restricted key")
	if e = os.WriteFile(key, []byte("test-key-material"), 0600); e != nil {
		t.Fatal(e)
	}
	q := map[string]any{"op": "endpoint", "expected": state["generation"], "service": "enable", "listen": "127.0.0.1:9943", "tls_cert": "", "tls_key": "", "graphql_key_file": key}
	var calls []string
	a.rc = func(mode string) error {
		calls = append(calls, mode)
		if mode == "restart" {
			c, _, e := readServiceConfig(path)
			if e != nil {
				t.Fatal(e)
			}
			if c.Listen == "127.0.0.1:9943" {
				return errors.New("simulated bind failure")
			}
		}
		return nil
	}
	if _, e = callUI(t, a, q); e == nil || !slices.Equal(calls, []string{"status", "restart", "restart"}) {
		t.Fatal("rollback", e, calls)
	}
	now, _ := os.ReadFile(path)
	if !bytes.Equal(initial, now) {
		t.Fatal("previous settings were lost")
	}
	a.rc = func(string) error { return nil }
	q["listen"] = "0.0.0.0:9943"
	if _, e = callUI(t, a, q); e == nil {
		t.Fatal("public plaintext endpoint accepted")
	}
	q["listen"] = "127.0.0.1:9943"
	if _, e = callUI(t, a, q); e != nil {
		t.Fatal(e)
	}
	c, b, e := readServiceConfig(path)
	if e != nil || c.GraphKey != key || !bytes.Contains(b, []byte("CUSTOM_FLAG='preserve this'")) || bytes.Contains(b, []byte("test-key-material")) {
		t.Fatal("config round trip")
	}
	if _, e = callUI(t, a, q); e == nil {
		t.Fatal("stale endpoint edit")
	}
}
func TestUIGrantsAndSecretDelivery(t *testing.T) {
	a, _, c := testUIRuntime(t)
	q := map[string]any{"op": "issue", "label": "reader", "actions": []string{"system.info.get"}, "targets": []string{"host"}}
	issued, e := callUI(t, a, q)
	if e != nil {
		t.Fatal(e)
	}
	id := issued["id"].(string)
	old := issued["token"].(string)
	if len(old) != 64 {
		t.Fatal("bad token")
	}
	state, e := config.Load(c.StateDir)
	if e != nil || len(state.Tokens) != 1 || state.Tokens[0].Hash != disk.Hash([]byte(old)) {
		t.Fatal("token not registered")
	}
	view, e := callUI(t, a, map[string]any{"op": "state"})
	if e != nil {
		t.Fatal(e)
	}
	js, _ := json.Marshal(view)
	if bytes.Contains(js, []byte(old)) || bytes.Contains(js, []byte(state.Tokens[0].Hash)) {
		t.Fatal("state disclosed credential")
	}
	rotated, e := callUI(t, a, map[string]any{"op": "rotate", "id": id})
	if e != nil || rotated["token"] == old || rotated["id"] != id {
		t.Fatal("rotate failed", e)
	}
	state, e = config.Load(c.StateDir)
	if e != nil || state.Tokens[0].Hash != disk.Hash([]byte(rotated["token"].(string))) || !slices.Equal(state.Tokens[0].Targets, []string{"host"}) {
		t.Fatal("rotation changed grants")
	}
	if _, e = callUI(t, a, map[string]any{"op": "revoke", "id": id}); e != nil {
		t.Fatal(e)
	}
	if _, e = callUI(t, a, map[string]any{"op": "rotate", "id": id}); e == nil {
		t.Fatal("rotated revoked record")
	}
	view, e = callUI(t, a, map[string]any{"op": "state"})
	if e != nil {
		t.Fatal(e)
	}
	policy := map[string]any{"op": "policy", "global": "read_write", "domains": map[string]string{"software": "read_only"}, "policy_version": view["policy_version"]}
	if _, e = callUI(t, a, policy); e != nil {
		t.Fatal(e)
	}
	if _, e = callUI(t, a, policy); e == nil {
		t.Fatal("stale policy")
	}
	state, e = config.Load(c.StateDir)
	if e != nil || state.Mode != "read_write" || state.Domains["software"] != "read_only" || state.Tokens[0].Revoked == nil {
		t.Fatal("policy or revocation not persisted")
	}
	var out bytes.Buffer
	if e = tokenCommand(c.StateDir, []string{"list"}, &out); e != nil || strings.Contains(out.String(), "sha256") || !strings.Contains(out.String(), id) {
		t.Fatal("token list metadata")
	}
}

func TestUIUpdateTokenGrants(t *testing.T) {
	actions := []any{"system.info.get", "docker.inspect.get"}
	targets := []any{"host", "container:" + strings.Repeat("a", 64)}
	for _, tc := range []struct {
		name                   string
		oldActions, oldTargets []any
		actions, targets       []any
		versionBump            uint64
	}{
		{"narrow", actions, targets, actions[:1], targets[:1], 1},
		{"widen actions", actions[:1], targets[:1], actions, targets[:1], 1},
		{"widen targets", actions, targets[:1], actions, targets, 1},
		{"no-op", actions, targets, actions, targets, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, c := testUIRuntime(t)
			issued, e := callUI(t, a, map[string]any{"op": "issue", "actions": tc.oldActions, "targets": tc.oldTargets})
			if e != nil {
				t.Fatal(e)
			}
			id := issued["id"]
			initial, e := config.Load(c.StateDir)
			if e != nil {
				t.Fatal(e)
			}
			got, e := callUI(t, a, map[string]any{"op": "update", "id": id, "actions": tc.actions, "targets": tc.targets})
			if e != nil {
				t.Fatal(e)
			}
			want := map[string]any{"updated": true, "id": id, "actions": tc.actions, "targets": tc.targets}
			if !reflect.DeepEqual(got, want) {
				t.Fatal("expected only the update status, token ID and new grants")
			}
			view, e := callUI(t, a, map[string]any{"op": "state"})
			if e != nil {
				t.Fatal(e)
			}
			token := view["tokens"].([]any)[0].(map[string]any)
			if token["id"] != id || !reflect.DeepEqual(token["actions"], tc.actions) || !reflect.DeepEqual(token["targets"], tc.targets) {
				t.Fatal("state did not reflect updated grants")
			}
			if version := initial.PolicyVersion + tc.versionBump; view["policy_version"] != float64(version) {
				t.Fatalf("policy version = %v, want %d", view["policy_version"], version)
			}
			final, e := config.Load(c.StateDir)
			if e != nil || final.Tokens[0].Hash != initial.Tokens[0].Hash {
				t.Fatal("update changed the credential", e)
			}
		})
	}
}

func TestUIUpdateTokenGrantsRejected(t *testing.T) {
	a, _, c := testUIRuntime(t)
	actions := []string{"system.info.get"}
	targets := []string{"host"}
	issue := map[string]any{"op": "issue", "actions": actions, "targets": targets}
	active, e := callUI(t, a, issue)
	if e != nil {
		t.Fatal(e)
	}
	revoked, e := callUI(t, a, issue)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = callUI(t, a, map[string]any{"op": "revoke", "id": revoked["id"]}); e != nil {
		t.Fatal(e)
	}
	before, e := config.Load(c.StateDir)
	if e != nil {
		t.Fatal(e)
	}
	id := active["id"]
	for name, q := range map[string]map[string]any{
		"empty actions":   {"id": id, "actions": []string{}, "targets": targets},
		"invalid action":  {"id": id, "actions": []string{"system.info.get", "unknown"}, "targets": targets},
		"missing targets": {"id": id, "actions": actions},
		"empty targets":   {"id": id, "actions": actions, "targets": []string{}},
		"invalid target":  {"id": id, "actions": actions, "targets": []string{"host", "../invalid"}},
		"unknown id":      {"id": "unknown", "actions": actions, "targets": targets},
		"revoked id":      {"id": revoked["id"], "actions": actions, "targets": targets},
	} {
		t.Run(name, func(t *testing.T) {
			q["op"] = "update"
			if _, e := callUI(t, a, q); e == nil {
				t.Fatal("accepted invalid grant update")
			}
		})
	}
	after, e := config.Load(c.StateDir)
	if e != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("rejected update changed state", e)
	}
}
