//go:build linux && amd64 && integration

package native_test

import (
	"context"
	"encoding/json"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type nativeRead func(t *testing.T, action string, input map[string]any, out any)

// The client and these Linux observations must refer to the same guest.
func TestNativeReports(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_E2E") != "1" {
		t.Skip("set UNRAID_NATIVE_E2E=1 inside the test guest")
	}
	kernel, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(kernel)), "-Unraid") {
		t.Fatal("expected a running Unraid kernel")
	}
	server := os.Getenv("UNRAID_NATIVE_URL")
	endpoint, err := url.Parse(server)
	if err != nil || endpoint.Scheme != "https" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || endpoint.Path != "" {
		t.Fatal("UNRAID_NATIVE_URL must be an HTTPS origin on the test guest")
	}
	address, err := netip.ParseAddr(endpoint.Hostname())
	if err != nil || !address.IsLoopback() {
		t.Fatal("use a loopback address on the guest running the agent")
	}
	cli := os.Getenv("UNRAID_NATIVE_CLI")
	if cli == "" {
		cli = "unraid-cli"
	}
	token := os.Getenv("UNRAID_NATIVE_TOKEN_FILE")
	if token == "" {
		t.Fatal("set UNRAID_NATIVE_TOKEN_FILE to a read-only operator token file")
	}
	call := func(t *testing.T, action string, input map[string]any, out any) {
		t.Helper()
		last := strings.LastIndexByte(action, '.')
		if last <= 0 || !strings.HasSuffix(action, ".get") {
			t.Fatalf("expected an explicit read action, got %q", action)
		}
		payload, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, cli, "--server", server, "--token-file", token, "--json",
			"call", action[:last], "--action", action[last+1:], "--input", string(payload))
		raw, err := command.Output()
		if err != nil {
			t.Fatalf("CLI %s: %v", action, err)
		}
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s returned invalid JSON: %v", action, err)
		}
	}
	t.Run("system", func(t *testing.T) { testSystemReports(t, call) })
	t.Run("hardware", func(t *testing.T) { testHardwareReports(t, call) })
	t.Run("devices", func(t *testing.T) { testLocalDevices(t, call) })
}
