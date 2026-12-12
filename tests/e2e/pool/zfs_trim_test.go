//go:build linux && amd64 && integration

package pool_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Read both named leaves from the native CLI, independently of the agent's receipt.
func zfsTrimLeaves(t *testing.T, c poolClient, complete bool) map[string]string {
	t.Helper()
	out := zpoolOutput(t, c, "status", "-tLP", testPoolName)
	states := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || !strings.HasPrefix(f[0], "/dev/") {
			continue
		}
		if f[0] != "/dev/vda1" && f[0] != "/dev/vdb1" || states[f[0]] != "" || len(f) < 6 || f[1] != "ONLINE" {
			t.Fatalf("unexpected ZFS leaf in trim status: %s", line)
		}
		_, rest, ok := strings.Cut(strings.TrimSpace(line), "(")
		state, closed := strings.CutSuffix(rest, ")")
		if !ok || !closed {
			t.Fatalf("missing ZFS leaf trim status: %s", line)
		}
		if complete {
			stamp, ok := strings.CutPrefix(state, "100% trimmed, completed at ")
			if !ok {
				t.Fatalf("leaf %s did not complete TRIM: %q", f[0], state)
			}
			if _, err := time.Parse(time.ANSIC, stamp); err != nil {
				t.Fatalf("invalid native completion stamp %q: %v", stamp, err)
			}
		} else if state != "untrimmed" {
			t.Fatalf("expected a fresh untrimmed leaf: %s", line)
		}
		states[f[0]] = state
	}
	if len(states) != 2 {
		t.Fatalf("expected both partition leaves in trim status: %s", out)
	}
	return states
}

func testZFSTrim(t *testing.T, c poolClient) {
	t.Helper()
	const action = "storage.trim.run"
	identity := zfsFixtureIdentity(t, c, zpoolOutput(t, c, "status", "-LP", testPoolName))
	verifyPoolPayload(t)
	if got := zpoolOutput(t, c, "get", "-H", "-o", "value", "autotrim", testPoolName); got != "off" {
		t.Fatalf("expected autotrim off in fresh guest: %q", got)
	}
	counts := map[string]trimDiskStat{}
	for _, disk := range []string{"vda", "vdb"} {
		counts[disk] = trimCounters(t, disk)
	}
	initial := zfsTrimLeaves(t, c, false)
	targets := []string{"pool:" + testPoolName}
	start := cancelReceipt(t, c.call(t, action, map[string]any{"target": testPoolName}, true), action, targets)
	if start.Status != "running" && start.Status != "unknown" && start.Status != "succeeded" {
		t.Fatalf("trim launch failed: %+v", start)
	}
	final := lookupPoolRun(t, c, start, "succeeded")
	states := zfsTrimLeaves(t, c, true)
	data, err := json.Marshal(states)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	row := final.Results[0]
	v := row.Evidence.Values
	if row.Evidence.Ref != start.ID || v["pool"] != testPoolName || v["filesystem"] != "zfs" || v["exit_code"] != "0" || v["devices_completed"] != "2" || v["device_status_digest"] != digest {
		t.Fatalf("TRIM receipt disagrees with native leaves %+v: %+v", states, row)
	}
	for _, disk := range []string{"vda", "vdb"} {
		now := trimCounters(t, disk)
		old := counts[disk]
		if now.requests <= old.requests || now.sectors <= old.sectors {
			t.Fatalf("%s: no completed block discards before %+v, after %+v", disk, old, now)
		}
		leaf := "/dev/" + disk + "1"
		t.Logf("%s: %q -> %q, %s discard requests +%d, sectors +%d", leaf, initial[leaf], states[leaf], disk, now.requests-old.requests, now.sectors-old.sectors)
	}
	if got := zfsFixtureIdentity(t, c, zpoolOutput(t, c, "status", "-LP", testPoolName)); got != identity {
		t.Fatalf("TRIM changed fixture identity: %+v -> %+v", identity, got)
	}
	verifyPoolPayload(t)
	t.Logf("ZFS TRIM run=%s pool GUID=%s devices_completed=2 exit=0 digest=%s; original 32 MiB payload verified", start.ID, identity.guid, digest)
}
