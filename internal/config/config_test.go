package config

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func TestGrantRoundTrip(t *testing.T) {
	dir := t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	s := Default()
	s.Tokens = []Token{{
		ID: "test", Hash: disk.Hash([]byte("test")),
		Actions: []string{"system.info.get"}, Targets: []string{"host"},
		Grants: []Grant{
			{Action: "docker.inspect.get", Targets: []string{a, b}},
			{Action: "docker.lifecycle.stop", Targets: []string{b}},
		},
	}}
	if err := Save(dir, s); err != nil {
		t.Fatal(err)
	}
	var onDisk State
	if err := disk.Load(filepath.Join(dir, "state.json"), &onDisk); err != nil {
		t.Fatal(err)
	}
	got := onDisk.Tokens[0]
	if !slices.Equal(got.Actions, []string{"docker.inspect.get", "docker.lifecycle.stop"}) || !slices.Equal(got.Targets, []string{a, b}) || !reflect.DeepEqual(got.Grants, s.Tokens[0].Grants) {
		t.Fatal("save did not derive the ordered unions from grants")
	}
	// A hand-edited record can also have stale (or missing) summaries.
	if err := disk.Save(filepath.Join(dir, "state.json"), s); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(dir)
	if err != nil || !reflect.DeepEqual(loaded.Tokens, onDisk.Tokens) {
		t.Fatal("load trusted the legacy fields over grants", err)
	}
	s.Tokens[0].Grants = []Grant{}
	if err := Save(dir, s); err != nil {
		t.Fatal(err)
	}
	loaded, err = Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	got = loaded.Tokens[0]
	if got.Grants == nil || len(got.Grants) != 0 || !reflect.DeepEqual(got.Actions, []string{}) || !reflect.DeepEqual(got.Targets, []string{}) {
		t.Fatal("explicit deny-all did not survive save/load")
	}
}

func TestInvalidGrants(t *testing.T) {
	host := Grant{Action: "system.info.get", Targets: []string{"host"}}
	for name, grants := range map[string][]Grant{
		"unknown action":  {{Action: "unknown", Targets: host.Targets}},
		"duplicate":       {host, host},
		"wrong action":    {host, {Action: "docker.inspect.get", Targets: host.Targets}},
		"missing targets": {{Action: host.Action}},
		"empty targets":   {{Action: host.Action, Targets: []string{}}},
		"mixed wildcard":  {{Action: host.Action, Targets: []string{"*", "host"}}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := Default()
			s.Tokens = []Token{{ID: "test", Hash: disk.Hash([]byte("test")), Grants: grants}}
			if err := Save(dir, s); err == nil {
				t.Fatal("saved invalid grants")
			}
			if err := disk.Save(filepath.Join(dir, "state.json"), s); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(dir); err == nil {
				t.Fatal("loaded invalid grants")
			}
		})
	}
}

func TestLegacyGrantRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := Default()
	s.Tokens = []Token{
		{ID: "all", Hash: disk.Hash([]byte("all"))},
		{ID: "none", Hash: disk.Hash([]byte("none")), Actions: []string{}, Targets: []string{}},
		{ID: "mixed", Hash: disk.Hash([]byte("mixed")), Actions: []string{"system.info.get", "docker.inspect.get"}, Targets: []string{"host", strings.Repeat("a", 64)}},
	}
	if err := Save(dir, s); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil || !reflect.DeepEqual(got.Tokens, s.Tokens) {
		t.Fatal("legacy token defaults changed", err)
	}
	if all := got.Tokens[0].EffectiveGrants(); len(all) != len(catalog.Actions) || all[0].Targets != nil {
		t.Fatal("legacy all did not expand to the full catalog")
	}
	if none := got.Tokens[1].EffectiveGrants(); none == nil || len(none) != 0 {
		t.Fatal("empty legacy lists should grant nothing")
	}
	mixed := got.Tokens[2]
	want := []Grant{{Action: mixed.Actions[0], Targets: mixed.Targets}, {Action: mixed.Actions[1], Targets: mixed.Targets}}
	if !reflect.DeepEqual(mixed.EffectiveGrants(), want) {
		t.Fatal("legacy action/target product changed")
	}
}

