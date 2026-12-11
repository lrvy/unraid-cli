//go:build linux && amd64 && integration

package pool_test

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	fsCheckAction  = "storage.disk.filesystem.check.start"
	fsCheckDisk    = "pool-e2e-a"
	fsCheckSibling = "pool-e2e-b"
	fsCheckNode    = "/dev/vda1"
	fsCheckLogs    = "/var/lib/check/check.status."
)

func requireFSCheckGuest(t *testing.T) {
	t.Helper()
	requireOfflineCheckGuest(t, "fscheck")
}

func requireOfflineCheckGuest(t *testing.T, selector string) {
	t.Helper()
	if os.Getenv("UNRAID_CLI_POOL_E2E") != "1" || os.Getenv("UNRAID_CLI_POOL_FS") != selector {
		t.Skip("requires the disposable fscheck guest")
	}
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(cmdline))
	if !slices.Contains(fields, "unraid_cli_pool_acceptance=1") || !slices.Contains(fields, "unraid_cli_pool_filesystem="+selector) {
		t.Fatal("missing fscheck guest boot markers")
	}
	for node, want := range map[string]string{"vda": fsCheckDisk, "vdb": fsCheckSibling} {
		got, err := os.ReadFile("/sys/class/block/" + node + "/serial")
		if err != nil || strings.TrimSpace(string(got)) != want {
			t.Fatalf("%s serial %q, expected %q: %v", node, got, want, err)
		}
	}
}

func requireNoCheckOutput(t *testing.T, disk string) {
	t.Helper()
	for _, suffix := range []string{"", ".exit"} {
		path := fsCheckLogs + disk + suffix
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s must be absent: %v", path, err)
		}
	}
}

// Each launch gets its own process and listener, with the same private state
// directory and credentials so a later launch can retrieve the saved receipt.
func startFSCheckAgent(t *testing.T, state, token, cert, key string, roots *x509.CertPool, env []string) (poolClient, func()) {
	t.Helper()
	return startFSCheckAgentInGroup(t, state, token, cert, key, roots, env, "")
}

