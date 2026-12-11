//go:build linux && amd64 && integration

package pool_test

import (
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The optional QEMU scenario caps writes on the two disposable images. A
// fresh pool and a single foreground worker make cancellation attributable.
func testRunningBalanceCancel(t *testing.T, c poolClient) {
	requireBtrfsFixture(t)
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil || !slices.Contains(strings.Fields(string(cmdline)), "unraid_cli_balance_cancel=1") {
		t.Fatal("missing dedicated balance cancellation fixture")
	}
	const disk = "pool-e2e-a"
	const startAction = "storage.disk.btrfs.balance.start"
	const cancelAction = "storage.disk.btrfs.balance.cancel"
	args := map[string]any{"target": disk, "pool": testPoolName}
	targets := []string{"disk:" + disk, "pool:" + testPoolName}
	fsys := poolFilesystem(t)
	if fsys.members != [2]string{"/dev/vda", "/dev/vdb"} {
		t.Fatalf("unexpected members %+v", fsys)
	}
	verifyPoolPayload(t)
	poolProfiles(t, "single", "single")
	before := poolMaintenanceState(t, c, disk, "balance", "idle")
	start := cancelReceipt(t, c.call(t, startAction, args, true), startAction, targets)
	active := lookupPoolRun(t, c, start, "running")
	pid := ""
	for _, row := range active.Results {
		ev := row.Evidence
		worker, err := strconv.Atoi(ev.Values["pid"])
		if ev.Ref != start.ID || ev.Values["identity"] != before["identity"] || ev.Values["state"] != "running" || worker <= 1 || err != nil {
			t.Fatalf("wrong running balance: %+v", row)
		}
		if pid != "" && pid != ev.Values["pid"] {
			t.Fatalf("different PIDs in one balance receipt: %+v", active)
		}
		pid = ev.Values["pid"]
	}
	b, err := os.ReadFile("/proc/" + pid + "/cmdline")
	expected := []string{"/sbin/btrfs", "balance", "start", "--full-balance", testPoolMount}
	if err != nil || !slices.Equal(strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00"), expected) {
		t.Fatalf("foreground worker %s: %q, %v", pid, b, err)
	}
	status, _ := poolCommand(t, c.env, 1, "/sbin/btrfs", "balance", "status", testPoolMount)
	if !strings.HasPrefix(string(status), "Balance on '"+testPoolMount+"' is running\n") {
		t.Fatalf("balance is not natively running: %s", status)
	}
	t.Logf("FSID=%s start=%s worker=%s status=%s", fsys.fsid, start.ID, pid, strings.TrimSpace(string(status)))

	cancel := cancelReceipt(t, c.call(t, cancelAction, args, true), cancelAction, targets)
	if cancel.ID == start.ID || cancel.RequestID == start.RequestID || cancel.Status != "succeeded" {
		t.Fatalf("balance cancellation was not confirmed on the selected run: %+v", cancel)
	}
	for _, row := range cancel.Results {
		ev := row.Evidence
		if ev.Ref != cancel.ID || ev.Values["identity"] != before["identity"] || ev.Values["state"] != "idle" || ev.Values["operation"] != "balance" || ev.Values["filesystem"] != "btrfs" || ev.Values["pool"] != testPoolName {
			t.Fatalf("wrong cancellation evidence: %+v", row)
		}
	}
	if replay := lookupPoolRun(t, c, cancel, "succeeded"); !reflect.DeepEqual(replay, cancel) {
		t.Fatalf("cancellation lookup changed: %+v", replay)
	}
	if out := poolBtrfs(t, "balance", "status", testPoolMount); out != "No balance found on '"+testPoolMount+"'" {
		t.Fatalf("unexpected native state after cancellation: %s", out)
	}
	if got := poolMaintenanceState(t, c, disk, "balance", "idle"); got["identity"] != before["identity"] {
		t.Fatalf("Btrfs identity changed: %v", got)
	}
	if now := poolFilesystem(t); now != fsys {
		t.Fatalf("Btrfs members or FSID changed: %+v", now)
	}
	poolProfiles(t, "single", "single")
	verifyPoolPayload(t)
	t.Logf("native balance is idle after cancellation run=%s; FSID, member disks and checksum intact", cancel.ID)

	// btrfs-progs 7.3 exits 0 and writes a specific cancellation message to
	// stderr. The initiator must not claim it finished relocating all chunks.
	original := lookupPoolRun(t, c, start, "failed")
	for _, row := range original.Results {
		ev := row.Evidence
		if ev.Ref != start.ID || ev.Values["identity"] != before["identity"] || ev.Values["state"] != "aborted" || ev.Values["exit_code"] != "0" || ev.Values["operation"] != "balance" {
			t.Fatalf("missing worker-specific aborted result: %+v", row)
		}
	}
	t.Logf("canceled worker exit=0 state=aborted start_run=%s cancel_run=%s", start.ID, cancel.ID)
}