func TestUpdateChecksRequireNewWriteGrants(t *testing.T) {
	dir := t.TempDir()
	state := Default()
	state.Version = 1
	state.Mode = RW
	check := Grant{Action: "software.language.check_updates", Targets: []string{"plugin:lang-de_DE"}}
	inventory := Grant{Action: "software.languages.get", Targets: check.Targets}
	state.Tokens = []Token{
		{ID: "legacy", Hash: disk.Hash([]byte("legacy")), Actions: []string{"software.plugin.check_updates"}},
		{ID: "paired", Hash: disk.Hash([]byte("paired")), Grants: []Grant{check, inventory}},
	}
	if err := disk.Save(filepath.Join(dir, "state.json"), state); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if actions := got.Tokens[0].Actions; actions == nil || len(actions) != 0 {
		t.Fatal("legacy read grant was not removed")
	}
	if !reflect.DeepEqual(got.Tokens[1].Grants, []Grant{inventory}) || !slices.Equal(got.Tokens[1].Actions, []string{inventory.Action}) {
		t.Fatal("expected only the inventory grant to survive")
	}
	got.Tokens[1].Grants = []Grant{check, inventory}
	if err := Save(dir, got); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(dir)
	if err != nil || !reflect.DeepEqual(reloaded.Tokens[1].Grants, got.Tokens[1].Grants) {
		t.Fatal("explicit write grant did not survive reload", err)
	}
}

func TestGroupGrantRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := Default()
	groups := []string{"docker:write", "docker:read"}
	s.Tokens = []Token{{ID: "test", Hash: disk.Hash([]byte("test")), Groups: groups}}
	if err := Save(dir, s); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil || !reflect.DeepEqual(got.Tokens, s.Tokens) {
		t.Fatal("should persist the group selection alone", err)
	}
	ids, err := catalog.ExpandGroups(groups)
	grants := got.Tokens[0].EffectiveGrants()
	if err != nil || len(ids) != len(grants) || len(ids) == 0 {
		t.Fatal("unexpected expansion", err)
	}
	for i, g := range grants {
		if g.Action != ids[i] || !slices.Equal(g.Targets, []string{"*"}) {
			t.Fatalf("expected explicit unrestricted target for %s: %+v", ids[i], g)
		}
	}
	if err := got.Tokens[0].SetGrants(grants); err != nil || got.Tokens[0].Groups != nil {
		t.Fatal("could not replace groups with their effective grants", err)
	}
}

func TestInvalidGroupTokens(t *testing.T) {
	group := []string{"docker:read"}
	for name, token := range map[string]Token{
		"empty":         {Groups: []string{}},
		"unknown":       {Groups: []string{"docker:read", "unknown"}},
		"too many":      {Groups: slices.Repeat(group, 33)},
		"mixed grants":  {Groups: group, Grants: []Grant{{Action: "system.info.get", Targets: []string{"host"}}}},
		"mixed actions": {Groups: group, Actions: []string{"system.info.get"}},
		"mixed targets": {Groups: group, Targets: []string{"host"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			token.ID, token.Hash = "test", disk.Hash([]byte("test"))
			s := Default()
			s.Tokens = []Token{token}
			if len(token.EffectiveGrants()) != 0 || Save(dir, s) == nil {
				t.Fatal("invalid selection granted access or was saved")
			}
			// Write the literal field even for [] (normally omitted by JSON).
			raw := map[string]any{"version": s.Version, "tokens": []any{map[string]any{
				"id": token.ID, "sha256": token.Hash, "groups": token.Groups,
				"actions": token.Actions, "targets": token.Targets, "grants": token.Grants,
			}}}
			if err := disk.Save(filepath.Join(dir, "state.json"), raw); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(dir); err == nil {
				t.Fatal("loaded invalid group selection")
			}
		})
	}
}
