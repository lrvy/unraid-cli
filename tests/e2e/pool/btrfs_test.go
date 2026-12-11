//go:build linux && amd64 && integration

package pool_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const testPoolName = "pooltest"
const testPoolMount = "/mnt/" + testPoolName

// These are observations of the mounted filesystem, independent of the agent.
type btrfsFixture struct {
	fsid    string
	members [2]string
}

func poolBtrfs(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/sbin/btrfs", args...)
	cmd.Env = []string{"LC_ALL=C", "PATH=/sbin:/bin:/usr/sbin:/usr/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("native btrfs %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

var poolUUID = regexp.MustCompile(`(?i)\buuid:\s*([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b`)
var poolRunID = regexp.MustCompile(`^[a-f0-9]{64}$`)
var poolRequestID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`)

func poolFilesystem(t *testing.T) btrfsFixture {
	t.Helper()
	var fs syscall.Statfs_t
	if err := syscall.Statfs(testPoolMount, &fs); err != nil || fs.Type != 0x9123683e {
		t.Fatalf("%s must be mounted as Btrfs: type %x, err %v", testPoolMount, fs.Type, err)
	}
	out := poolBtrfs(t, "filesystem", "show", "--raw", testPoolMount)
	uuids := poolUUID.FindAllStringSubmatch(out, -1)
	if len(uuids) != 1 {
		t.Fatalf("expected one native filesystem UUID in %q", out)
	}
	var members []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 0 && f[0] == "devid" {
			if len(f) < 4 || f[len(f)-2] != "path" {
				t.Fatalf("unexpected Btrfs member: %s", line)
			}
			members = append(members, f[len(f)-1])
		}
	}
	slices.Sort(members)
	if len(members) != 2 || members[0] == members[1] {
		t.Fatalf("expected two distinct Btrfs devices, got %v", members)
	}
	return btrfsFixture{strings.ToLower(uuids[0][1]), [2]string{members[0], members[1]}}
}

func poolProfiles(t *testing.T, data, metadata string) {
	t.Helper()
	out := poolBtrfs(t, "filesystem", "df", "--raw", testPoolMount)
	found := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		header, _, _ := strings.Cut(strings.TrimSpace(line), ":")
		kind, profile, _ := strings.Cut(header, ", ")
		switch kind {
		case "Data", "Metadata":
			want := data
			if kind == "Metadata" {
				want = metadata
			}
			if !strings.EqualFold(profile, want) {
				t.Fatalf("unexpected %s allocation %q, want only %s: %s", kind, profile, want, out)
			}
			found[kind] = true
		case "Data+Metadata":
			t.Fatalf("fixture requires separate data and metadata allocations: %s", out)
		}
	}
	if !found["Data"] || !found["Metadata"] {
		t.Fatalf("missing Data or Metadata allocations: %s", out)
	}
}

type poolJobReceipt struct {
	ID, Action, Status string
	RequestID          string `json:"request_id"`
	Targets            []string
	Results            []struct {
		Target, Status string
		Evidence       struct {
			Ref    string
			Values map[string]string
		}
	}
}

func (r poolJobReceipt) verify(t *testing.T, action string, targets []string) {
	t.Helper()
	if r.Action != action || !poolRunID.MatchString(r.ID) || !poolRequestID.MatchString(r.RequestID) ||
		!slices.Equal(r.Targets, targets) || len(r.Results) != len(targets) {
		t.Fatalf("unexpected %s receipt identity: %+v", action, r)
	}
	for i, row := range r.Results {
		if row.Target != targets[i] || row.Status != r.Status {
			t.Fatalf("mismatched %s receipt row: %+v", action, row)
		}
	}
}

func poolJob(t *testing.T, c poolClient, action string, input map[string]any, targets []string, operation, identity string) {
	t.Helper()
	var launch poolJobReceipt
	if err := json.Unmarshal(c.call(t, action, input, true), &launch); err != nil {
		t.Fatal(err)
	}
	launch.verify(t, action, targets)
	if launch.Status != "running" && launch.Status != "succeeded" && launch.Status != "unknown" {
		t.Fatalf("%s launch failed: %+v", action, launch)
	}
	deadline := time.Now().Add(90 * time.Second)
	for {
		var r poolJobReceipt
		if err := json.Unmarshal(c.cli(t, "run", "lookup", launch.RequestID), &r); err != nil {
			t.Fatal(err)
		}
		r.verify(t, action, targets)
		if r.ID != launch.ID || r.RequestID != launch.RequestID {
			t.Fatalf("%s lookup returned another job", action)
		}
		switch r.Status {
		case "succeeded":
			for _, row := range r.Results {
				v := row.Evidence.Values
				if row.Evidence.Ref != r.ID || v["filesystem"] != "btrfs" || v["pool"] != testPoolName ||
					v["operation"] != operation || v["identity"] != identity || v["state"] != "finished" || v["exit_code"] != "0" {
					t.Fatalf("%s did not confirm the same native job: %+v", action, row)
				}
				if profile, ok := input["profile"].(string); ok &&
					(v["requested_profile"] != profile || v["data_profiles"] != profile || v["metadata_profiles"] != profile) {
					t.Fatalf("conversion receipt did not verify both profiles: %v", v)
				}
			}
			t.Logf("%s completed as %s for %v", action, r.ID, targets)
			return
		case "running", "unknown":
			// A foreground job may exit between reading its PID and its exit
			// record. Only a subsequent affirmative lookup can pass the test.
			if time.Now().After(deadline) {
				t.Fatalf("%s never produced confirmed terminal evidence: %+v", action, r)
			}
			time.Sleep(250 * time.Millisecond)
		default:
			t.Fatalf("%s ended in unexpected state: %+v", action, r)
		}
	}
}

func poolMaintenanceState(t *testing.T, c poolClient, disk, operation, state string) map[string]string {
	t.Helper()
	in := map[string]any{"pool": testPoolName, "operation": operation}
	if disk != "" {
		in["target"] = disk
	}
	var result struct{ Values map[string]string }
	if err := json.Unmarshal(c.call(t, "storage.pool.maintenance.status", in, false), &result); err != nil {
		t.Fatal(err)
	}
	v := result.Values
	if v["filesystem"] != "btrfs" || v["pool"] != testPoolName || v["operation"] != operation ||
		v["state"] != state || !poolRunID.MatchString(v["identity"]) {
		t.Fatalf("expected %s %s on the test filesystem, got %v", state, operation, v)
	}
	return v
}

func requireBtrfsFixture(t *testing.T) {
	t.Helper()
	if os.Getenv("UNRAID_CLI_POOL_E2E") != "1" {
		t.Skip("set UNRAID_CLI_POOL_E2E=1 in the disposable Btrfs guest")
	}
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	if !slices.Contains(strings.Fields(read("/proc/cmdline")), "unraid_cli_pool_acceptance=1") ||
		!strings.HasSuffix(read("/proc/sys/kernel/osrelease"), "-Unraid") {
		t.Fatal("requires the dedicated Unraid pool acceptance guest")
	}
	for dev, serial := range map[string]string{"vda": "pool-e2e-a", "vdb": "pool-e2e-b"} {
		if got := read("/sys/class/block/" + dev + "/serial"); got != serial {
			t.Fatalf("unexpected serial for %s: %q", dev, got)
		}
	}
	var mounts int
	for line := range strings.SplitSeq(read("/proc/self/mountinfo"), "\n") {
		left, right, _ := strings.Cut(line, " - ")
		fields := strings.Fields(left)
		if len(fields) > 4 && fields[4] == testPoolMount {
			filesystem := strings.Fields(right)
			if fields[3] != "/" || len(filesystem) < 2 || filesystem[0] != "btrfs" ||
				(filesystem[1] != "/dev/vda" && filesystem[1] != "/dev/vdb") {
				t.Fatalf("unexpected fixture mount: %s", line)
			}
			mounts++
		}
	}
	if mounts != 1 {
		t.Fatalf("expected one mount at %s, got %d", testPoolMount, mounts)
	}
}

func verifyPoolPayload(t *testing.T) {
	t.Helper()
	const path = testPoolMount + "/fixture.bin"
	const expected = "05a3e1bf86d056fdb6a7ec5092b425199e9aa5bc498441b2144bf8cbdf6561b1"
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Mode().IsRegular() || st.Size() != 32<<20 {
		t.Fatalf("unexpected fixture file: mode %s, bytes %d", st.Mode(), st.Size())
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, f)
	if err != nil || n != 32<<20 || fmt.Sprintf("%x", sum.Sum(nil)) != expected {
		t.Fatalf("unexpected fixture content: bytes %d, SHA-256 %x, err %v", n, sum.Sum(nil), err)
	}
}

func testBtrfsMaintenance(t *testing.T, c poolClient, devices [2]string) {
	t.Helper()
	initial := poolFilesystem(t)
	if initial.members != devices {
		t.Fatalf("fixture mount does not comprise the two expected whole disks: %v", initial.members)
	}
	verify := func(data, metadata string) {
		t.Helper()
		if current := poolFilesystem(t); current != initial {
			t.Fatalf("Btrfs identity changed: %+v -> %+v", initial, current)
		}
		poolProfiles(t, data, metadata)
		verifyPoolPayload(t)
	}
	verify("single", "single")
	t.Logf("Btrfs FSID %s on %v", initial.fsid, initial.members)
	const status = "storage.pool.maintenance.status"
	const primary = "pool-e2e-a"
	diskPool := map[string]any{"target": primary, "pool": testPoolName}
	targets := []string{"disk:" + primary, "pool:" + testPoolName}
	c.denied(t, "call", status, map[string]any{"pool": "pool-denied", "operation": "scrub"})

	scrub := poolMaintenanceState(t, c, primary, "scrub", "idle")
	poolJob(t, c, "storage.disk.btrfs.scrub.start", diskPool, targets, "scrub", scrub["identity"])
	after := poolMaintenanceState(t, c, primary, "scrub", "finished")
	nativeScrub := poolBtrfs(t, "scrub", "status", testPoolMount)
	fields := map[string]string{}
	for line := range strings.SplitSeq(nativeScrub, "\n") {
		key, val, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok {
			fields[key] = strings.TrimSpace(val)
		}
	}
	if after["identity"] != scrub["identity"] || after["errors"] != "no errors found" ||
		!strings.EqualFold(fields["UUID"], initial.fsid) || fields["Status"] != "finished" ||
		fields["Error summary"] != after["errors"] {
		t.Fatalf("scrub completion differs between CLI %v and native status %q", after, nativeScrub)
	}
	verify("single", "single")

	balance := poolMaintenanceState(t, c, primary, "balance", "idle")
	poolJob(t, c, "storage.disk.btrfs.balance.start", diskPool, targets, "balance", balance["identity"])
	checkIdle := func(disk, identity string) {
		t.Helper()
		if end := poolMaintenanceState(t, c, disk, "balance", "idle"); end["identity"] != identity {
			t.Fatalf("balance changed the identity of the selected filesystem: %v", end)
		}
		if out := poolBtrfs(t, "balance", "status", testPoolMount); out != "No balance found on '"+testPoolMount+"'" {
			t.Fatalf("native balance is not idle: %q", out)
		}
	}
	checkIdle(primary, balance["identity"])
	verify("single", "single")

	pool := poolMaintenanceState(t, c, "", "balance", "idle")
	poolJob(t, c, "storage.pool.balance.convert.start", map[string]any{"pool": testPoolName, "profile": "raid1"},
		[]string{"pool:" + testPoolName}, "balance", pool["identity"])
	checkIdle("", pool["identity"])
	verify("raid1", "raid1")
	t.Logf("verified data and metadata RAID1, the original FSID, both member devices and the 32 MiB payload")
}
