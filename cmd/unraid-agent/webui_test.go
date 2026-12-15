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

	"github.com/lrvy/unraid-cli/internal/catalog"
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
			var grants []any
			for _, action := range tc.actions {
				grants = append(grants, map[string]any{"action": action, "targets": tc.targets})
			}
			want := map[string]any{"updated": true, "id": id, "actions": tc.actions, "targets": tc.targets, "grants": grants}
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

func TestUIPairedGrants(t *testing.T) {
	a, _, c := testUIRuntime(t)
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	inspect := map[string]any{"action": "docker.inspect.get", "targets": []any{first}}
	stop := map[string]any{"action": "docker.lifecycle.stop", "targets": []any{second}}
	grants := []any{inspect, stop}
	issued, err := callUI(t, a, map[string]any{"op": "issue", "grants": grants})
	if err != nil || !reflect.DeepEqual(issued["grants"], grants) {
		t.Fatal("issue did not preserve explicit grants", err)
	}
	initial, err := config.Load(c.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	id := issued["id"]
	actions := []any{inspect["action"], stop["action"]}
	targets := []any{first, second}
	// Widen inspect only. Neither flattened summary changes.
	wider := []any{map[string]any{"action": inspect["action"], "targets": targets}, stop}
	update := map[string]any{"op": "update", "id": id, "grants": wider}
	for range 2 {
		got, err := callUI(t, a, update)
		want := map[string]any{"updated": true, "id": id, "actions": actions, "targets": targets, "grants": wider}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("incorrect update response", err)
		}
		view, err := callUI(t, a, map[string]any{"op": "state"})
		if err != nil || view["policy_version"] != float64(initial.PolicyVersion+1) || !reflect.DeepEqual(view["tokens"].([]any)[0].(map[string]any)["grants"], wider) {
			t.Fatal("update or no-op did not preserve grant pairs and version", err)
		}
	}
	// A legacy update explicitly restores the product, not the old pairing.
	update = map[string]any{"op": "update", "id": id, "actions": actions, "targets": targets}
	got, err := callUI(t, a, update)
	product := []any{wider[0], map[string]any{"action": stop["action"], "targets": targets}}
	if err != nil || !reflect.DeepEqual(got["grants"], product) {
		t.Fatal("legacy update did not report the Cartesian product", err)
	}
	final, err := config.Load(c.StateDir)
	if err != nil || final.PolicyVersion != initial.PolicyVersion+2 || initial.Tokens[0].Hash != final.Tokens[0].Hash || len(final.Tokens[0].Grants) != 2 || !slices.Equal(final.Tokens[0].Grants[1].Targets, []string{first, second}) {
		t.Fatal("legacy update lost a grant, changed the credential or missed a version bump", err)
	}
}

func TestUIRejectsInvalidGrants(t *testing.T) {
	a, _, c := testUIRuntime(t)
	host := config.Grant{Action: "system.info.get", Targets: []string{"host"}}
	issued, err := callUI(t, a, map[string]any{"op": "issue", "grants": []config.Grant{host}})
	if err != nil {
		t.Fatal(err)
	}
	before, err := config.Load(c.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"issue", "update"} {
		for _, grants := range [][]config.Grant{
			{}, {host, host}, {{Action: "unknown", Targets: host.Targets}},
			{host, {Action: "docker.inspect.get", Targets: host.Targets}},
			{{Action: host.Action}}, {{Action: host.Action, Targets: []string{}}},
		} {
			_, err := callUI(t, a, map[string]any{
				"op": op, "id": issued["id"], "grants": grants,
			})
			if err == nil {
				t.Fatalf("%s accepted invalid grants %v", op, grants)
			}
		}
	}
	after, err := config.Load(c.StateDir)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("invalid grants changed state", err)
	}
}

