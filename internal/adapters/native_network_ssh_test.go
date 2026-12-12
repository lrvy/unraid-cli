package adapters

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type sshFixture struct {
	n                NativeNetwork
	t                *testing.T
	config           sshConfig
	listeners        string
	commands, probes []string
	after            func(string) error
}

func newSSHFixture(t *testing.T) *sshFixture {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &sshFixture{t: t, n: NativeNetwork{root: root}}
	if err := os.MkdirAll(f.n.path("/boot/config/plugins/unraid-cli"), 0700); err != nil {
		t.Fatal(err)
	}
	ruleFile(t, f.n, "/proc/sys/kernel/random/boot_id", ruleBoot)
	f.set(sshConfig{true, 22})
	f.n.run = func(_ context.Context, path string, args ...string) (string, error) {
		switch {
		case path == "/sbin/ss" && slices.Equal(args, []string{"-H", "-ltnp"}):
			return f.listeners, nil
		case path == emcmd && len(args) == 1:
			f.commands = append(f.commands, args[0])
			if f.after != nil {
				return "", f.after(args[0])
			}
		default:
			t.Fatalf("unexpected call %s %v", path, args)
		}
		return "", nil
	}
	f.n.dialSSH = func(_ context.Context, network, address string) (net.Conn, error) {
		f.probes = append(f.probes, address)
		if network != "tcp" {
			t.Fatalf("network=%q", network)
		}
		client, server := net.Pipe()
		go func() { defer server.Close(); io.WriteString(server, "SSH-2.0-OpenSSH_synthetic\r\n") }()
		return client, nil
	}
	return f
}
func (f *sshFixture) set(cfg sshConfig) {
	f.config = cfg
	mode := "no"
	if cfg.enabled {
		mode = "yes"
	}
	fields := "USE_SSH=\"" + mode + "\"\nPORTSSH=\"" + strconv.Itoa(cfg.port) + "\"\n"
	ruleFile(f.t, f.n, ident, fields)
	ruleFile(f.t, f.n, "/var/local/emhttp/var.ini", fields)
	f.listeners = ""
	if cfg.enabled {
		f.listeners = "LISTEN 0 128 192.0.2.3:" + strconv.Itoa(cfg.port) + ` 0.0.0.0:* users:(("sshd",pid=777,fd=6))`
	}
}

func TestNativeNetworkSSHLocalRecoveryAndBanner(t *testing.T) {
	f := newSSHFixture(t)
	ctx := WithGrant(t.Context(), sshAction, []string{"host"})
	for _, want := range []sshConfig{{true, 2222}, {false, 2222}, {true, 2223}} {
		before := f.config
		oldVersion, err := f.n.SSHVersion(ctx)
		if err != nil {
			t.Fatal(err)
		}
		f.after = func(arg string) error {
			expected := "PORTSSH=" + strconv.Itoa(want.port) + "&USE_SSH=no&changePorts=Apply&server_addr=127.0.0.1&server_name=localhost"
			if want.enabled {
				expected = strings.Replace(expected, "USE_SSH=no", "USE_SSH=yes", 1)
			}
			if arg != expected {
				t.Fatalf("unexpected form %q", arg)
			}
			data, err := os.ReadFile(f.n.path(sshRecovery))
			if err != nil || string(data) != "#!/bin/sh\nexec /usr/local/sbin/emcmd '"+before.form()+"'\n" {
				t.Fatalf("unverified local restoration before mutation: %v", err)
			}
			f.set(want)
			return nil
		}
		f.probes = nil
		ref, err := f.n.UpdateSSH(ctx, want.enabled, want.port)
		if err != nil || ref.Ref == "" || ref.Ref == oldVersion {
			t.Fatalf("change %+v result=%+v err=%v", want, ref, err)
		}
		if want.enabled && !slices.Equal(f.probes, []string{"192.0.2.3:" + strconv.Itoa(want.port)}) {
			t.Fatalf("unexpected probes %v", f.probes)
		}
		if !want.enabled && len(f.probes) != 0 {
			t.Fatalf("probed disabled service")
		}
	}
}

func TestNativeNetworkSSHFailedChangeRestoresOnDisconnect(t *testing.T) {
	f := newSSHFixture(t)
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := WithGrant(base, sshAction, []string{"host"})
	old := f.config
	want := sshConfig{true, 2222}
	f.after = func(arg string) error {
		if arg == want.form() {
			f.set(want)
			cancel()
			return errors.New("manager lost reply")
		}
		if arg != old.form() {
			t.Fatalf("unexpected command %s", arg)
		}
		f.set(old)
		return nil
	}
	ref, err := f.n.UpdateSSH(ctx, true, 2222)
	if err == nil || errors.Is(err, ErrNotApplied) || ref.Ref != "" || !slices.Equal(f.commands, []string{want.form(), old.form()}) {
		t.Fatalf("ref=%+v err=%v commands=%v", ref, err, f.commands)
	}
	if f.config != old || !slices.Equal(f.probes, []string{"192.0.2.3:22"}) {
		t.Fatalf("unverified restore, state=%+v probes=%v", f.config, f.probes)
	}
}