func startFSCheckAgentInGroup(t *testing.T, state, token, cert, key string, roots *x509.CertPool, env []string, group string) (poolClient, func()) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(poolAgent, "--adapters", "native", "--listen", addr, "--state-dir", state, "--tls-cert", cert, "--tls-key", key)
	cmd.Env, cmd.Stderr = env, os.Stderr
	if group != "" {
		fd, err := os.Open(group)
		if err != nil {
			t.Fatal(err)
		}
		defer fd.Close()
		cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(fd.Fd())}
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		if err := cmd.Process.Kill(); err != nil {
			t.Errorf("stop fscheck agent: %v", err)
		}
		_ = cmd.Wait()
	})
	t.Cleanup(stop)
	c := poolClient{base: "https://" + addr, binary: poolCLI, token: token, env: append(slices.Clone(env), "SSL_CERT_FILE="+cert)}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	defer tr.CloseIdleConnections()
	probe := http.Client{Transport: tr, Timeout: 2 * time.Second}
	for deadline := time.Now().Add(15 * time.Second); ; {
		r, err := probe.Get(c.base + "/api/v2/info")
		if err == nil {
			r.Body.Close()
			if r.StatusCode != http.StatusUnauthorized {
				t.Fatalf("agent readiness returned HTTP %d", r.StatusCode)
			}
			return c, stop
		}
		if time.Now().After(deadline) {
			t.Fatalf("fscheck agent TLS readiness: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestFSCheckLiveTLS(t *testing.T) {
	requireFSCheckGuest(t)
	testOfflineFSCheck(t, "btrfs")
}

func TestXFSCheckLiveTLS(t *testing.T) {
	requireOfflineCheckGuest(t, "xfs-fscheck")
	testOfflineFSCheck(t, "xfs")
}

func testOfflineFSCheck(t *testing.T, fs string) {
	t.Helper()
	dir := t.TempDir()
	state, token := filepath.Join(dir, "state"), filepath.Join(dir, "operator.token")
	env := []string{"HOME=" + dir, "PATH=/usr/local/sbin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	targets := []string{"disk:" + fsCheckDisk}
	fsidBytes, _ := poolCommand(t, env, 0, "/sbin/blkid", "-p", "-s", "UUID", "-o", "value", fsCheckNode)
	fsid := strings.TrimSpace(string(fsidBytes))
	if m := poolUUID.FindStringSubmatch("uuid: " + fsid); len(m) != 2 || m[1] != fsid {
		t.Fatalf("unexpected UUID on %s: %q", fsCheckNode, fsid)
	}
	poolCommand(t, env, 0, poolAgent, "--state-dir", state, "policy", "set", "--only-write-domain", "storage")
	poolCommand(t, env, 0, poolAgent, "--state-dir", state, "token", "issue", "--label", "disposable-fscheck",
		"--actions", fsCheckAction, "--targets", targets[0], "--out", token)
	cert, key, roots := poolCredentials(t, dir)
	c, stop := startFSCheckAgent(t, state, token, cert, key, roots, env)

	input := map[string]any{"target": fsCheckDisk, "mode": "check"}
	sibling := map[string]any{"target": fsCheckSibling, "mode": "check"}
	c.denied(t, "plan", fsCheckAction, sibling)
	args := poolArgs(t, fsCheckAction, input)
	planArgs := slices.Clone(args)
	planArgs[0] = "plan"
	var plan struct {
		ID, Action, Backend string
		Targets             []string
		Versions            map[string]string
	}
	if err := json.Unmarshal(c.cli(t, planArgs...), &plan); err != nil {
		t.Fatal(err)
	}
	version, native := strings.CutPrefix(plan.Versions[targets[0]], "native:")
	if !poolRequestID.MatchString(plan.ID) || plan.Action != fsCheckAction || plan.Backend != "local" ||
		!slices.Equal(plan.Targets, targets) || len(plan.Versions) != 1 || !native || !poolRunID.MatchString(version) {
		t.Fatalf("preflight did not bind the selected native disk: %+v", plan)
	}
	// A valid plan for A must not authorize a direct apply for B either.
	siblingArgs := append(poolArgs(t, fsCheckAction, sibling), "--apply", "--plan", plan.ID)
	_, denied := c.request(t, 2, siblingArgs...)
	lines := strings.Split(strings.TrimSpace(denied), "\n")
	if len(lines) != 2 || !poolRequestID.MatchString(lines[0]) || lines[1] != "agent returned HTTP 403" {
		t.Fatalf("expected HTTP 403 on sibling apply, got %q", denied)
	}
	requireNoCheckOutput(t, fsCheckDisk)
	requireNoCheckOutput(t, fsCheckSibling)
	t.Logf("sibling %s denied at plan and apply with HTTP 403; neither disk has a checker log", fsCheckSibling)

	receipt := func(body []byte) poolJobReceipt {
		t.Helper()
		var r poolJobReceipt
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatal(err)
		}
		r.verify(t, fsCheckAction, targets)
		return r
	}
	body, stderr := c.request(t, 0, append(slices.Clone(args), "--apply", "--plan", plan.ID)...)
	start := receipt(body)
	if strings.TrimSpace(stderr) != start.RequestID {
		t.Fatalf("CLI did not print the submitted request ID: %q", stderr)
	}
	final := start
	for deadline := time.Now().Add(90 * time.Second); final.Status != "succeeded"; {
		if (final.Status != "unknown" && final.Status != "running") || time.Now().After(deadline) {
			t.Fatalf("filesystem check did not confirm completion: %+v", final)
		}
		time.Sleep(200 * time.Millisecond)
		final = receipt(c.cli(t, "run", "lookup", start.RequestID))
		if final.ID != start.ID || final.RequestID != start.RequestID {
			t.Fatal("filesystem check lookup returned a different invocation")
		}
	}

	logPath := fsCheckLogs + fsCheckDisk
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	exit, err := os.ReadFile(logPath + ".exit")
	if err != nil || string(exit) != "0\n" {
		t.Fatalf("native checker exit %q: %v", exit, err)
	}
	status, _ := poolCommand(t, env, 0, "/usr/local/emhttp/webGui/scripts/"+fs+"_check", "status", fsCheckNode, fsCheckDisk)
	if !bytes.Equal(status, log) {
		t.Fatal("native checker status did not return the completed log")
	}
	logLines := strings.Split(string(log), "\n")
	if fs == "xfs" {
		// These lines are emitted by xfs_repair itself only in no-modify mode.
		for _, line := range []string{
			"Phase 1 - find and verify superblock...",
			"Phase 7 - verify link counts...",
			"No modify flag set, skipping filesystem flush and exiting.",
		} {
			if !slices.Contains(logLines, line) {
				t.Fatalf("XFS checker lacks %q on %s: %s", line, fsCheckNode, log)
			}
		}
		t.Log("native xfs_repair: Phase 7 - verify link counts...; No modify flag set, skipping filesystem flush and exiting.")
	} else if !slices.Contains(logLines, "Checking filesystem on "+fsCheckNode) ||
		!slices.Contains(logLines, "UUID: "+fsid) || !bytes.Contains(log, []byte("bytes used, no error found")) {
		t.Fatalf("native checker output did not confirm a successful check of %s (%s): %s", fsCheckNode, fsid, log)
	}
	row := final.Results[0]
	values := row.Evidence.Values
	tailSum := sha256.Sum256(log[max(0, len(log)-(64<<10)):])
	if row.Evidence.Ref != start.ID || values["disk_id"] != fsCheckDisk || values["filesystem"] != fs ||
		values["mode"] != "check" || values["fs_status"] != "Unmounted" || values["state"] != "finished" ||
		values["exit_code"] != strings.TrimSpace(string(exit)) || !poolRunID.MatchString(values["identity"]) ||
		values["log_bytes"] != strconv.Itoa(len(log)) || values["log_tail_sha256"] != fmt.Sprintf("%x", tailSum) {
		t.Fatalf("receipt did not match the native checker: %+v", row)
	}

	// Pin the original inode while retrying. A second native start removes
	// the old log and creates a new one, even when both checks print the same text.
	fd, err := os.Open(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	before, err := fd.Stat()
	if err != nil {
		t.Fatal(err)
	}
	stop()
	c, _ = startFSCheckAgent(t, state, token, cert, key, roots, env)
	for _, id := range []string{start.ID, start.RequestID} {
		if got := receipt(c.cli(t, "run", "lookup", id)); !reflect.DeepEqual(got, final) {
			t.Fatalf("restart changed the receipt for %s: %+v", id, got)
		}
	}
	body, stderr = c.request(t, 0, append(args, "--apply", "--request-id", start.RequestID)...)
	if strings.TrimSpace(stderr) != start.RequestID || !reflect.DeepEqual(receipt(body), final) {
		t.Fatal("retry did not return the original terminal receipt")
	}
	if after, err := os.Lstat(logPath); err != nil || !os.SameFile(before, after) {
		t.Fatalf("lookup or retry replaced the original checker log: %v", err)
	}
	requireNoCheckOutput(t, fsCheckSibling)
	t.Logf("read-only %s check on %s (%s), native exit 0, log %d bytes, SHA-256 tail %x, durable run %s request %s", fs, fsCheckNode, fsid, len(log), tailSum, final.ID, final.RequestID)
}
