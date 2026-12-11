//go:build linux && amd64 && integration

package pool_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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

const fsCancelAction = "storage.disk.filesystem.check.cancel"

func cancelRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.TrimSpace(string(b))
}

func cancelWrite(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value+"\n"), 0); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// Only this test's new Agent and its children enter the leaf. The client,
// PID 1 and the before/after full-disk hashing remain outside the limit.
func fsCheckIOGroup(t *testing.T) (string, string) {
	t.Helper()
	const root = "/sys/fs/cgroup"
	const cgroup2Magic = 0x63677270
	var fs syscall.Statfs_t
	if err := syscall.Statfs(root, &fs); err != nil {
		t.Fatal(err)
	}
	if fs.Type != cgroup2Magic {
		if err := syscall.Mount("cgroup2", root, "cgroup2", 0, ""); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := syscall.Unmount(root, 0); err != nil {
				t.Errorf("unmount test cgroup2: %v", err)
			}
		})
	}
	if !slices.Contains(strings.Fields(cancelRead(t, root+"/cgroup.controllers")), "io") {
		t.Fatal("Unraid guest requires the cgroup v2 io controller")
	}
	cancelWrite(t, root+"/cgroup.subtree_control", "+io")
	group, err := os.MkdirTemp(root, "fscheck-cancel-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(group); err != nil {
			t.Errorf("remove test I/O group: %v", err)
		}
	})
	dev := cancelRead(t, "/sys/class/block/vda/dev")
	cancelWrite(t, group+"/io.max", dev+" rbps=2097152 riops=128")
	line := strings.Fields(cancelRead(t, group+"/io.max"))
	if len(line) == 0 || line[0] != dev || !slices.Contains(line, "rbps=2097152") || !slices.Contains(line, "riops=128") {
		t.Fatalf("incorrect read limit: %v", line)
	}
	return group, dev
}

