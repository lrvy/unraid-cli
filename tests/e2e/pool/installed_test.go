//go:build linux && amd64 && integration

package pool_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The installed variant uses files owned by this run and a private mount
// namespace. It cannot operate on the installed guest's array or boot pool.
func TestInstalledBtrfs(t *testing.T) {
	if os.Getenv("UNRAID_INSTALLED_POOL_E2E") != "1" {
		t.Skip("requires tests/e2e/pool/installed-private.sh on the designated guest")
	}
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	if read("/etc/unraid-version") != `version="7.4.1"` || !strings.HasSuffix(read("/proc/sys/kernel/osrelease"), "-Unraid") {
		t.Fatal("requires installed Unraid 7.4.1")
	}
	mntns, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil || os.Getenv("OUTER_POOL_MOUNT_NS") == "" || mntns == os.Getenv("OUTER_POOL_MOUNT_NS") {
		t.Fatal("requires private mount namespace")
	}
	// Only allow the three scheduling writes inside the private mounts provided
	// by the runner. An enclosing guest rootfs may itself be memory-backed.
	mounts := strings.Split(read("/proc/self/mountinfo"), "\n")
	for _, path := range []string{"/boot/config/plugins", "/var/log/plugins", "/etc/cron.d"} {
		var found bool
		for _, line := range mounts {
			f := strings.Fields(line)
			if len(f) > 5 && f[4] == path && strings.Contains(line, " - tmpfs pool-schedule-fixture ") {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing private scheduling mount %s", path)
		}
	}
	root := os.Getenv("POOL_SCRATCH")
	if filepath.Dir(root) != "/var/tmp" || !strings.HasPrefix(filepath.Base(root), "unraid-btrfs.") {
		t.Fatal("missing fixture directory")
	}
	var devices [2]string
	for i, name := range []string{"a", "b"} {
		loop := os.Getenv("POOL_LOOP_" + strings.ToUpper(name))
		if !regexp.MustCompile(`^/dev/loop[0-9]+$`).MatchString(loop) || read("/sys/class/block/"+filepath.Base(loop)+"/loop/backing_file") != filepath.Join(root, name+".img") {
			t.Fatal("loop device does not belong to this fixture")
		}
		devices[i] = loop
	}
	slices.Sort(devices[:])
	if devices[0] == devices[1] {
		t.Fatal("expected distinct member devices")
	}
	if got := poolFilesystem(t); got.members != devices {
		t.Fatal("live native pool membership differs")
	}
	runPoolSuite(t, os.Getenv("TEST_AGENT"), os.Getenv("TEST_CLI"), "btrfs", devices, true)
}

func testBtrfsCancellation(t *testing.T, c poolClient) {
	t.Helper()
	fixture := poolFilesystem(t)
	// Throttle only the test filesystem. Its tiny scratch payload would
	// otherwise complete before the next CLI process can request cancellation.
	for _, id := range []string{"1", "2"} {
		holdScrubLimit(t, fixture.fsid, id)
	}
	inputs := map[string]any{"pool": testPoolName, "operation": "scrub"}
	for _, cancel := range []string{"storage.pool.maintenance.stop", "storage.disk.btrfs.scrub.cancel"} {
		var start, end poolJobReceipt
		if err := json.Unmarshal(c.call(t, "storage.pool.maintenance.start", inputs, true), &start); err != nil {
			t.Fatal(err)
		}
		start.verify(t, "storage.pool.maintenance.start", []string{"pool:" + testPoolName})
		if start.Status != "running" {
			t.Fatalf("unexpected start result %s", start.Status)
		}
		poolMaintenanceState(t, c, "", "scrub", "running")
		cancelIn := inputs
		targets := []string{"pool:" + testPoolName}
		if strings.HasPrefix(cancel, "storage.disk.") {
			cancelIn = map[string]any{"pool": testPoolName, "target": "pool-e2e-a"}
			targets = []string{"disk:pool-e2e-a", "pool:" + testPoolName}
		}
		if err := json.Unmarshal(c.call(t, cancel, cancelIn, true), &end); err != nil {
			t.Fatal(err)
		}
		end.verify(t, cancel, targets)
		if end.Status != "succeeded" || end.Results[0].Evidence.Values["state"] != "aborted" {
			t.Fatalf("unverified cancel receipt: %+v", end)
		}
		native := nativeScrubSnapshot(t, fixture.fsid)
		if native["Status"] != "aborted" || native["Scrub started"] == "" {
			t.Fatalf("native cancellation differs: %v", native)
		}
		original := lookupPoolRun(t, c, start, "failed")
		for _, row := range original.Results {
			if row.Evidence.Ref != start.ID || row.Evidence.Values["exit_code"] != "1" || row.Evidence.Values["state"] != "failed" {
				t.Fatalf("original canceled worker lacks its own native exit: %+v", row)
			}
		}

		t.Logf("%s canceled the active generic scrub on the scratch FSID", cancel)
	}
	if poolFilesystem(t) != fixture {
		t.Fatal("filesystem identity changed after cancellation")
	}
	verifyPoolPayload(t)
}