func TestUIGroupPickerAndTemplateUpdate(t *testing.T) {
	a, _, c := testUIRuntime(t)
	issued, err := callUI(t, a, map[string]any{"op": "issue", "groups": []string{"docker:read"}})
	if err != nil {
		t.Fatal(err)
	}
	view, err := callUI(t, a, map[string]any{"op": "state"})
	if err != nil {
		t.Fatal(err)
	}
	groups := view["permission_groups"].([]any)
	if len(groups) != len(catalog.PermissionGroups()) {
		t.Fatal("missing permission groups")
	}
	for i, g := range catalog.PermissionGroups() {
		row := groups[i].(map[string]any)
		if row["id"] != g.ID || row["title"] != g.Title || row["domain"] != g.Domain || row["effect"] != g.Effect || row["action_count"] != float64(len(g.Actions)) || len(row["actions"].([]any)) != len(g.Actions) {
			t.Fatalf("incomplete picker metadata for %s", g.ID)
		}
	}
	token := view["tokens"].([]any)[0].(map[string]any)
	if !reflect.DeepEqual(token["groups"], []any{"docker:read"}) || !reflect.DeepEqual(token["grants"], issued["grants"]) {
		t.Fatal("state omitted group selection or effective grants")
	}
	var preset []any
	for _, entry := range view["token_templates"].([]any) {
		item := entry.(map[string]any)
		if item["id"] == "storage" {
			preset = item["groups"].([]any)
		}
	}
	if !reflect.DeepEqual(preset, []any{"storage:write", "shares:write"}) {
		t.Fatal("missing storage template")
	}
	for _, selection := range [][]any{preset, preset, {preset[1], preset[0], preset[1]}} {
		update := map[string]any{"op": "update", "id": issued["id"], "groups": selection}
		response, err := callUI(t, a, update)
		if err != nil || !reflect.DeepEqual(response["groups"], preset) || reflect.DeepEqual(response["grants"], issued["grants"]) {
			t.Fatal("template did not replace grants", err)
		}
	}
	state, err := config.Load(c.StateDir)
	if err != nil || float64(state.PolicyVersion) != view["policy_version"].(float64)+1 || state.Tokens[0].Hash != disk.Hash([]byte(issued["token"].(string))) {
		t.Fatal("wrong version or changed credential", err)
	}
	want, _ := catalog.ExpandGroups([]string{"storage:write", "shares:write"})
	got := state.Tokens[0].EffectiveGrants()
	if len(got) != len(want) {
		t.Fatal("unexpected effective grant count")
	}
	for i, g := range got {
		if g.Action != want[i] || !g.AllTargets() {
			t.Fatalf("unexpected template grant: %+v", g)
		}
	}
	// A restricted picker selection uses the legacy action/target form alone.
	_, err = callUI(t, a, map[string]any{"op": "update", "id": issued["id"], "actions": want, "targets": []string{"share:media"}})
	if err != nil {
		t.Fatal(err)
	}
	state, err = config.Load(c.StateDir)
	if err != nil || state.Tokens[0].Groups != nil || !slices.Equal(state.Tokens[0].Targets, []string{"share:media"}) {
		t.Fatal("legacy replacement retained group access", err)
	}
	// Switching back must clear every legacy field, not just the action list.
	back, err := callUI(t, a, map[string]any{"op": "update", "id": issued["id"], "groups": []string{"docker:read"}})
	if err != nil || !reflect.DeepEqual(back["grants"], issued["grants"]) {
		t.Fatal("could not restore Docker reads after a restricted assignment", err)
	}
}

func TestUIRejectsMixedPermissions(t *testing.T) {
	a, _, c := testUIRuntime(t)
	groups := []string{"docker:read"}
	grants := []config.Grant{{Action: "system.info.get", Targets: []string{"host"}}}
	issued, err := callUI(t, a, map[string]any{"op": "issue", "grants": grants})
	if err != nil {
		t.Fatal(err)
	}
	before, err := config.Load(c.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"issue", "update"} {
		for _, q := range []map[string]any{
			{"groups": groups, "grants": grants},
			{"groups": groups, "actions": []string{"system.info.get"}},
			{"groups": groups, "targets": []string{"host"}},
			{"grants": grants, "actions": []string{"system.info.get"}, "targets": []string{"host"}},
		} {
			q["op"], q["id"] = op, issued["id"]
			if _, err := callUI(t, a, q); err == nil || err.Error() != "invalid token grants" {
				t.Fatalf("%s mixed permission forms: %v", op, err)
			}
		}
		for _, invalid := range [][]string{{}, {"unknown:read"}, slices.Repeat(groups, 33)} {
			if _, err := callUI(t, a, map[string]any{"op": op, "id": issued["id"], "groups": invalid}); err == nil {
				t.Fatalf("%s accepted invalid groups %q", op, invalid)
			}
		}
	}
	after, err := config.Load(c.StateDir)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("rejected assignments changed state", err)
	}
}
