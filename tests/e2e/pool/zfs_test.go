//go:build linux && amd64 && integration

package pool_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func zpoolOutput(t *testing.T, c poolClient, args ...string) string {
	t.Helper()
	out, _ := poolCommand(t, c.env, 0, "/usr/sbin/zpool", args...)
	return strings.TrimSpace(string(out))
}

// Check both the immutable pool GUID and the kernel's live mount identity.
type zfsIdentity struct {
	guid, mountID string
}

func zfsFixtureIdentity(t *testing.T, c poolClient, status string) zfsIdentity {
	t.Helper()
	for i, disk := range []string{"vda", "vdb"} {
		serial, err := os.ReadFile("/sys/class/block/" + disk + "/serial")
		if err != nil || strings.TrimSpace(string(serial)) != []string{"pool-e2e-a", "pool-e2e-b"}[i] {
			t.Fatalf("unexpected fixture disk %s: serial %q, err %v", disk, serial, err)
		}
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	var id zfsIdentity
	for line := range strings.SplitSeq(string(mounts), "\n") {
		left, right, _ := strings.Cut(line, " - ")
		lhs, rhs := strings.Fields(left), strings.Fields(right)
		if len(lhs) <= 4 || lhs[4] != testPoolMount {
			continue
		}
		n, err := strconv.ParseUint(lhs[0], 10, 64)
		if err != nil || n == 0 || id.mountID != "" || lhs[3] != "/" || len(rhs) < 2 || rhs[0] != "zfs" || rhs[1] != testPoolName {
			t.Fatalf("unexpected ZFS fixture mount: %s", line)
		}
		id.mountID = lhs[0]
	}
	if id.mountID == "" {
		t.Fatalf("missing ZFS mount at %s", testPoolMount)
	}
	id.guid = zpoolOutput(t, c, "get", "-Hp", "-o", "value", "guid", testPoolName)
	if n, err := strconv.ParseUint(id.guid, 10, 64); err != nil || n == 0 {
		t.Fatalf("invalid ZFS pool GUID %q", id.guid)
	}

	_, table, ok := strings.Cut(status, "config:")
	table, end, closed := strings.Cut(table, "errors:")
	if !ok || !closed || strings.TrimSpace(end) != "No known data errors" {
		t.Fatalf("unexpected pool status: %s", status)
	}
	var names []string
	for line := range strings.SplitSeq(table, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] == "NAME" {
			continue
		}
		if len(f) < 5 || !slices.Equal(f[1:5], []string{"ONLINE", "0", "0", "0"}) {
			t.Fatalf("unhealthy pool or mirror member: %s", line)
		}
		names = append(names, f[0])
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"/dev/vda1", "/dev/vdb1", "mirror-0", testPoolName}) {
		t.Fatalf("expected mirror of both disposable partitions, got %v", names)
	}
	return id
}

type zfsFeatures struct {
	disabled int
	digest   string
}

func zfsReadFeatures(t *testing.T, c poolClient) zfsFeatures {
	t.Helper()
	features := map[string]string{}
	var observed zfsFeatures
	for line := range strings.SplitSeq(zpoolOutput(t, c, "get", "-Hp", "-o", "property,value", "all", testPoolName), "\n") {
		name, state, ok := strings.Cut(line, "\t")
		if !strings.HasPrefix(name, "feature@") {
			continue
		}
		if !ok || features[name] != "" {
			t.Fatalf("invalid ZFS feature row %q", line)
		}
		switch state {
		case "disabled":
			observed.disabled++
		case "enabled", "active":
		default:
			t.Fatalf("unknown ZFS feature state: %s", line)
		}
		features[name] = state
	}
	if len(features) == 0 {
		t.Fatal("no native ZFS features")
	}
	b, err := json.Marshal(features)
	if err != nil {
		t.Fatal(err)
	}
	observed.digest = fmt.Sprintf("%x", sha256.Sum256(b))
	return observed
}

