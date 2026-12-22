package adapters

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// fatMount makes every file created under root keep its world-readable mode
// even after an explicit chmod, the way the FAT /boot flash behaves: chmod
// answers success but the mount cannot store owner-only permissions.
func fatMount(t *testing.T) {
	t.Helper()
	disk.FatPermissionsHook(func(path string) error {
		return os.Chmod(path, 0666)
	})
	t.Cleanup(func() { disk.FatPermissionsHook(nil) })
}

// TestAgentCredentialWriteIsOwnerOnly pins P1#10: the rendered agent script
// embeds the credential in plain text and must be published owner-only.
func TestAgentCredentialWriteIsOwnerOnly(t *testing.T) {
	n := systemFixture(t)
	action := "system.notifications.agents.update"
	ctx := WithGrant(t.Context(), action, []string{"host"})
	v := map[string]string{"agent": "Sample", "enabled": "no", "credential_ref": systemSecretRef}
	systemFixtureFile(t, n.path("/usr/local/emhttp/plugins/dynamix/agents/Sample.xml"),
		"<Agent><Name>Sample</Name><Variables><Variable Default=\"\">ENDPOINT</Variable></Variables><Script><![CDATA[#!/bin/bash\n{0}\n]]></Script></Agent>")
	if _, e := n.ManageSecret(ctx, action, v, "{\"ENDPOINT\":\"secret-value\"}"); e != nil {
		t.Fatal(e)
	}
	p := n.path("/boot/config/plugins/dynamix/notifications/agents-disabled/Sample.sh")
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0077 != 0 {
		t.Fatalf("credential file is not owner-only: %v", st.Mode().Perm())
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), "secret-value") {
		t.Fatal("fixture did not embed the credential")
	}
}

// TestAgentCredentialWriteFailsClosedOnFat pins the FAT /boot branch of P1#10:
// when the mount cannot keep 0600 the write is refused and no file holding the
// credential is published.
func TestAgentCredentialWriteFailsClosedOnFat(t *testing.T) {
	n := systemFixture(t)
	action := "system.notifications.agents.update"
	ctx := WithGrant(t.Context(), action, []string{"host"})
	v := map[string]string{"agent": "Sample", "enabled": "no", "credential_ref": systemSecretRef}
	systemFixtureFile(t, n.path("/usr/local/emhttp/plugins/dynamix/agents/Sample.xml"),
		"<Agent><Name>Sample</Name><Variables><Variable Default=\"\">ENDPOINT</Variable></Variables><Script><![CDATA[#!/bin/bash\n{0}\n]]></Script></Agent>")
	dir := filepath.Join(n.root, "/boot/config/plugins/dynamix/notifications/agents-disabled")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	fatMount(t)
	if _, e := n.ManageSecret(ctx, action, v, "{\"ENDPOINT\":\"secret-value\"}"); e == nil {
		t.Fatal("credential published on a filesystem without owner-only permissions")
	} else if !errors.Is(e, ErrNotApplied) && !strings.Contains(e.Error(), "permission") {
		t.Fatal("failure does not explain the permission refusal", e)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("credential artifact left behind: %v %v", entries, err)
	}
}
