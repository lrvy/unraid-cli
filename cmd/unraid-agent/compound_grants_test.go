package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/config"
)

// P1.4: local issuance must accept the compound scope an action actually
// requires. Before the fix, a token for identity.ssh_keys.update could not be
// issued with both user:root and its ssh_keyset:<digest>.
func TestIssueCompoundScopeGrants(t *testing.T) {
	dir := t.TempDir()
	digest := strings.Repeat("a", 64)
	out := filepath.Join(dir, "compound.token")
	args := []string{
		"issue", "--out", out,
		"--grant", "identity.ssh_keys.update:user:root,ssh_keyset:" + digest,
	}
	if err := tokenCommand(dir, args, &bytes.Buffer{}); err != nil {
		t.Fatalf("compound scope grant was refused at issuance: %v", err)
	}
	state, err := config.Load(dir)
	if err != nil || len(state.Tokens) != 1 {
		t.Fatalf("token not persisted: %v", err)
	}
	grants := state.Tokens[0].Grants
	if len(grants) != 1 || grants[0].Action != "identity.ssh_keys.update" {
		t.Fatalf("unexpected grants: %+v", grants)
	}
	var targets []string
	for _, g := range grants {
		targets = append(targets, g.Targets...)
	}
	if !strings.Contains(strings.Join(targets, ","), "user:root") ||
		!strings.Contains(strings.Join(targets, ","), "ssh_keyset:"+digest) {
		t.Errorf("compound grants lost an atom: %v", targets)
	}
}

// A malformed compound atom is still refused (the digest must match the
// sha256 schema the action's own scope parser uses).
func TestIssueCompoundScopeRejectsMalformedAtom(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "bad.token")
	args := []string{
		"issue", "--out", out,
		"--grant", "identity.ssh_keys.update:user:root,ssh_keyset:not-a-digest",
	}
	if err := tokenCommand(dir, args, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted a malformed ssh_keyset atom")
	}
}

// SSO provider writes need the oidc_config:all atom as well as the provider
// target.
func TestIssueSSOProviderCompoundGrants(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "sso.token")
	args := []string{
		"issue", "--out", out,
		"--grant", "identity.sso.providers.add:oidc_config:all",
	}
	if err := tokenCommand(dir, args, &bytes.Buffer{}); err != nil {
		t.Fatalf("oidc_config:all grant refused at issuance: %v", err)
	}
	state, err := config.Load(dir)
	if err != nil || len(state.Tokens) != 1 {
		t.Fatalf("token not persisted: %v", err)
	}
	joined := ""
	for _, g := range state.Tokens[0].Grants {
		joined += strings.Join(g.Targets, ",") + "|"
	}
	if !strings.Contains(joined, "oidc_config:all") {
		t.Errorf("issued grants missing oidc_config:all: %q", joined)
	}
}
