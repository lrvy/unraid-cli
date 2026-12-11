//go:build linux && amd64 && integration

package pool_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// OpenZFS's own zpool_wait_scrub_flag test holds this parameter while canceling
// a real foreground scrub. No scan is paused or fabricated by the CLI.
func testZFSCancel(t *testing.T, c poolClient) {
	t.Helper()
	const startAction = "storage.disk.zfs.scrub.start"
	const cancelAction = "storage.disk.zfs.scrub.cancel"
	const param = "/sys/module/zfs/parameters/zfs_scan_suspend_progress"
	const disk = "pool-e2e-a"
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil || !slices.Contains(strings.Fields(string(cmdline)), "unraid_cli_pool_acceptance=1") || os.Getenv("UNRAID_CLI_POOL_E2E") != "1" {
		t.Fatal("ZFS scan control requires the disposable pool guest")
	}
	// The parameter is global to this kernel, so verify the only imported pool.
	if names := zpoolOutput(t, c, "list", "-H", "-o", "name"); names != testPoolName {
		t.Fatalf("unexpected imported pools: %q", names)
	}
	native := func() string { return zpoolOutput(t, c, "status", "-LP", testPoolName) }
	fixture := zfsFixtureIdentity(t, c, native())
	verifyPoolPayload(t)
	input := map[string]any{"target": disk, "pool": testPoolName}
	targets := []string{"disk:" + disk, "pool:" + testPoolName}
	status := func() map[string]string {
		t.Helper()
		var out struct{ Values map[string]string }
		if err := json.Unmarshal(c.call(t, "storage.pool.maintenance.status",
			map[string]any{"target": disk, "pool": testPoolName, "operation": "scrub"}, false), &out); err != nil {
			t.Fatal(err)
		}
		if out.Values["pool"] != testPoolName || out.Values["filesystem"] != "zfs" || out.Values["operation"] != "scrub" || !poolRunID.MatchString(out.Values["identity"]) {
			t.Fatalf("unexpected fixture status: %v", out.Values)
		}
		return out.Values
	}
	before := status()
	if !slices.Contains([]string{"finished", "idle", "aborted"}, before["state"]) {
		t.Fatalf("fixture already has active maintenance: %v", before)
	}
	restore, err := os.ReadFile(param)
	if err != nil || strings.TrimSpace(string(restore)) != "0" {
		t.Fatalf("expected unsuspended ZFS scans, got %q (%v)", restore, err)
	}
	t.Cleanup(func() {
		if err := os.WriteFile(param, restore, 0); err != nil {
			t.Errorf("restore %s: %v", param, err)
			return
		}
		if got, err := os.ReadFile(param); err != nil || !bytes.Equal(got, restore) {
			t.Errorf("restore %s: read %q (%v), want %q", param, got, err, restore)
		}
	})
	if err = os.WriteFile(param, []byte("1\n"), 0); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(param); err != nil || strings.TrimSpace(string(got)) != "1" {
		t.Fatalf("ZFS scan hold readback %q (%v)", got, err)
	}

	start := cancelReceipt(t, c.call(t, startAction, input, true), startAction, targets)
	running := lookupPoolRun(t, c, start, "running")
	active := status()
	if active["state"] != "running" || active["identity"] != before["identity"] || active["started"] == "" ||
		!strings.Contains(native(), "scan: scrub in progress since "+active["started"]+"\n") {
		t.Fatalf("held scrub was not running on the fixture: %v", active)
	}
	for _, row := range running.Results {
		v := row.Evidence.Values
		pid, err := strconv.Atoi(v["pid"])
		if err != nil || pid <= 1 || row.Evidence.Ref != start.ID || v["state"] != "running" || v["identity"] != active["identity"] || v["started"] != active["started"] {
			t.Fatalf("launch receipt did not identify the held scrub: %+v", row)
		}
		argv, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil || string(argv) != "/usr/sbin/zpool\x00scrub\x00-w\x00"+testPoolName+"\x00" {
			t.Fatalf("held scrub PID %d has unexpected argv %q (%v)", pid, argv, err)
		}
	}

	canceled := cancelReceipt(t, c.call(t, cancelAction, input, true), cancelAction, targets)
	if canceled.Status != "succeeded" || canceled.ID == start.ID || canceled.RequestID == start.RequestID {
		t.Fatalf("cancel was not a distinct successful operation: %+v", canceled)
	}
	after := status()
	if after["identity"] != before["identity"] || after["state"] != "aborted" || !strings.HasPrefix(after["result"], "scrub canceled on ") ||
		!strings.Contains(native(), "scan: "+after["result"]+"\n") {
		t.Fatalf("native scrub cancellation and CLI status disagree: %v", after)
	}
	for _, row := range canceled.Results {
		v := row.Evidence.Values
		if row.Evidence.Ref != canceled.ID || v["state"] != "aborted" || v["result"] != after["result"] || v["identity"] != after["identity"] ||
			v["filesystem"] != "zfs" || v["operation"] != "scrub" || v["pool"] != testPoolName {
			t.Fatalf("cancel receipt did not identify the canceled scrub: %+v", row)
		}
	}

	// -w exits successfully when the scrub ceases. The product's supervisor
	// separately records the native canceled terminal state for the start run.
	original := lookupPoolRun(t, c, start, "failed")
	for _, row := range original.Results {
		v := row.Evidence.Values
		if row.Evidence.Ref != start.ID || v["state"] != "aborted" || v["exit_code"] != "0" || v["identity"] != before["identity"] ||
			v["filesystem"] != "zfs" || v["operation"] != "scrub" || v["pool"] != testPoolName {
			t.Fatalf("original scrub did not record successful waiter exit and canceled scan: %+v", row)
		}
	}
	if got := zfsFixtureIdentity(t, c, native()); got != fixture {
		t.Fatalf("cancel changed the fixture identity: %+v -> %+v", fixture, got)
	}
	verifyPoolPayload(t)
	t.Logf("ZFS cancel %s succeeded; original scrub %s aborted on GUID %s, exit 0", canceled.ID, start.ID, fixture.guid)
}
