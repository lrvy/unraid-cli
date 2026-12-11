//go:build linux && amd64 && integration

package pool_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const poolAgent = "/tests/unraid-agent"
const poolCLI = "/tests/unraid-cli"

type poolClient struct {
	base, token, binary string
	env                 []string
}

func poolCredentials(t *testing.T, dir string) (string, string, *x509.CertPool) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "pool acceptance"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage:    x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := filepath.Join(dir, "server.pem"), filepath.Join(dir, "server.key")
	pemCert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(certFile, pemCert, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0600); err != nil {
		t.Fatal(err)
	}
	pinned := x509.NewCertPool()
	if !pinned.AppendCertsFromPEM(pemCert) {
		t.Fatal("cannot trust the guest's generated certificate")
	}
	return certFile, keyFile, pinned
}

func poolCommand(t *testing.T, env []string, expected int, executable string, args ...string) ([]byte, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var failure *exec.ExitError
	code := 0
	if err != nil {
		if ctx.Err() != nil || !errors.As(err, &failure) {
			t.Fatalf("%s: %v", filepath.Base(executable), err)
		}
		code = failure.ExitCode()
	}
	if code != expected {
		t.Fatalf("%s %s exited %d, expected %d: %s", filepath.Base(executable), args[0], code, expected, stderr.String())
	}
	return stdout.Bytes(), stderr.String()
}

func (c poolClient) request(t *testing.T, code int, args ...string) ([]byte, string) {
	t.Helper()
	return poolCommand(t, c.env, code, c.binary, append([]string{"--server", c.base, "--token-file", c.token, "--json"}, args...)...)
}

func (c poolClient) cli(t *testing.T, args ...string) []byte {
	t.Helper()
	body, _ := c.request(t, 0, args...)
	return body
}

func poolArgs(t *testing.T, action string, input map[string]any) []string {
	t.Helper()
	i := strings.LastIndexByte(action, '.')
	if i <= 0 || i == len(action)-1 {
		t.Fatalf("invalid action %q", action)
	}
	b, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return []string{"call", action[:i], "--action", action[i+1:], "--input", string(b)}
}

func (c poolClient) call(t *testing.T, action string, input map[string]any, apply bool) []byte {
	t.Helper()
	args := poolArgs(t, action, input)
	if apply {
		args = append(args, "--apply")
	}
	return c.cli(t, args...)
}

func (c poolClient) denied(t *testing.T, mode, action string, input map[string]any) {
	t.Helper()
	args := poolArgs(t, action, input)
	args[0] = mode
	_, msg := c.request(t, 2, args...)
	if strings.TrimSpace(msg) != "agent returned HTTP 403" {
		t.Fatalf("expected target-scope denial for %s, got %q", action, msg)
	}
}

func TestPoolLiveTLS(t *testing.T) {
	if os.Getenv("UNRAID_CLI_POOL_E2E") != "1" {
		t.Skip("run in the disposable pool guest with tests/e2e/pool/run.py")
	}
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil || !slices.Contains(strings.Fields(string(cmdline)), "unraid_cli_pool_acceptance=1") {
		t.Fatal("missing pool acceptance guest marker")
	}
	filesystem := os.Getenv("UNRAID_CLI_POOL_FS")
	if !slices.Contains(strings.Fields(string(cmdline)), "unraid_cli_pool_filesystem="+filesystem) || !slices.Contains([]string{"btrfs", "zfs", "xfs"}, filesystem) {
		t.Fatal("pool fixture and kernel boot arguments disagree")
	}
	if filesystem == "btrfs" {
		requireBtrfsFixture(t)
	}
	runPoolSuite(t, poolAgent, poolCLI, filesystem, [2]string{"/dev/vda", "/dev/vdb"}, false)
}

