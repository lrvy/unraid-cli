//go:build linux && amd64 && integration

package pool_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func repairTargetHash(t *testing.T) string {
	t.Helper()
	// A claim on a mounted partition excludes this read of its whole disk.
	f, err := os.OpenFile("/dev/vda", os.O_RDONLY|syscall.O_EXCL|syscall.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil || n != 512<<20 {
		t.Fatalf("target hash covered %d bytes: %v", n, err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func repairSiblingWrites(t *testing.T) uint64 {
	t.Helper()
	b, err := os.ReadFile("/sys/class/block/vdb/stat")
	fields := strings.Fields(string(b))
	if err != nil || len(fields) < 11 {
		t.Fatalf("cannot read sibling disk counters: %v", err)
	}
	sectors, err := strconv.ParseUint(fields[6], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return sectors
}

func repairReceipt(t *testing.T, body []byte) poolJobReceipt {
	t.Helper()
	var r poolJobReceipt
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatal(err)
	}
	r.verify(t, fsCheckAction, []string{"disk:" + fsCheckDisk})
	return r
}

// The operator holds a token for A alone. A valid repair plan for A must
// still be denied when the CLI explicitly submits it for sibling B.
func verifyRepairScope(t *testing.T, c poolClient) string {
	t.Helper()
	sibling := map[string]any{"target": fsCheckSibling, "mode": "repair"}
	c.denied(t, "plan", fsCheckAction, sibling)
	args := poolArgs(t, fsCheckAction, map[string]any{"target": fsCheckDisk, "mode": "repair"})
	args[0] = "plan"
	var plan struct {
		ID, Action string
		Targets    []string
	}
	if err := json.Unmarshal(c.cli(t, args...), &plan); err != nil {
		t.Fatal(err)
	}
	if !poolRequestID.MatchString(plan.ID) || plan.Action != fsCheckAction || !slices.Equal(plan.Targets, []string{"disk:" + fsCheckDisk}) {
		t.Fatalf("incorrect target repair plan: %+v", plan)
	}
	siblingArgs := append(poolArgs(t, fsCheckAction, sibling), "--apply", "--plan", plan.ID)
	_, stderr := c.request(t, 2, siblingArgs...)
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	if len(lines) != 2 || !poolRequestID.MatchString(lines[0]) || lines[1] != "agent returned HTTP 403" {
		t.Fatalf("expected sibling repair apply to be denied, got %q", stderr)
	}
	requireNoCheckOutput(t, fsCheckSibling)
	t.Logf("sibling repair denied at plan and apply using target plan %s", plan.ID)
	return plan.ID
}

func checkRepairPhase(t *testing.T, c poolClient, env []string, fs, mode, wantStatus, wantExit string) poolJobReceipt {
	t.Helper()
	args := poolArgs(t, fsCheckAction, map[string]any{"target": fsCheckDisk, "mode": mode})
	args = append(args, "--apply")
	if mode == "repair" {
		args = append(args, "--plan", verifyRepairScope(t, c))
	}
	body, stderr := c.request(t, 0, args...)
	start := repairReceipt(t, body)
	if strings.TrimSpace(stderr) != start.RequestID {
		t.Fatalf("incorrect request ID for %s: %q", mode, stderr)
	}
	r := start
	for deadline := time.Now().Add(90 * time.Second); r.Status == "unknown" || r.Status == "running"; {
		if time.Now().After(deadline) {
			t.Fatalf("%s %s still %s", fs, mode, r.Status)
		}
		time.Sleep(100 * time.Millisecond)
		r = repairReceipt(t, c.cli(t, "run", "lookup", start.RequestID))
		if r.ID != start.ID || r.RequestID != start.RequestID {
			t.Fatal("lookup returned another operation")
		}
	}

	path := fsCheckLogs + fsCheckDisk
	log, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if fs == "xfs" {
		t.Logf("native xfs_repair %s output for run %s:\n%s", mode, r.ID, log)
	}
	exit, err := os.ReadFile(path + ".exit")
	if err != nil || string(exit) != wantExit+"\n" || r.Status != wantStatus {
		t.Fatalf("%s %s native exit %q (%v) gateway %s, expected %s/%s; log:\n%s", fs, mode, exit, err, r.Status, wantExit, wantStatus, log)
	}
	// The stock wrapper returns its completed checker exit from "status".
	statusCode, err := strconv.Atoi(wantExit)
	if err != nil {
		t.Fatal(err)
	}
	wrapper := "ext_check"
	if fs == "xfs" {
		wrapper = "xfs_check"
	}
	statusLog, _ := poolCommand(t, env, statusCode, "/usr/local/emhttp/webGui/scripts/"+wrapper, "status", fsCheckNode, fsCheckDisk)
	if !bytes.Equal(log, statusLog) || len(log) == 0 {
		t.Fatalf("native %s status differs from persisted log for %s", wrapper, mode)
	}
	if fs == "xfs" {
		verifyXFSRepairLog(t, log, mode, wantExit)
	} else {
		defect := strings.Contains(strings.ToLower(string(log)), "ref count is 2, should be 1")
		if (wantExit == "4" && !defect) || (wantExit == "0" && defect) {
			t.Fatalf("unexpected inode link diagnosis after ext4 %s: %s", mode, log)
		}
	}
	wantState := "finished"
	if wantStatus == "failed" {
		wantState = "checker_reported_error"
	}
	tail := sha256.Sum256(log[max(0, len(log)-(64<<10)):])
	row := r.Results[0]
	v := row.Evidence.Values
	if row.Evidence.Ref != r.ID || v["disk_id"] != fsCheckDisk || v["filesystem"] != fs ||
		v["mode"] != mode || v["fs_status"] != "Unmounted" || v["state"] != wantState ||
		v["exit_code"] != wantExit || !poolRunID.MatchString(v["identity"]) ||
		v["log_bytes"] != strconv.Itoa(len(log)) || v["log_tail_sha256"] != fmt.Sprintf("%x", tail) {
		t.Fatalf("receipt disagrees with native %s %s: %+v", fs, mode, row)
	}
	t.Logf("%s %s request=%s run=%s native_exit=%s gateway=%s state=%s log_bytes=%d tail_sha256=%x", fs, mode, r.RequestID, r.ID, wantExit, r.Status, wantState, len(log), tail)
	return r
}

func TestExt4RepairLiveTLS(t *testing.T) {
	requireOfflineCheckGuest(t, "ext4-repair")
	testOfflineRepair(t, "ext4", "4", "1")
}

func testOfflineRepair(t *testing.T, filesystem, damagedExit, repairedExit string) {
	t.Helper()
	dir := t.TempDir()
	state, token := filepath.Join(dir, "state"), filepath.Join(dir, "operator.token")
	env := []string{"HOME=" + dir, "PATH=/usr/local/sbin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	fs, _ := poolCommand(t, env, 0, "/sbin/blkid", "-p", "-s", "TYPE", "-o", "value", fsCheckNode)
	if strings.TrimSpace(string(fs)) != filesystem {
		t.Fatalf("expected %s on %s, got %q", filesystem, fsCheckNode, fs)
	}
	poolCommand(t, env, 0, poolAgent, "--state-dir", state, "policy", "set", "--only-write-domain", "storage")
	poolCommand(t, env, 0, poolAgent, "--state-dir", state, "token", "issue", "--label", filesystem+"-repair",
		"--actions", fsCheckAction, "--targets", "disk:"+fsCheckDisk, "--out", token)
	cert, key, roots := poolCredentials(t, dir)
	c, stop := startFSCheckAgent(t, state, token, cert, key, roots, env)
	c.denied(t, "plan", fsCheckAction, map[string]any{"target": fsCheckSibling, "mode": "repair"})
	requireNoCheckOutput(t, fsCheckDisk)
	requireNoCheckOutput(t, fsCheckSibling)
	siblingBefore := repairSiblingWrites(t)
	before := repairTargetHash(t)
	var runs []poolJobReceipt
	for _, phase := range []struct{ mode, status, exit string }{
		{"check", "failed", damagedExit}, {"repair", "succeeded", repairedExit}, {"check", "succeeded", "0"},
	} {
		r := checkRepairPhase(t, c, env, filesystem, phase.mode, phase.status, phase.exit)
		for _, prev := range runs {
			if prev.ID == r.ID || prev.RequestID == r.RequestID || r.Results[0].Evidence.Values["identity"] != prev.Results[0].Evidence.Values["identity"] {
				t.Fatal("expected distinct operations bound to the same offline device")
			}
		}
		after := repairTargetHash(t)
		if (phase.mode == "repair") != (before != after) {
			t.Fatalf("unexpected whole-disk change during %s: %s -> %s", phase.mode, before, after)
		}
		if repairSiblingWrites(t) != siblingBefore {
			t.Fatal("sibling disk received writes")
		}
		requireNoCheckOutput(t, fsCheckSibling)
		t.Logf("target SHA-256 %s -> %s, sibling written sectors unchanged at %d", before, after, siblingBefore)
		before = after
		runs = append(runs, r)
	}

	if filesystem == "ext4" {
		// The normal final CLI check may take e2fsck's clean fast path.
		// Force a separate full read-only scan to verify all five passes.
		scan, _ := poolCommand(t, env, 0, "/sbin/e2fsck", "-f", "-n", fsCheckNode)
		for n := 1; n <= 5; n++ {
			if !bytes.Contains(scan, []byte(fmt.Sprintf("Pass %d:", n))) {
				t.Fatalf("missing pass %d from forced offline e2fsck: %s", n, scan)
			}
		}
		if repairTargetHash(t) != before || repairSiblingWrites(t) != siblingBefore {
			t.Fatal("forced read-only scan changed a fixture disk")
		}
		t.Log("independent e2fsck -f -n completed all five passes with exit 0 and unchanged disk bytes")
	}

	stop()
	c, _ = startFSCheckAgent(t, state, token, cert, key, roots, env)
	for _, run := range runs {
		for _, id := range []string{run.RequestID, run.ID} {
			if got := repairReceipt(t, c.cli(t, "run", "lookup", id)); !reflect.DeepEqual(got, run) {
				t.Fatalf("Agent restart changed terminal receipt %s", id)
			}
		}
	}
}
