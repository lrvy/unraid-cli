package server

import (
	"strings"
	"testing"
)

// /credentials must bound what one token can park in the vault: a secret size
// cap and per-owner entry cap keep a write token from filling timers/memory.
func TestCredentialsQuota(t *testing.T) {
	f := setup(t)
	big := strings.Repeat("x", maxSecretBytes+1)
	w := f.req("POST", "/credentials", f.admin, "", M{"action": "docker.lifecycle.stop", "target": first, "secret": big})
	if w.Code != 422 {
		t.Fatalf("oversized secret: HTTP %d, expected 422", w.Code)
	}
	for i := 0; i < maxCredentialsPerOwner; i++ {
		check(t, f.req("POST", "/credentials", f.admin, "", M{"action": "docker.lifecycle.stop", "target": first, "secret": "s"}), 200)
	}
	w = f.req("POST", "/credentials", f.admin, "", M{"action": "docker.lifecycle.stop", "target": first, "secret": "s"})
	if w.Code != 413 {
		t.Fatalf("credential quota: HTTP %d, expected 413", w.Code)
	}
	// A second owner still has its own allowance.
	if w = f.req("POST", "/credentials", f.reader, "", M{"action": "system.info.get", "target": "host", "secret": "s"}); w.Code != 200 {
		t.Fatalf("other owner blocked by first owner's quota: HTTP %d", w.Code)
	}
}