func runPoolSuite(t *testing.T, agent, cli, filesystem string, devices [2]string, installed bool) {
	t.Helper()
	dir := t.TempDir()
	cert, key, pinned := poolCredentials(t, dir)
	state := filepath.Join(dir, "state")
	env := []string{"HOME=" + dir, "PATH=/sbin:/bin:/usr/sbin:/usr/bin", "LC_ALL=C"}
	poolCommand(t, env, 0, agent, "--state-dir", state, "policy", "set", "--only-write-domain", "storage")
	token := filepath.Join(dir, "operator.token")
	schedules := installed
	var balanceCancel, trim bool
	if !installed {
		cmdline, err := os.ReadFile("/proc/cmdline")
		if err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(string(cmdline))
		schedules = slices.Contains(fields, "unraid_cli_pool_schedules=1")
		balanceCancel = slices.Contains(fields, "unraid_cli_balance_cancel=1")
		trim = slices.Contains(fields, "unraid_cli_pool_trim=1")
	}
	actions := "storage.pool.maintenance.status,"
	switch filesystem {
	case "btrfs":
		if balanceCancel {
			actions += "storage.disk.btrfs.balance.start,storage.disk.btrfs.balance.cancel"
		} else {
			actions += "storage.disk.btrfs.scrub.start,storage.disk.btrfs.scrub.cancel,storage.disk.btrfs.balance.start,storage.pool.balance.convert.start"
		}
		if schedules {
			actions += ",storage.pool.btrfs.balance.schedule.update,storage.pool.btrfs.scrub.schedule.update"
		}
	case "xfs":
		if !trim {
			t.Fatal("XFS fixture requires its TRIM scenario")
		}
	case "zfs":
		actions += "storage.disk.zfs.scrub.start,storage.disk.zfs.scrub.cancel,storage.disk.zfs.upgrade"
		if schedules {
			actions += ",storage.pool.zfs.scrub.schedule.update"
		}
	default:
		t.Fatalf("unexpected guest filesystem %q", filesystem)
	}
	if installed {
		actions += ",storage.pool.maintenance.start,storage.pool.maintenance.stop"
	}
	targets := "pool:pooltest,disk:pool-e2e-a,disk:pool-e2e-b"
	if trim {
		actions, targets = "storage.trim.run", "pool:"+testPoolName
	}
	poolCommand(t, env, 0, agent, "--state-dir", state, "token", "issue", "--out", token,
		"--label", "disposable-storage-pool", "--actions", actions, "--targets", targets)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	proc := exec.Command(agent, "--state-dir", state, "--listen", addr, "--tls-cert", cert, "--tls-key", key)
	proc.Env = env
	proc.Stderr = os.Stderr
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proc.Process.Kill(); _ = proc.Wait() })
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pinned, MinVersion: tls.VersionTLS12}}
	t.Cleanup(transport.CloseIdleConnections)
	client := http.Client{Transport: transport, Timeout: 2 * time.Second}
	c := poolClient{binary: cli, base: "https://" + addr, token: token, env: append(slices.Clone(env), "SSL_CERT_FILE="+cert)}
	for deadline := time.Now().Add(15 * time.Second); ; {
		r, err := client.Get(c.base + "/api/v2/info")
		if err == nil {
			r.Body.Close()
			if r.StatusCode != http.StatusUnauthorized {
				t.Fatalf("unauthenticated readiness request returned %d", r.StatusCode)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("TLS agent readiness: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if schedules {
		t.Run("pool_schedules", func(t *testing.T) { testPoolSchedules(t, c, filesystem) })
	}
	if installed {
		testBtrfsMaintenance(t, c, devices)
		testBtrfsCancellation(t, c)
		return
	}
	if trim {
		name := "pool_trim"
		if filesystem == "xfs" {
			name = "pool_trim_xfs"
		}
		t.Run(name, func(t *testing.T) {
			prepareTrimFixture(t, c, state, filesystem)
			if filesystem == "zfs" {
				testZFSTrim(t, c)
			} else if filesystem == "xfs" {
				testXFSTrim(t, c, state)
			} else {
				testPoolFITRIM(t, c, state)
			}
		})
		return
	}
	if filesystem == "zfs" {
		testZFSMaintenance(t, c)
		t.Run("cancel_running_scrub", func(t *testing.T) { testZFSCancel(t, c) })
		return
	}
	if balanceCancel {
		t.Run("cancel_running_balance", func(t *testing.T) { testRunningBalanceCancel(t, c) })
		return
	}
	testBtrfsMaintenance(t, c, devices)
	if !t.Run("cancel_running_scrub", func(t *testing.T) {
		testBtrfsScrubCancel(t, c, scrubCase{
			disk: "pool-e2e-a", start: "storage.disk.btrfs.scrub.start", stop: "storage.disk.btrfs.scrub.cancel", priorState: "finished",
		})
	}) {
		return
	}
	poolOnly := c
	poolOnly.token = filepath.Join(dir, "pool-only.token")
	poolCommand(t, env, 0, agent, "--state-dir", state, "token", "issue", "--out", poolOnly.token,
		"--label", "disposable-pool-only", "--actions", "storage.pool.maintenance.status,storage.pool.maintenance.start,storage.pool.maintenance.stop",
		"--targets", "pool:"+testPoolName)
	t.Run("pool_only_scrub", func(t *testing.T) {
		testBtrfsScrubCancel(t, poolOnly, scrubCase{
			start: "storage.pool.maintenance.start", stop: "storage.pool.maintenance.stop", priorState: "aborted",
		})
	})
	t.Run("pool_only_balance", func(t *testing.T) { testPoolOnlyBalance(t, poolOnly) })
}
