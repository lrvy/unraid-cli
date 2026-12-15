package main

import (
	"bytes"
	"encoding/json/v2"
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

func TestLocalIssueAndRevoke(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "reader.token")
	var output bytes.Buffer
	args := []string{"issue", "--out", file}
	if e := tokenCommand(dir, args, &output); e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile(file)
	if e != nil {
		t.Fatal(e)
	}
	secret := bytes.TrimSpace(raw)
	s, e := config.Load(dir)
	if e != nil {
		t.Fatal(e)
	}
	if len(s.Tokens) != 1 || s.Tokens[0].Hash != disk.Hash(secret) || s.Tokens[0].ID != strings.TrimSpace(output.String()) || s.Mode != config.RO {
		t.Fatal("invalid token issuance")
	}
	state, e := os.ReadFile(filepath.Join(dir, "state.json"))
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(state, secret) || bytes.Contains(output.Bytes(), secret) {
		t.Fatal("secret escaped protected token file")
	}
	if stat, e := os.Stat(file); e != nil || stat.Mode().Perm()&0077 != 0 {
		t.Fatal("token file must be private")
	}
	if e := tokenCommand(dir, args, &output); e == nil {
		t.Fatal("overwrote existing token file")
	}
	if e := tokenCommand(dir, []string{"revoke", s.Tokens[0].ID}, &output); e != nil {
		t.Fatal(e)
	}
	after, e := config.Load(dir)
	if e != nil || after.Tokens[0].Revoked == nil || after.PolicyVersion <= s.PolicyVersion {
		t.Fatal("revocation not persisted")
	}
}