func TestNativeNetworkSSHFailureDoesNotOverwriteOtherChanges(t *testing.T) {
	f := newSSHFixture(t)
	f.after = func(string) error {
		f.set(sshConfig{true, 2121})
		return errors.New("native manager failed")
	}
	ctx := WithGrant(t.Context(), sshAction, []string{"host"})
	if _, err := f.n.UpdateSSH(ctx, true, 2222); err == nil || len(f.commands) != 1 || f.config.port != 2121 {
		t.Fatalf("err=%v commands=%v", err, f.commands)
	}
}

func TestNativeNetworkSSHRejectBeforeChange(t *testing.T) {
	f := newSSHFixture(t)
	if _, err := f.n.UpdateSSH(t.Context(), false, 22); err == nil {
		t.Fatal("missing grant accepted")
	}
	ctx := WithGrant(t.Context(), sshAction, []string{"host"})
	if _, err := f.n.UpdateSSH(ctx, true, 65536); !errors.Is(err, ErrNotApplied) {
		t.Fatal(err)
	}
	f.listeners += "\n" + `LISTEN 0 128 0.0.0.0:9443 0.0.0.0:* users:(("unraid-agent",pid=11,fd=21))`
	if _, err := f.n.UpdateSSH(ctx, true, 9443); !errors.Is(err, ErrNotApplied) {
		t.Fatal("port conflict")
	}
	ruleFile(t, f.n, "/var/local/emhttp/var.ini", "USE_SSH=\"no\"\nPORTSSH=\"22\"\n")
	if _, err := f.n.UpdateSSH(ctx, false, 22); !errors.Is(err, ErrNotApplied) {
		t.Fatal("inconsistent WebUI state")
	}
	if len(f.commands) != 0 {
		t.Fatalf("unexpected mutation %v", f.commands)
	}
	if _, err := os.Stat(f.n.path(sshRecovery)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected recovery script %v", err)
	}
}

func TestNativeNetworkSSHRejectWrongBanner(t *testing.T) {
	f := newSSHFixture(t)
	f.n.dialSSH = func(context.Context, string, string) (net.Conn, error) {
		c, s := net.Pipe()
		go func() { defer s.Close(); io.WriteString(s, "HTTP/1.1 200 OK\r\n") }()
		return c, nil
	}
	if err := f.n.sshBanner(t.Context(), "127.0.0.1:22"); err == nil {
		t.Fatal("unrelated listener banner accepted")
	}
}

func TestNativeNetworkSSHFailedBannerRestores(t *testing.T) {
	f := newSSHFixture(t)
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := WithGrant(base, sshAction, []string{"host"})
	old := f.config
	want := sshConfig{true, 2222}
	f.after = func(arg string) error {
		switch arg {
		case old.form():
			f.set(old)
		case want.form():
			f.set(want)
		default:
			t.Fatalf("unexpected command %s", arg)
		}
		return nil
	}
	good := f.n.dialSSH
	f.n.dialSSH = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == "192.0.2.3:22" {
			return good(ctx, network, addr)
		}
		if addr != "192.0.2.3:2222" {
			t.Fatalf("unexpected probe %s", addr)
		}
		c, s := net.Pipe()
		go func() { defer s.Close(); io.WriteString(s, "unverified\n"); cancel() }()
		return c, nil
	}
	if ref, err := f.n.UpdateSSH(ctx, true, 2222); ref.Ref != "" || err == nil {
		t.Fatal("unverified SSH change accepted")
	}
	if !slices.Equal(f.commands, []string{want.form(), old.form()}) || f.config != old {
		t.Fatalf("previous service not restored: %v", f.commands)
	}
}

func TestNativeNetworkSSHReadbackRejectsMixedOwners(t *testing.T) {
	f := newSSHFixture(t)
	f.listeners += "\n" + `LISTEN 0 128 198.51.100.2:22 0.0.0.0:* users:(("unrelated",pid=11,fd=3))`
	if _, err := f.n.SSHVersion(t.Context()); err == nil {
		t.Fatal("mixed ownership on configured port accepted")
	}
	f.set(sshConfig{false, 22})
	f.listeners = `LISTEN 0 128 0.0.0.0:22 0.0.0.0:*`
	if _, err := f.n.SSHVersion(t.Context()); err == nil {
		t.Fatal("unidentified listener on disabled port accepted")
	}
}
