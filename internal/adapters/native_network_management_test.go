package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const mgmtFixtureRun = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const mgmtOwner = "fixture-owner"

type managementFixture struct {
	t       *testing.T
	n       NativeNetwork
	config  map[string]string
	calls   []map[string]string
	watchID string
}

func (f *managementFixture) writeState() {
	var cfg strings.Builder
	for _, k := range mgmtKeys {
		cfg.WriteString(k + "=\"" + f.config[k] + "\"\n")
	}
	ruleFile(f.t, f.n, ident, cfg.String())
	ruleFile(f.t, f.n, "/var/local/emhttp/var.ini", cfg.String())
	ruleFile(f.t, f.n, "/var/local/emhttp/nginx.ini", "NGINX_USESSL=\""+f.config["USE_SSL"]+"\"\nNGINX_PORT=\""+f.config["PORT"]+"\"\nNGINX_PORTSSL=\""+f.config["PORTSSL"]+"\"\nNGINX_DEFAULTURL=\"http://example.test\"\n")
	ruleFile(f.t, f.n, "/etc/services", "telnet "+f.config["PORTTELNET"]+"/tcp\n")
	comment := "#"
	if f.config["USE_TELNET"] == "yes" {
		comment = ""
	}
	ruleFile(f.t, f.n, "/etc/inetd.conf", comment+"telnet stream tcp nowait root /usr/sbin/tcpd in.telnetd\n")
}
func managementFixtureAt(t *testing.T) *managementFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := managementFixtureForRoot(t, root, maps.Clone(mgmtDefaults))
	f.writeState()
	ruleFile(t, f.n, "/proc/sys/kernel/random/boot_id", ruleBoot)
	return f
}
func managementFixtureForRoot(t *testing.T, root string, config map[string]string) *managementFixture {
	t.Helper()
	f := &managementFixture{t: t, n: NativeNetwork{root: root}, config: config}
	f.n.launchManagement = func(_ context.Context, id string) error { f.watchID = id; return nil }
	f.n.run = func(_ context.Context, path string, args ...string) (string, error) {
		if path == "/sbin/ss" && slices.Equal(args, []string{"-H", "-ltnp"}) {
			sock := func(port, owner string) string {
				return "LISTEN 0 128 192.0.2.1:" + port + ` 0.0.0.0:* users:(("` + owner + `",pid=310,fd=6))` + "\n"
			}
			out := sock(f.config["PORT"], "nginx") + sock(f.config["PORTSSL"], "nginx")
			if f.config["USE_TELNET"] == "yes" {
				out += sock(f.config["PORTTELNET"], "inetd")
			}
			return out + sock("9443", "unraid-agent"), nil
		}
		if path != emcmd || len(args) != 1 {
			t.Fatalf("unexpected tool %s %v", path, args)
		}
		if f.watchID != mgmtFixtureRun {
			t.Fatal("native mutation before watchdog setup")
		}
		form, err := url.ParseQuery(args[0])
		if err != nil {
			t.Fatal(err)
		}
		m := make(map[string]string)
		for k, v := range form {
			if _, ok := mgmtDefaults[k]; ok {
				m[k] = v[0]
				continue
			}
			expect := map[string]string{"changePorts": "Apply", "server_addr": "127.0.0.1", "server_name": "localhost"}
			if v[0] != expect[k] {
				t.Fatalf("unexpected form field: %s", k)
			}
		}
		f.calls = append(f.calls, m)
		maps.Copy(f.config, m)
		f.writeState()
		return "", nil
	}
	return f
}
func (f *managementFixture) stage(t *testing.T) ManagementStage {
	t.Helper()
	ctx := WithGrant(t.Context(), managementAction, []string{"host"})
	want := map[string]string{"PORT": "8080", "USE_TELNET": "yes", "PORTTELNET": "2323"}
	s, err := f.n.StageManagement(ctx, mgmtOwner, mgmtFixtureRun, want, "http://lab.test:38080")
	if err != nil || s.ID != mgmtFixtureRun || len(f.calls) != 1 || !maps.Equal(f.calls[0], want) {
		t.Fatalf("stage=%+v calls=%v err=%v", s, f.calls, err)
	}
	return s
}
func TestNativeNetworkManagementStageAndConfirm(t *testing.T) {
	f := managementFixtureAt(t)
	st := f.stage(t)
	u, err := url.Parse(st.URL)
	if err != nil || u.Host != "lab.test:38080" || u.Path != "/plugins/unraid-cli/management-confirm/"+mgmtFixtureRun+".php" {
		t.Fatal("incorrect probe URL")
	}
	s, _, err := f.n.ManagementStageStatus(t.Context(), mgmtOwner, st.ID)
	if err != nil || s != "pending" {
		t.Fatal("succeeded before proof")
	}
	b, err := os.ReadFile(f.n.path(managementProofFile))
	if err != nil {
		t.Fatal(err)
	}
	var proof struct{ ID, Proof, Host, Port, Scheme string }
	if err = json.Unmarshal(b, &proof); err != nil || proof.Host != "lab.test:38080" || proof.Port != "8080" || proof.Scheme != "http" || len(proof.Proof) != 64 {
		t.Fatal("incorrect WebUI proof binding")
	}
	page, err := os.ReadFile(f.n.proofPage(st.ID))
	if err != nil || string(page) != managementPage || strings.Contains(string(page), proof.Proof) {
		t.Fatal("invalid challenge page")
	}
	ctx := WithGrant(t.Context(), managementConfirm, []string{"host"})
	for _, c := range []struct {
		ctx              context.Context
		owner, id, proof string
	}{
		{t.Context(), mgmtOwner, st.ID, proof.Proof}, {ctx, "other", st.ID, proof.Proof}, {ctx, mgmtOwner, st.ID, strings.Repeat("0", 64)},
	} {
		if _, err := f.n.ConfirmManagement(c.ctx, c.owner, c.id, c.proof); err == nil {
			t.Fatal("invalid confirmation succeeded")
		}
	}
	ref, err := f.n.ConfirmManagement(ctx, mgmtOwner, st.ID, proof.Proof)
	if err != nil || ref.Ref == "" {
		t.Fatalf("confirm err=%v", err)
	}
	s, read, err := f.n.ManagementStageStatus(t.Context(), mgmtOwner, st.ID)
	if err != nil || s != "confirmed" || read.Ref != ref.Ref {
		t.Fatal("confirmation receipt unavailable")
	}
	for _, path := range []string{f.n.proofPage(st.ID), f.n.path(managementProofFile), f.n.mgmtPath("active")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("retained confirmation state %s", filepath.Base(path))
		}
	}
	if _, err := f.n.ConfirmManagement(ctx, mgmtOwner, st.ID, proof.Proof); err == nil {
		t.Fatal("one-shot proof reused")
	}
}
func TestNativeNetworkManagementDetachedWatchAndReboot(t *testing.T) {
	for _, testBoot := range []bool{false, true} {
		f := managementFixtureAt(t)
		stage := f.stage(t)
		// Replace the web agent with a fresh process view that only shares
		// native disk and kernel observations. The saved recovery file survives.
		restarted := f.n
		j, err := restarted.journal(stage.ID)
		if err != nil {
			t.Fatal(err)
		}
		if testBoot {
			ruleFile(t, restarted, "/proc/sys/kernel/random/boot_id", "different-boot")
			err = restarted.RecoverManagementBoot(t.Context())
		} else {
			j.ExpiresAt = time.Now().Add(-time.Minute)
			if e := restarted.saveJournal(j); e != nil {
				t.Fatal(e)
			}
			if e := os.Remove(restarted.path("/var/local/emhttp/nginx.ini")); e != nil {
				t.Fatal(e)
			}
			err = restarted.WatchManagement(t.Context(), stage.ID)
		}
		if err != nil || len(f.calls) != 2 || !maps.Equal(f.config, mgmtDefaults) {
			t.Fatalf("rollback %v: config=%v calls=%d err=%v", testBoot, f.config, len(f.calls), err)
		}
		status, ref, err := restarted.ManagementStageStatus(t.Context(), mgmtOwner, stage.ID)
		if err != nil || status != "rolled_back" || ref.Ref == "" {
			t.Fatal("rollback lacks evidence")
		}
	}
}
func TestNativeNetworkManagementPreflightAndRollbackConflicts(t *testing.T) {
	f := managementFixtureAt(t)
	ctx := WithGrant(t.Context(), managementAction, []string{"host"})
	for _, tc := range []struct {
		update map[string]string
		origin string
	}{
		{map[string]string{"PORT": "9443"}, "http://lab.test"},
		{map[string]string{"PORT": "22"}, "http://lab.test"},
		{map[string]string{"USE_SSL": "auto"}, "https://lab.test"},
		{map[string]string{"USE_UPNP": "yes"}, "http://lab.test"},
		{map[string]string{"PORT": "8080"}, "http://user@lab.test"},
		{map[string]string{"USE_SSL": "yes"}, "http://lab.test"},
	} {
		if _, err := f.n.StageManagement(ctx, mgmtOwner, mgmtFixtureRun, tc.update, tc.origin); err == nil {
			t.Fatal("invalid management update accepted")
		}
	}
	if len(f.calls) != 0 {
		t.Fatal("invalid preflight dispatched")
	}
	s := f.stage(t)
	j, err := f.n.journal(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	j.ExpiresAt = time.Now().Add(-time.Second)
	if err = f.n.saveJournal(j); err != nil {
		t.Fatal(err)
	}
	f.config["PORT"] = "1234"
	f.writeState()
	if err = f.n.WatchManagement(t.Context(), s.ID); err == nil || len(f.calls) != 1 || f.config["PORT"] != "1234" {
		t.Fatal("overwrote administrator change")
	}
}

// The HTTP-agent fixture exits while its watchdog is in a separate session.
// A third process (the test runner) only observes the shared durable state.
func TestNativeNetworkManagementWatchSurvivesProcessExit(t *testing.T) {
	if mode := os.Getenv("UNRAID_TEST_MGMT_HELPER"); mode != "" {
		root := os.Getenv("UNRAID_TEST_MGMT_ROOT")
		marker, e := regular(filepath.Join(root, ".management-test-fixture"))
		if e != nil || string(marker) != "synthetic" || !strings.HasPrefix(filepath.Base(filepath.Dir(root)), "TestNativeNetworkManagementWatchSurvivesProcessExit") {
			t.Fatal("invalid fixture root")
		}
		if mode == "agent" {
			f := managementFixtureForRoot(t, root, maps.Clone(mgmtDefaults))
			f.writeState()
			ruleFile(t, f.n, "/proc/sys/kernel/random/boot_id", ruleBoot)
			st := f.stage(t)
			j, err := f.n.journal(st.ID)
			if err != nil {
				t.Fatal(err)
			}
			j.ExpiresAt = time.Now().Add(2 * time.Second)
			if err := f.n.saveJournal(j); err != nil {
				t.Fatal(err)
			}
			c := exec.Command(os.Args[0], "-test.run=^TestNativeNetworkManagementWatchSurvivesProcessExit$")
			c.Env = []string{"UNRAID_TEST_MGMT_HELPER=watch", "UNRAID_TEST_MGMT_ROOT=" + root, "GORACE=atexit_sleep_ms=0"}
			c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err = c.Start(); err != nil {
				t.Fatal(err)
			}
			if err = c.Process.Release(); err != nil {
				t.Fatal(err)
			}
			// The test binary exits. The watchdog retains no pipe to the parent.
			return
		}
		if mode != "watch" {
			t.Fatal("invalid fixture mode")
		}
		data, err := os.ReadFile(filepath.Join(root, ident))
		if err != nil {
			t.Fatal(err)
		}
		config, err := managementFields(parseINI(string(data))[""], true)
		if err != nil {
			t.Fatal(err)
		}
		f := managementFixtureForRoot(t, root, config)
		f.watchID = mgmtFixtureRun
		if err = f.n.WatchManagement(t.Context(), mgmtFixtureRun); err != nil {
			t.Fatal(err)
		}
		return
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".management-test-fixture"), []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	agent := exec.Command(os.Args[0], "-test.run=^TestNativeNetworkManagementWatchSurvivesProcessExit$")
	agent.Env = []string{"UNRAID_TEST_MGMT_HELPER=agent", "UNRAID_TEST_MGMT_ROOT=" + root, "GORACE=atexit_sleep_ms=0"}
	if out, err := agent.CombinedOutput(); err != nil {
		t.Fatalf("synthetic agent: %v %s", err, out)
	}
	n := NativeNetwork{root: root}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		state, ref, err := n.ManagementStageStatus(t.Context(), mgmtOwner, mgmtFixtureRun)
		if err == nil && state == "rolled_back" && ref.Ref != "" {
			b, e := regular(n.path(ident))
			if e != nil {
				t.Fatal(e)
			}
			got, e := managementFields(parseINI(string(b))[""], true)
			if e != nil || !maps.Equal(got, mgmtDefaults) {
				t.Fatal("separate watchdog did not restore original settings")
			}
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatal("no rollback receipt after the synthetic HTTP agent exited")
}
