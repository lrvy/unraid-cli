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
