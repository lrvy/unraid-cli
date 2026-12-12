//go:build linux && amd64 && integration

package pool_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// btrfs-progs 7.3 writes zero to scrub_speed_max when "scrub start" has no
// --limit. Keep the actual kernel limit by making just this sysfs attribute
// read-only for the duration of the test in the dedicated guest.
func holdScrubLimit(t *testing.T, fsid, devid string) {
	t.Helper()
	const limit = "1048576"
	path := filepath.Join("/sys/fs/btrfs", fsid, "devinfo", devid, "scrub_speed_max")
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := strconv.ParseUint(strings.TrimSpace(string(old)), 10, 64); err != nil {
		t.Fatalf("invalid initial scrub speed for devid %s: %q", devid, old)
	}
	t.Cleanup(func() {
		if err := os.WriteFile(path, old, 0); err != nil {
			t.Errorf("restore devid %s scrub limit: %v", devid, err)
		}
	})
	if err := os.WriteFile(path, []byte(limit+"\n"), 0); err != nil {
		t.Fatalf("set devid %s scrub limit: %v", devid, err)
	}
	if err := syscall.Mount(path, path, "", syscall.MS_BIND, ""); err != nil {
		t.Fatalf("bind devid %s attribute in the acceptance guest: %v", devid, err)
	}
	t.Cleanup(func() {
		if err := syscall.Unmount(path, 0); err != nil {
			t.Errorf("unmount devid %s attribute: %v", devid, err)
		}
	})
	flags := uintptr(syscall.MS_BIND | syscall.MS_REMOUNT | syscall.MS_RDONLY | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC)
	if err := syscall.Mount("", path, "", flags, ""); err != nil {
		t.Fatalf("protect devid %s scrub limit: %v", devid, err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err == nil {
		f.Close()
		t.Fatalf("devid %s scrub limit is still writable", devid)
	}
	if !errors.Is(err, syscall.EROFS) {
		t.Fatalf("devid %s scrub limit write check: %v", devid, err)
	}
	got, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(got)) != limit {
		t.Fatalf("devid %s limit readback %q: %v", devid, got, err)
	}
}

func cancelReceipt(t *testing.T, raw []byte, action string, targets []string) poolJobReceipt {
	t.Helper()
	var r poolJobReceipt
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	r.verify(t, action, targets)
	return r
}

func lookupPoolRun(t *testing.T, c poolClient, start poolJobReceipt, want string) poolJobReceipt {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		r := cancelReceipt(t, c.cli(t, "run", "lookup", start.RequestID), start.Action, start.Targets)
		if r.ID != start.ID || r.RequestID != start.RequestID {
			t.Fatalf("lookup for %s returned another invocation", start.Action)
		}
		if r.Status == want {
			return r
		}
		if (r.Status != "running" && r.Status != "unknown") || time.Now().After(deadline) {
			t.Fatalf("%s lookup expected %s, got %+v", start.Action, want, r)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func nativeScrubSnapshot(t *testing.T, fsid string) map[string]string {
	t.Helper()
	status := map[string]string{}
	for line := range strings.SplitSeq(poolBtrfs(t, "scrub", "status", testPoolMount), "\n") {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
			status[key] = strings.TrimSpace(value)
		}
	}
	if !strings.EqualFold(status["UUID"], fsid) {
		t.Fatalf("native scrub belongs to another filesystem: %v", status)
	}
	return status
}

type scrubCase struct {
	disk, start, stop, priorState string
}

func testBtrfsScrubCancel(t *testing.T, c poolClient, tc scrubCase) {
	t.Helper()
	requireBtrfsFixture(t)
	fixture := poolFilesystem(t)
	if fixture.members != [2]string{"/dev/vda", "/dev/vdb"} {
		t.Fatalf("unexpected physical members for scrub cancel: %v", fixture.members)
	}
	poolProfiles(t, "raid1", "raid1")
	verifyPoolPayload(t)
	before := poolMaintenanceState(t, c, tc.disk, "scrub", tc.priorState)
	if native := nativeScrubSnapshot(t, fixture.fsid); native["Status"] != tc.priorState {
		t.Fatalf("unexpected previous native scrub state: %v", native)
	}
	input := map[string]any{"pool": testPoolName}
	targets := []string{"pool:" + testPoolName}
	if tc.disk != "" {
		input["target"] = tc.disk
		targets = append([]string{"disk:" + tc.disk}, targets...)
	} else {
		input["operation"] = "scrub"
		c.denied(t, "plan", tc.start, map[string]any{"pool": testPoolName, "operation": "scrub", "target": "pool-e2e-a"})
	}
	for _, devid := range []string{"1", "2"} {
		holdScrubLimit(t, fixture.fsid, devid)
	}
	start := cancelReceipt(t, c.call(t, tc.start, input, true), tc.start, targets)
	running := lookupPoolRun(t, c, start, "running")
	native := nativeScrubSnapshot(t, fixture.fsid)
	started := native["Scrub started"]
	if native["Status"] != "running" || started == "" {
		t.Fatalf("expected this scrub to be active at cancellation: %v", native)
	}
	limits := poolBtrfs(t, "scrub", "limit", "--raw", testPoolMount)
	wantLimits := map[string]string{"1": "/dev/vda", "2": "/dev/vdb"}
	for line := range strings.SplitSeq(limits, "\n") {
		f := strings.Fields(line)
		if len(f) == 3 && wantLimits[f[0]] == f[2] && f[1] == "1048576" {
			delete(wantLimits, f[0])
		}
	}
	if len(wantLimits) != 0 {
		t.Fatalf("expected 1 MiB/s on both members during this scrub: %s", limits)
	}
	for _, row := range running.Results {
		v := row.Evidence.Values
		pid, err := strconv.Atoi(v["pid"])
		if row.Evidence.Ref != start.ID || v["identity"] != before["identity"] || v["state"] != "running" ||
			v["started"] != started || err != nil || pid <= 1 {
			t.Fatalf("scrub receipt did not identify the active native worker: %+v", row)
		}
	}

	if tc.disk == "" {
		c.denied(t, "plan", tc.stop, map[string]any{"pool": testPoolName, "operation": "scrub", "target": "pool-e2e-a"})
	}
	active := poolMaintenanceState(t, c, tc.disk, "scrub", "running")
	if active["identity"] != before["identity"] || active["started"] != started {
		t.Fatalf("live status does not match the active scrub: %v", active)
	}
	cancel := cancelReceipt(t, c.call(t, tc.stop, input, true), tc.stop, targets)
	if cancel.ID == start.ID || cancel.RequestID == start.RequestID {
		t.Fatal("cancel reused the original scrub invocation")
	}
	if cancel.Status != "succeeded" {
		t.Errorf("cancel receipt did not confirm cancellation: %+v", cancel)
	} else {
		for _, row := range cancel.Results {
			v := row.Evidence.Values
			if row.Evidence.Ref != cancel.ID || v["identity"] != before["identity"] || v["pool"] != testPoolName ||
				v["filesystem"] != "btrfs" || v["operation"] != "scrub" || v["state"] != "aborted" || v["started"] != started {
				t.Errorf("cancel receipt did not identify the aborted scrub: %+v", row)
			}
		}
		confirmed := lookupPoolRun(t, c, cancel, "succeeded")
		if !reflect.DeepEqual(confirmed, cancel) {
			t.Fatal("cancel lookup returned a different receipt")
		}
	}

	// The original foreground btrfs process returns 1 for ECANCELED. The
	// separate cancel operation succeeds when its own readback is aborted.
	original := lookupPoolRun(t, c, start, "failed")
	for _, row := range original.Results {
		v := row.Evidence.Values
		if row.Evidence.Ref != start.ID || v["identity"] != before["identity"] || v["pool"] != testPoolName ||
			v["filesystem"] != "btrfs" || v["operation"] != "scrub" || v["exit_code"] != "1" || v["state"] != "failed" {
			t.Fatalf("unexpected status for the canceled foreground worker: %+v", row)
		}
	}
	after := nativeScrubSnapshot(t, fixture.fsid)
	if after["Status"] != "aborted" || after["Scrub started"] != started {
		t.Fatalf("expected the observed native scrub to be aborted: %v", after)
	}
	agent := poolMaintenanceState(t, c, tc.disk, "scrub", "aborted")
	if agent["identity"] != before["identity"] || agent["started"] != started {
		t.Fatalf("agent cancellation status is from another scrub: %v", agent)
	}
	if now := poolFilesystem(t); now != fixture {
		t.Fatalf("Btrfs identity changed during cancellation: %+v", now)
	}
	poolProfiles(t, "raid1", "raid1")
	verifyPoolPayload(t)
	t.Logf("native scrub on %s aborted; start run %s and cancel run %s", fixture.fsid, start.ID, cancel.ID)
}

func testPoolOnlyBalance(t *testing.T, c poolClient) {
	t.Helper()
	requireBtrfsFixture(t)
	fixture := poolFilesystem(t)
	if fixture.members != [2]string{"/dev/vda", "/dev/vdb"} {
		t.Fatalf("unexpected Btrfs members: %v", fixture.members)
	}
	verify := func() {
		t.Helper()
		if now := poolFilesystem(t); now != fixture {
			t.Fatalf("Btrfs membership or FSID changed: %+v", now)
		}
		poolProfiles(t, "raid1", "raid1")
		verifyPoolPayload(t)
		if s := poolBtrfs(t, "balance", "status", testPoolMount); s != "No balance found on '"+testPoolMount+"'" {
			t.Fatalf("unexpected native balance state: %s", s)
		}
	}
	verify()
	in := map[string]any{"pool": testPoolName, "operation": "balance"}
	prior := poolMaintenanceState(t, c, "", "balance", "idle")
	poolJob(t, c, "storage.pool.maintenance.start", in, []string{"pool:" + testPoolName}, "balance", prior["identity"])
	// Stopping an idle balance currently fails native preflight with HTTP 502.
	// Only the plan is requested, so an erroneous acceptance cannot dispatch.
	args := poolArgs(t, "storage.pool.maintenance.stop", in)
	args[0] = "plan"
	body, message := c.request(t, 3, args...)
	if len(body) != 0 || strings.TrimSpace(message) != "agent returned HTTP 502" {
		t.Fatalf("idle balance unexpectedly produced a plan or a different error: %s", message)
	}
	after := poolMaintenanceState(t, c, "", "balance", "idle")
	if after["identity"] != prior["identity"] {
		t.Fatalf("balance status refers to another generation: %v", after)
	}
	verify()
}
