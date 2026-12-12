package adapters

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeAccountFixture(t *testing.T, n *NativeIdentity, path, data string) {
	t.Helper()
	p := n.path(path)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestAccountStatusPublicProjection(t *testing.T) {
	n := &NativeIdentity{root: t.TempDir()}
	if _, err := n.AccountStatus(t.Context()); err == nil {
		t.Fatal("unavailable Connect reported as configured or disconnected")
	}
	writeAccountFixture(t, n, connectAccountConfig, `{"apikey":"fixture-sensitive","email":"fixture-sensitive","username":"fixture-sensitive","localApiKey":"fixture-sensitive"}`)
	got, err := n.AccountStatus(t.Context())
	if err != nil || !got.CredentialConfigured || got.ObservedAt != nil || got.LastConnectionStatus != "" {
		t.Fatal("missing native event fabricated a connection state")
	}
	writeAccountFixture(t, n, "/usr/local/emhttp/plugins/dynamix.my.servers/include/state.php", "fixture")
	writeAccountFixture(t, n, "/var/local/emhttp/var.ini", "fixture")
	if err := os.Remove(n.path(connectAccountConfig)); err != nil {
		t.Fatal(err)
	}
	got, err = n.AccountStatus(t.Context())
	if err != nil || got.CredentialConfigured || got.ObservedAt != nil || got.LastConnectionStatus != "" {
		t.Fatal("unconfigured installed Connect service reported invalid state")
	}
	writeAccountFixture(t, n, connectAccountConfig, `{"apikey":"fixture-sensitive"}`)
	const observed int64 = 1700000000000
	for _, status := range []string{"PRE_INIT", "CONNECTING", "CONNECTED", "PING_FAILURE", "ERROR_RETRYING"} {
		writeAccountFixture(t, n, connectStatusFile, `{"connectionStatus":"`+status+`","timestamp":1700000000000,"error":"fixture-sensitive","allowedOrigins":"fixture-sensitive"}`)
		got, err = n.AccountStatus(t.Context())
		if err != nil || !got.CredentialConfigured || got.LastConnectionStatus != status || got.ObservedAt == nil || !got.ObservedAt.Equal(time.UnixMilli(observed)) {
			t.Fatal("wrong Connect projection")
		}
		body, err := json.Marshal(got)
		if err != nil || strings.Contains(string(body), "fixture-sensitive") {
			t.Fatal("private field in account response")
		}
	}
	// The native status and the current configuration are separate observations.
	if err := os.Remove(n.path(connectAccountConfig)); err != nil {
		t.Fatal(err)
	}
	writeAccountFixture(t, n, connectStatusFile, `{"connectionStatus":"CONNECTED","timestamp":1700000000000}`)
	got, err = n.AccountStatus(t.Context())
	if err != nil || got.CredentialConfigured || got.LastConnectionStatus != "CONNECTED" {
		t.Fatal("stale connection was treated as an account link")
	}
}

func TestAccountStatusRejectsMalformedOrOversizedFiles(t *testing.T) {
	n := &NativeIdentity{root: t.TempDir()}
	writeAccountFixture(t, n, connectAccountConfig, `{"apikey":""}`)
	for _, bad := range []string{`{"connectionStatus":"UNVERIFIED","timestamp":1700000000000}`, `{"connectionStatus":"CONNECTED"}`, `{"connectionStatus":"CONNECTED","timestamp":0}`, `{"timestamp":1,"timestamp":2,"connectionStatus":"CONNECTED"}`, strings.Repeat(" ", (64<<10)+1)} {
		writeAccountFixture(t, n, connectStatusFile, bad)
		if _, err := n.AccountStatus(t.Context()); err == nil {
			t.Fatal("invalid status accepted")
		}
	}
	writeAccountFixture(t, n, connectStatusFile, `{"connectionStatus":"CONNECTING","timestamp":1700000000000}`)
	for _, bad := range []string{"null", `{"apikey":false}`, `{"apikey":"","apikey":"not empty"}`, strings.Repeat(" ", (1<<20)+1)} {
		writeAccountFixture(t, n, connectAccountConfig, bad)
		if _, err := n.AccountStatus(t.Context()); err == nil {
			t.Fatal("invalid config accepted")
		}
	}
	if err := os.Remove(n.path(connectAccountConfig)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(n.path(connectStatusFile), n.path(connectAccountConfig)); err != nil {
		t.Fatal(err)
	}
	if _, err := n.AccountStatus(t.Context()); err == nil {
		t.Fatal("configuration symlink followed")
	}
}