func testZFSMaintenance(t *testing.T, c poolClient) {
	t.Helper()
	const primary = "pool-e2e-a"
	const scrub = "storage.disk.zfs.scrub.start"
	const upgrade = "storage.disk.zfs.upgrade"
	const statusAction = "storage.pool.maintenance.status"
	const advisory = "Enable all features using 'zpool upgrade'"
	targets := []string{"disk:" + primary, "pool:" + testPoolName}
	marker, err := os.ReadFile("/proc/cmdline")
	if err != nil || os.Getenv("UNRAID_CLI_POOL_E2E") != "1" || !slices.Contains(strings.Fields(string(marker)), "unraid_cli_pool_acceptance=1") {
		t.Fatal("ZFS acceptance requires the disposable pool guest")
	}
	nativeStatus := func() string { return zpoolOutput(t, c, "status", "-LP", testPoolName) }
	initial := zfsFixtureIdentity(t, c, nativeStatus())
	verifyPoolPayload(t)
	if got := zpoolOutput(t, c, "get", "-H", "-o", "value", "compatibility", testPoolName); got != "off" {
		t.Fatalf("expected unrestricted upgrade compatibility, got %q", got)
	}

	diskPool := map[string]any{"target": primary, "pool": testPoolName}
	statusInput := map[string]any{"target": primary, "pool": testPoolName, "operation": "scrub"}
	scrubStatus := func(want string) map[string]string {
		t.Helper()
		var result struct{ Values map[string]string }
		if err := json.Unmarshal(c.call(t, statusAction, statusInput, false), &result); err != nil {
			t.Fatal(err)
		}
		v := result.Values
		if v["pool"] != testPoolName || v["filesystem"] != "zfs" || v["operation"] != "scrub" || v["state"] != want || !poolRunID.MatchString(v["identity"]) {
			t.Fatalf("unexpected ZFS scrub status: %v", v)
		}
		return v
	}
	c.denied(t, "call", statusAction, map[string]any{"pool": "pool-denied", "operation": "scrub"})
	c.denied(t, "plan", upgrade, map[string]any{"target": "pool-denied-disk", "pool": testPoolName, "confirm": true})
	identity := scrubStatus("idle")["identity"]
	decode := func(raw []byte, action string) poolJobReceipt {
		t.Helper()
		var r poolJobReceipt
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		r.verify(t, action, targets)
		return r
	}
	job := decode(c.call(t, scrub, diskPool, true), scrub)
	started := job
	deadline := time.Now().Add(90 * time.Second)
	for {
		if job.Status != "running" && job.Status != "unknown" && job.Status != "succeeded" {
			t.Fatalf("scrub failed: %+v", job)
		}
		job = decode(c.cli(t, "run", "lookup", started.RequestID), scrub)
		if job.ID != started.ID || job.RequestID != started.RequestID {
			t.Fatal("lookup returned a different scrub run")
		}
		if job.Status == "succeeded" {
			break
		}
		if job.Status != "running" && job.Status != "unknown" || time.Now().After(deadline) {
			t.Fatalf("no affirmative scrub completion: %+v", job)
		}
		time.Sleep(250 * time.Millisecond)
	}
	for _, row := range job.Results {
		v := row.Evidence.Values
		if row.Evidence.Ref != job.ID || v["filesystem"] != "zfs" || v["pool"] != testPoolName || v["identity"] != identity || v["operation"] != "scrub" || v["state"] != "finished" || v["exit_code"] != "0" {
			t.Fatalf("scrub receipt lacks terminal evidence for the same job: %+v", row)
		}
	}
	status := nativeStatus()
	s := scrubStatus("finished")
	record := s["result"]
	if s["identity"] != identity || !strings.HasPrefix(record, "scrub repaired 0B in ") || !strings.Contains(record, " with 0 errors on ") || !strings.Contains(status, "scan: "+record+"\n") {
		t.Fatalf("scrub CLI evidence %v disagrees with native status: %s", s, status)
	}
	if got := zfsFixtureIdentity(t, c, status); got != initial {
		t.Fatalf("scrub changed pool identity: %+v -> %+v", initial, got)
	}
	verifyPoolPayload(t)
	t.Logf("ZFS scrub %s confirmed by native status on pool GUID %s", job.ID, initial.guid)

	before := zfsReadFeatures(t, c)
	if before.disabled == 0 || !strings.Contains(status, advisory) {
		t.Fatalf("no native ZFS upgrade available: %d disabled features; %s", before.disabled, status)
	}
	receipt := decode(c.call(t, upgrade, map[string]any{"target": primary, "pool": testPoolName, "confirm": true}, true), upgrade)
	if receipt.Status != "succeeded" {
		t.Fatalf("upgrade did not succeed: %+v", receipt)
	}
	after := zfsReadFeatures(t, c)
	status = nativeStatus()
	if after.disabled >= before.disabled || after.digest == before.digest || strings.Contains(status, advisory) || strings.Contains(status, "Upgrade the pool using 'zpool upgrade'") {
		t.Fatalf("upgrade not confirmed by native feature states: before %+v, after %+v; %s", before, after, status)
	}
	for _, row := range receipt.Results {
		v := row.Evidence.Values
		if row.Evidence.Ref != receipt.ID || v["filesystem"] != "zfs" || v["pool"] != testPoolName || v["identity"] != identity || v["operation"] != "upgrade" || v["state"] != "upgraded" || v["features"] != after.digest || v["disabled_features"] != strconv.Itoa(after.disabled) {
			t.Fatalf("upgrade receipt disagrees with native readback: %+v; native %+v", row, after)
		}
	}
	if got := zfsFixtureIdentity(t, c, status); got != initial {
		t.Fatalf("upgrade changed pool identity: %+v -> %+v", initial, got)
	}
	verifyPoolPayload(t)
	t.Logf("ZFS upgrade %s confirmed for GUID %s; disabled features %d -> %d; original mirror and 32 MiB payload verified", receipt.ID, initial.guid, before.disabled, after.disabled)
}
