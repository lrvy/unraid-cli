package catalog

import (
	"slices"
	"strings"
	"testing"
)

// The required scope of some actions is not a single "primary target" atom:
// identity.ssh_keys.update needs user:root plus its ssh_keyset:<digest>, and a
// custom SSO provider write needs oidc_config:all. ValidTokenGrant must accept
// every atom the action's own scope parser accepts (P1.4).

func TestValidTokenGrantAcceptsCompoundAtoms(t *testing.T) {
	digest := strings.Repeat("a", 64)
	ssh, ok := Find("identity.ssh_keys", "update")
	if !ok {
		t.Fatal("identity.ssh_keys.update not in catalog")
	}
	for _, atom := range []string{"user:root", "ssh_keyset:" + digest} {
		if !ValidTokenGrant(ssh.ID, atom) {
			t.Errorf("ValidTokenGrant(%s, %q) = false, want true", ssh.ID, atom)
		}
	}
	if ValidTokenGrant(ssh.ID, "user:other") {
		t.Error("accepted a non-root user atom for ssh_keys.update")
	}
	if ValidTokenGrant(ssh.ID, "ssh_keyset:not-a-digest") {
		t.Error("accepted a malformed ssh_keyset digest")
	}

	for _, id := range []string{SSOProviderAdd, SSOProviderUpdate, SSOProviderRemove} {
		if !ValidTokenGrant(id, "oidc_config:all") {
			t.Errorf("ValidTokenGrant(%s, oidc_config:all) = false, want true", id)
		}
	}
}

// compoundTargets must derive every required atom from the action's own input
// schema (not from a second hand-written list), and refuse a request missing a
// required atom.
func TestCompoundTargetsDeriveRequiredAtoms(t *testing.T) {
	ssh, ok := Find("identity.ssh_keys", "update")
	if !ok {
		t.Fatal("identity.ssh_keys.update not in catalog")
	}
	digest := strings.Repeat("b", 64)
	input := M{"target": "root", "sha256": digest, "credential_ref": strings.Repeat("c", 36)}
	rules := ssh.grantRules()
	if len(rules) == 0 {
		t.Fatal("ssh_keys.update has no grant rules")
	}
	atoms, err := ssh.compoundTargets(input, rules)
	if err != nil {
		t.Fatalf("compoundTargets: %v", err)
	}
	if !slices.Contains(atoms, "user:root") || !slices.Contains(atoms, "ssh_keyset:"+digest) {
		t.Errorf("compoundTargets = %v, want user:root and ssh_keyset:%s", atoms, digest)
	}

	// Dropping the digest leaves a request that cannot be satisfied.
	if _, err := ssh.compoundTargets(M{"target": "root"}, rules); err == nil {
		t.Error("compoundTargets accepted input without the required sha256")
	}
}

// HasIdentityGrantTargets is the discovery gate: an action is satisfiable only
// when the token's grants cover *every* required atom, not merely one of them.
func TestHasIdentityGrantTargetsNeedsEveryRequiredAtom(t *testing.T) {
	ssh, ok := Find("identity.ssh_keys", "update")
	if !ok {
		t.Fatal("identity.ssh_keys.update not in catalog")
	}
	digest := strings.Repeat("d", 64)
	full := []string{"user:root", "ssh_keyset:" + digest}
	if !HasIdentityGrantTargets(ssh, full) {
		t.Error("full compound grant set does not satisfy ssh_keys.update")
	}
	for _, partial := range [][]string{
		{"user:root"},
		{"ssh_keyset:" + digest},
	} {
		if HasIdentityGrantTargets(ssh, partial) {
			t.Errorf("discovery accepted an incomplete grant set %v", partial)
		}
	}
}