func TestRotateAndConcurrentIssue(t *testing.T) {
	dir := t.TempDir()
	var first bytes.Buffer
	err := tokenCommand(dir, []string{"issue", "--label", "reader", "--out", filepath.Join(dir, "one")}, &first)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(first.String())
	before, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := tokenCommand(dir, []string{"init"}, &first); err != nil {
		t.Fatal(err)
	}
	reopened, err := config.Load(dir)
	if err != nil || reopened.PolicyVersion != before.PolicyVersion {
		t.Fatal("init invalidated existing policy")
	}
	var rotated bytes.Buffer
	if err := tokenCommand(dir, []string{"rotate", id, "--out", filepath.Join(dir, "two")}, &rotated); err != nil {
		t.Fatal(err)
	}
	after, err := config.Load(dir)
	two, readErr := os.ReadFile(filepath.Join(dir, "two"))
	if err != nil || readErr != nil || len(after.Tokens) != 1 || strings.TrimSpace(rotated.String()) != id || after.Tokens[0].Label != "reader" || after.Tokens[0].Hash == before.Tokens[0].Hash || after.Tokens[0].Hash != disk.Hash(bytes.TrimSpace(two)) {
		t.Fatal("incorrect rotation")
	}
	results := make(chan error, 2)
	for _, name := range []string{"three", "four"} {
		go func() {
			results <- tokenCommand(dir, []string{"issue", "--out", filepath.Join(dir, name)}, new(bytes.Buffer))
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	end, err := config.Load(dir)
	if err != nil || len(end.Tokens) != 3 {
		t.Fatal("concurrent update was lost")
	}
}

func TestIssueValidatesTargets(t *testing.T) {
	dir := t.TempDir()
	id := strings.Repeat("a", 64)
	for _, target := range []string{id, "container:" + id} {
		out := filepath.Join(dir, "c-"+strings.ReplaceAll(target, ":", "-")+".token")
		if e := tokenCommand(dir, []string{"issue", "--actions", "docker.lifecycle.stop,docker.container.inspect", "--targets", target, "--out", out}, &bytes.Buffer{}); e != nil {
			t.Fatalf("rejected valid target %q: %v", target, e)
		}
	}
	out := filepath.Join(dir, "bad.token")
	for _, target := range []string{"container:", "container:hindsight-eval", "hindsight-eval", id + "x", "container:" + strings.Repeat("A", 64)} {
		if e := tokenCommand(dir, []string{"issue", "--actions", "docker.lifecycle.stop", "--targets", target, "--out", out}, &bytes.Buffer{}); e == nil {
			t.Errorf("accepted invalid target %q", target)
		}
	}
}

func TestIssuePairedGrants(t *testing.T) {
	dir := t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	want := []config.Grant{
		{Action: "docker.inspect.get", Targets: []string{"container:" + a}},
		{Action: "docker.lifecycle.stop", Targets: []string{b}},
	}
	var out bytes.Buffer
	if err := tokenCommand(dir, []string{
		"issue", "--out", filepath.Join(dir, "scoped"),
		"--grant", "docker.inspect.get:container:" + a, "--grant", "docker.lifecycle.stop:" + b,
	}, &out); err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(out.String())
	out.Reset()
	if err := tokenCommand(dir, []string{"rotate", id, "--out", filepath.Join(dir, "rotated")}, &out); err != nil {
		t.Fatal(err)
	}
	state, err := config.Load(dir)
	if err != nil || len(state.Tokens) != 1 || !reflect.DeepEqual(state.Tokens[0].Grants, want) {
		t.Fatal("issue or rotation changed the action/target pairing", err)
	}
	out.Reset()
	if err := tokenCommand(dir, []string{"list"}, &out); err != nil {
		t.Fatal(err)
	}
	var listed []tokenMeta
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil || len(listed) != 1 || listed[0].ID != id || !reflect.DeepEqual(listed[0].Grants, want) {
		t.Fatal("token list did not report the effective grants", err)
	}
}

func TestIssueLegacyProduct(t *testing.T) {
	dir := t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	args := []string{"issue", "--out", filepath.Join(dir, "legacy"), "--actions", "docker.inspect.get,docker.lifecycle.stop", "--targets", a + "," + b}
	if err := tokenCommand(dir, args, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	state, err := config.Load(dir)
	want := []config.Grant{
		{Action: "docker.inspect.get", Targets: []string{a, b}},
		{Action: "docker.lifecycle.stop", Targets: []string{a, b}},
	}
	if err != nil || len(state.Tokens) != 1 || !reflect.DeepEqual(state.Tokens[0].Grants, want) {
		t.Fatal("legacy product not persisted", err)
	}
}

func TestIssueRejectsInvalidGrants(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "invalid")
	for _, flags := range [][]string{
		{"--group", "unknown:read"},
		{"--group", "docker:read", "--grant", "system.info.get:host"},
		{"--template", "no-such-template"},
		{"--template", "docker", "--actions", "docker.inspect.get"},
		{"--group", "docker:read", "--targets", "host"},
		{"--grant", "system.info.get:host", "--actions", "system.info.get"},
		{"--grant", "system.info.get:host", "--targets", ""},
		{"--grant", "unknown:host"},
		{"--grant", "system.info.get:host", "--grant", "system.info.get:host"},
		{"--grant", "system.info.get:host", "--grant", "docker.inspect.get:host"},
		{"--grant", "system.info.get:"},
		{"--grant", "system.info.get"},
		{"--grant", "system.info.get:host,"},
	} {
		args := append([]string{"issue", "--out", file}, flags...)
		if err := tokenCommand(dir, args, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted invalid flags: %v", flags)
		}
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("invalid issue created a token file")
		}
	}
}

func TestIssueGroupTokens(t *testing.T) {
	for _, tc := range []struct {
		flags, groups []string
	}{
		{[]string{"--group", "docker:read"}, []string{"docker:read"}},
		{[]string{"--group", "docker:read,system:write", "--group", "docker:exec"}, []string{"docker:read", "system:write", "docker:exec"}},
		{[]string{"--template", "storage"}, []string{"storage:write", "shares:write"}},
	} {
		dir := t.TempDir()
		var out bytes.Buffer
		args := append([]string{"issue", "--out", filepath.Join(dir, "token")}, tc.flags...)
		if err := tokenCommand(dir, args, &out); err != nil {
			t.Fatal(err)
		}
		state, err := config.Load(dir)
		if err != nil || len(state.Tokens) != 1 || state.Tokens[0].ID != strings.TrimSpace(out.String()) || !slices.Equal(state.Tokens[0].Groups, tc.groups) {
			t.Fatalf("issue %v did not store the selected groups: %v", tc.flags, err)
		}
		out.Reset()
		if err := tokenCommand(dir, []string{"list"}, &out); err != nil {
			t.Fatal(err)
		}
		want, err := catalog.ExpandGroups(tc.groups)
		var rows []tokenMeta
		if err != nil || json.Unmarshal(out.Bytes(), &rows) != nil || len(rows) != 1 || !slices.Equal(rows[0].Groups, tc.groups) || !slices.Equal(rows[0].Actions, want) || !reflect.DeepEqual(rows[0].Grants, state.Tokens[0].EffectiveGrants()) {
			t.Fatalf("incorrect metadata for %v", tc.flags)
		}
	}
}
