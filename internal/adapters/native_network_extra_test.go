package adapters

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNativeNetworkExtraBindingNames(t *testing.T) {
	k := extraKernel{"br0": {"192.0.2.1"}, "extra0": {"198.51.100.1"}}
	got, ok := k.bindingNames([]string{"br0", "extra0", "198.51.100.1"})
	if !ok || !slices.Equal(got, []string{"br0", "extra0"}) {
		t.Fatal(got, ok)
	}
	for _, selectors := range [][]string{{"br0", "198.51.100.1"}, {"br0", "203.0.113.1"}} {
		if _, ok := k.bindingNames(selectors); ok {
			t.Fatalf("accepted an address without its own interface: %v", selectors)
		}
	}
}

func TestNativeNetworkExtra(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := NativeNetwork{root: root}
	put := func(path, s string) { putServiceFixture(t, n, path, s) }
	put("/proc/sys/kernel/random/boot_id", "fixture")
	put("/var/run/nginx.pid", "100")
	put("/proc/100/comm", "nginx")
	put("/proc/111/status", "Name:\tnginx\nPPid:\t1\n")
	put("/proc/112/status", "Name:\tnginx\nPPid:\t100\n")
	put("/proc/101/comm", "rpcbind")
	put("/proc/102/comm", "avahi-daemon")
	put("/proc/103/comm", "rpc.mountd")
	put("/proc/104/comm", "sshd")
	put("/proc/105/comm", "smbd")
	put(ident, "USE_NETBIOS=no\n")
	portMap := map[string]string{"eth0": "192.0.2.1", "eth1": "198.51.100.1", "extra0": "203.0.113.1"}
	bind := []string{"eth0", "eth1"}
	setupFiles := func() {
		var ips, ssh, rpc, nfs, smb []string
		for _, name := range bind {
			ip := portMap[name]
			ips = append(ips, ip)
			ssh = append(ssh, "ListenAddress "+ip+" # "+name)
			rpc = append(rpc, "-h "+ip)
			nfs = append(nfs, "-H "+ip)
			smb = append(smb, ip+"/24")
		}
		put("/var/local/emhttp/nginx.ini", "NGINX_PORT=80\nNGINX_PORTSSL=443\nNGINX_USESSL=no\nNGINX_BIND=\""+strings.Join(ips, " ")+"\"\n")
		put("/etc/default/rpc", "RPCBIND_OPTS=\""+strings.Join(rpc, " ")+"\"\n")
		put("/etc/avahi/avahi-daemon.conf", "[server]\nallow-interfaces="+strings.Join(bind, ",")+"\n")
		put("/etc/ssh/sshd_config", strings.Join(ssh, "\n"))
		put("/etc/default/nfs", "RPC_NFSD_BIND=\""+strings.Join(nfs, " ")+" -H 127.0.0.1\"\n")
		put("/etc/samba/smb-names.conf", "interfaces = "+strings.Join(smb, " ")+" 127.0.0.1\n")
	}
	setupFiles()
	peerDev := "eth0"
	var reload []string
	early := false
	var socketExtra string
	n.run = func(_ context.Context, path string, args ...string) (string, error) {
		switch path {
		case "/sbin/ip":
			if slices.Equal(args, []string{"-j", "route", "get", "192.0.2.10"}) {
				return "[{\"dev\":\"" + peerDev + "\"}]", nil
			}
			if !slices.Equal(args, []string{"-j", "address", "show", "scope", "global", "primary", "-deprecated"}) {
				t.Fatal(args)
			}
			return `[{"ifname":"eth0","addr_info":[{"scope":"global","local":"192.0.2.1"},{}]},{"ifname":"eth1","addr_info":[{"scope":"global","local":"198.51.100.1"}]},{"ifname":"extra0","addr_info":[{"scope":"global","local":"203.0.113.1"}]}]`, nil
		case "/sbin/ss":
			if !slices.Equal(args, []string{"-H", "-ltnp"}) {
				t.Fatal(args)
			}
			var out []string
			for _, dev := range bind {
				out = append(out, "LISTEN 0 32 "+portMap[dev]+":80 0.0.0.0:* users:((\"nginx\",pid=100,fd=4))")
			}
			return strings.Join(out, "\n") + socketExtra, nil
		case showInterfaces:
			return strings.Join(bind, " "), nil
		default:
			if !strings.HasPrefix(path, "/etc/rc.d/rc.") || !slices.Equal(args, []string{"update"}) {
				t.Fatalf("unexpected call %s %q", path, args)
			}
			reload = append(reload, strings.TrimPrefix(path, "/etc/rc.d/rc."))
			if path == "/etc/rc.d/rc.samba" && !early {
				bind = []string{"eth0", "extra0"}
				setupFiles()
			}
			return "", nil
		}
	}
	peer := WithNetworkPeer(t.Context(), "192.0.2.10:54321")
	ctx := WithGrant(peer, extraAction, []string{"host"})
	if _, err := n.ExtraVersion(ctx); err != nil {
		t.Fatal(err)
	}
	include, exclude := []string{"extra0"}, []string{"eth1"}
	if _, err := n.UpdateExtra(peer, include, exclude); err == nil {
		t.Fatal("wrong grant")
	}
	for _, bad := range []string{"eth0", "192.0.2.1", "unknown", "eth1;invalid"} {
		if _, err := n.UpdateExtra(ctx, include, []string{bad}); !errors.Is(err, ErrNotApplied) {
			t.Fatal("unauthorized exclusion", bad, err)
		}
	}
	peerDev = "eth1"
	if _, err := n.UpdateExtra(ctx, include, exclude); !errors.Is(err, ErrNotApplied) {
		t.Fatal("changed current client route")
	}
	peerDev = "eth0"
	if len(reload) != 0 {
		t.Fatal("precondition failure dispatched")
	}
	// A container named nginx shares the host network namespace, while the
	// real WebUI worker temporarily still holds its old listener.
	socketExtra = "\nLISTEN 0 32 198.51.100.99:80 0.0.0.0:* users:((\"nginx\",pid=111,fd=4))"
	if got, err := n.nginxListenAddrs(ctx); err != nil || len(got) != 2 {
		t.Fatal("container socket counted", got, err)
	}
	socketExtra += "\nLISTEN 0 32 198.51.100.98:80 0.0.0.0:* users:((\"nginx\",pid=112,fd=4))"
	if n.extraReadback(ctx, peerDev, extraKernel{"eth0": {"192.0.2.1"}, "eth1": {"198.51.100.1"}}, extraTarget{}, nil) {
		t.Fatal("stale WebUI worker socket accepted")
	}
	socketExtra = ""
	got, err := n.UpdateExtra(ctx, include, exclude)
	if err != nil || got.Ref == "" || !slices.Equal(reload, extraServices) {
		t.Fatal(got, err, reload)
	}
	script, err := os.ReadFile(n.path(extraRestore))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = n.UpdateExtra(ctx, include, exclude); err != nil || len(reload) != len(extraServices) {
		t.Fatal("reloaded an unchanged verified config", err)
	}
	// Exercise the saved rollback on temporary files with a benign command
	// substituting for the distribution's rc scripts.
	recovery := strings.NewReplacer("/boot/config/.network-extra-XXXXXX", filepath.Join(root, "recovery-XXXXXX"), extraConfig, n.path(extraConfig), "/etc/rc.d/rc.$svc update", ":").Replace(string(script))
	cmd := exec.Command("/bin/sh", "-s")
	cmd.Stdin = strings.NewReader(recovery)
	if err := cmd.Run(); err != nil {
		t.Fatal("recovery", err)
	}
	b, err := n.extraFile()
	if err != nil || string(b) != string(renderExtra(extraSettings{})) {
		t.Fatal("old config not recovered", err)
	}
	early = true
	bind = []string{"eth0", "eth1"}
	setupFiles()
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err = n.UpdateExtra(short, include, exclude); !errors.Is(err, ErrNotApplied) {
		t.Fatal("stale sockets accepted", err)
	}
	// The timed-out update must not leave the rejected file behind: the
	// observed configuration is written back and reloaded again.
	b, err = n.extraFile()
	if err != nil || string(b) != string(renderExtra(extraSettings{})) {
		t.Fatal("rejected update left its configuration in place", err, string(b))
	}
	put(extraConfig, "include_interfaces=\"eth1\"\nPATH=\"/other\"\n")
	if _, err = n.ExtraVersion(ctx); err == nil {
		t.Fatal("accepted native shell overrides")
	}
}
