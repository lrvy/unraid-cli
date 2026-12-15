package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