func fsCheckGroupReadBytes(t *testing.T, group, dev string) uint64 {
	t.Helper()
	for line := range strings.SplitSeq(cancelRead(t, group+"/io.stat"), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != dev {
			continue
		}
		for _, field := range fields[1:] {
			if value, ok := strings.CutPrefix(field, "rbytes="); ok {
				n, err := strconv.ParseUint(value, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
		}
		// A newly configured device can appear with no counters until its first I/O.
		if len(fields) == 1 {
			return 0
		}
		t.Fatalf("no rbytes counter for %s: %s", dev, line)
	}
	return 0
}

// Require the real, read-only checker in the Agent's group and evidence that
// it started writing this invocation's stock log before sending cancellation.
func fsCheckPID(t *testing.T, group string) int {
	t.Helper()
	binary, err := os.Stat("/sbin/btrfs")
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("/sbin/btrfs\x00check\x00--readonly\x00" + fsCheckNode + "\x00")
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		for _, s := range strings.Fields(cancelRead(t, group+"/cgroup.procs")) {
			args, err := os.ReadFile("/proc/" + s + "/cmdline")
			if err != nil || !bytes.Equal(args, want) {
				continue
			}
			elf, err := os.Stat("/proc/" + s + "/exe")
			if err != nil || !os.SameFile(elf, binary) {
				t.Fatalf("PID %s has unexpected executable: %v", s, err)
			}
			st, err := os.Stat(fsCheckLogs + fsCheckDisk)
			if err == nil && st.Size() > 0 {
				pid, err := strconv.Atoi(s)
				if err != nil || pid <= 1 {
					t.Fatalf("invalid worker PID %q", s)
				}
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("did not observe an active stock read-only checker and its native log")
	return 0
}

func fsCancelReceipt(t *testing.T, body []byte, action string) poolJobReceipt {
	t.Helper()
	var r poolJobReceipt
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatal(err)
	}
	r.verify(t, action, []string{"disk:" + fsCheckDisk})
	return r
}

func TestFSCheckCancelLiveTLS(t *testing.T) {
	requireFSCheckGuest(t)
	if !slices.Contains(strings.Fields(cancelRead(t, "/proc/cmdline")), "unraid_cli_fscheck_cancel=1") {
		t.Skip("requires the opt-in fscheck cancellation guest")
	}
	group, dev := fsCheckIOGroup(t)
	dir := t.TempDir()
	state, token := filepath.Join(dir, "state"), filepath.Join(dir, "operator.token")
	env := []string{"HOME=" + dir, "PATH=/usr/local/sbin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	poolCommand(t, env, 0, poolAgent, "--state-dir", state, "policy", "set", "--only-write-domain", "storage")
	poolCommand(t, env, 0, poolAgent, "--state-dir", state, "token", "issue", "--label", "disposable-fscheck-cancel",
		"--actions", fsCheckAction+","+fsCancelAction, "--targets", "disk:"+fsCheckDisk, "--out", token)
	cert, key, roots := poolCredentials(t, dir)
	c, stop := startFSCheckAgentInGroup(t, state, token, cert, key, roots, env, group)
	// Only the native checker should remain limited while the Agent independently
	// reprobes identity for cancellation. Identify the Agent before any job exists.
	agentPIDs := strings.Fields(cancelRead(t, group+"/cgroup.procs"))
	if len(agentPIDs) != 1 {
		t.Fatalf("expected one Agent in the private group: %v", agentPIDs)
	}
	agentPID := agentPIDs[0]
	exe, err := os.Readlink("/proc/" + agentPID + "/exe")
	if err != nil || exe != poolAgent {
		t.Fatalf("unexpected Agent executable %q: %v", exe, err)
	}
	c.denied(t, "plan", fsCancelAction, map[string]any{"target": fsCheckSibling})

	var terminal []poolJobReceipt
	for trial := 1; trial <= 2; trial++ {
		// Discard the guest's clean cached metadata between runs; warm only
		// the same inexpensive, read-only identity probes used by the Agent.
		syscall.Sync()
		cancelWrite(t, "/proc/sys/vm/drop_caches", "3")
		poolCommand(t, env, 0, "/bin/lsblk", "--json", "--paths", "--output", "NAME,PKNAME,MAJ:MIN,FSTYPE,UUID,MOUNTPOINTS", fsCheckNode)
		poolCommand(t, env, 0, "/sbin/btrfs", "filesystem", "show", "--raw", fsCheckNode)
		cancelWrite(t, group+"/cgroup.procs", agentPID)
		before := fsCheckGroupReadBytes(t, group, dev)
		start := fsCancelReceipt(t, c.call(t, fsCheckAction, map[string]any{"target": fsCheckDisk, "mode": "check"}, true), fsCheckAction)
		if start.Status != "running" || start.Results[0].Evidence.Values["state"] != "running" {
			t.Fatalf("check did not remain active: %+v", start)
		}
		pid := fsCheckPID(t, group)
		cancelWrite(t, filepath.Dir(group)+"/cgroup.procs", agentPID)
		t.Cleanup(func() {
			if !t.Failed() {
				return
			}
			stat, statErr := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
			wchan, _ := os.ReadFile(fmt.Sprintf("/proc/%d/wchan", pid))
			exit, xe := os.ReadFile(fsCheckLogs + fsCheckDisk + ".exit")
			log, _ := os.ReadFile(fsCheckLogs + fsCheckDisk)
			t.Logf("worker diagnostic: stat=%q err=%v wait=%q exit=%q err=%v log=%q", stat, statErr, wchan, exit, xe, log)
		})
		t.Logf("trial=%d confirmed running checker pid=%d, identity probes restored to normal I/O", trial, pid)
		cancel := fsCancelReceipt(t, c.call(t, fsCancelAction, map[string]any{"target": fsCheckDisk}, true), fsCancelAction)
		r := cancel.Results[0]
		cv := r.Evidence.Values
		if cancel.Status != "succeeded" || r.Evidence.Ref != cancel.ID || cv["disk_id"] != fsCheckDisk ||
			cv["filesystem"] != "btrfs" || cv["fs_status"] != "Unmounted" || cv["state"] != "cancelled" ||
			cv["exit_code"] != "143" || !poolRunID.MatchString(cv["identity"]) || cv["identity"] != start.Results[0].Evidence.Values["identity"] {
			t.Fatalf("did not observe native checker cancellation: %+v", cancel)
		}
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("native worker %d still exists after its exit: %v", pid, err)
		}
		requireNoCheckOutput(t, fsCheckSibling)
		logPath := fsCheckLogs + fsCheckDisk
		raw, err := os.ReadFile(logPath)
		if err != nil || len(raw) == 0 || cancelRead(t, logPath+".exit") != "143" {
			t.Fatalf("missing interrupted stock log or exit 143: %v", err)
		}
		final := fsCancelReceipt(t, c.cli(t, "run", "lookup", start.RequestID), fsCheckAction)
		fv := final.Results[0].Evidence.Values
		digest := sha256.Sum256(raw[max(0, len(raw)-(64<<10)):])
		if final.ID != start.ID || final.RequestID != start.RequestID || final.Status != "failed" ||
			final.Results[0].Evidence.Ref != start.ID || fv["state"] != "checker_reported_error" ||
			fv["mode"] != "check" || fv["disk_id"] != fsCheckDisk || fv["identity"] != cv["identity"] || fv["exit_code"] != "143" ||
			fv["log_bytes"] != strconv.Itoa(len(raw)) || fv["log_tail_sha256"] != fmt.Sprintf("%x", digest) {
			t.Fatalf("interrupted start receipt disagrees with native exit and log: %+v", final)
		}
		after := fsCheckGroupReadBytes(t, group, dev)
		if after <= before {
			t.Fatalf("no reads of %s attributed to the limited group: before=%d after=%d", dev, before, after)
		}
		for _, got := range []poolJobReceipt{final, cancel} {
			for _, prev := range terminal {
				if prev.ID == got.ID || prev.RequestID == got.RequestID {
					t.Fatal("distinct native invocations reused a receipt ID")
				}
			}
			terminal = append(terminal, got)
		}
		t.Logf("trial=%d worker_pid=%d group_read_bytes=%d native_exit=143 log_bytes=%d log_tail_sha256=%x start=%s cancel=%s",
			trial, pid, after-before, len(raw), digest, start.ID, cancel.ID)
	}
	stop()
	c, _ = startFSCheckAgent(t, state, token, cert, key, roots, env)
	for _, want := range terminal {
		if got := fsCancelReceipt(t, c.cli(t, "run", "lookup", want.RequestID), want.Action); !reflect.DeepEqual(got, want) {
			t.Fatalf("restarted Agent changed terminal receipt %s: %+v", want.ID, got)
		}
	}
}
