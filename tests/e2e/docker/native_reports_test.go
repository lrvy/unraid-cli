//go:build linux && amd64 && integration

package docker_test

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func runNativeReports(t *testing.T, agentCmd func(...string) []byte, env []string, base string) {
	t.Helper()
	actions := []string{"system.info.get", "system.time.get", "hardware.pci.devices.get", "hardware.processes.get",
		"hardware.drivers.get", "hardware.usb.get", "hardware.sensors.get", "hardware.ups.get"}
	token := filepath.Join(t.TempDir(), "native-reads.token")
	agentCmd("token", "issue", "--label", "native-report-fixture", "--out", token,
		"--actions", strings.Join(actions, ","), "--targets", "host")
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/tests/native.test", "-test.v", "-test.run", "^TestNativeReports$")
	cmd.Env = append(slices.Clone(env), "UNRAID_NATIVE_E2E=1", "UNRAID_NATIVE_REQUIRE_DOCKER=1", "UNRAID_NATIVE_CLI=/tests/unraid-cli",
		"UNRAID_NATIVE_URL="+base, "UNRAID_NATIVE_TOKEN_FILE="+token)
	out, err := cmd.CombinedOutput()
	t.Logf("\n%s", out)
	if err != nil || !bytes.Contains(out, []byte("--- PASS: TestNativeReports (")) || bytes.Contains(out, []byte("--- SKIP:")) {
		t.Fatalf("native report acceptance failed: %v", err)
	}
}
