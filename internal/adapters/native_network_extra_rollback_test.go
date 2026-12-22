package adapters

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// P1#6 (native_network_extra.go:547): after network-extra.cfg was replaced,
// a failed service reload or a readback timeout returned with the new file
// still on disk. The update must write the observed configuration back, reload
// every service again and only then report ErrNotApplied.
func TestNativeNetworkExtraReloadFailureRestoresConfig(t *testing.T) {
	for _, failAt := range []string{"/etc/rc.d/rc.nfsd", "/etc/rc.d/rc.samba"} {
		t.Run(failAt, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			n := NativeNetwork{root: root}
			put := func(path, s string) { putServiceFixture(t, n, path, s) }
			put("/proc/sys/kernel/random/boot_id", "fixture")
			put("/var/run/nginx.pid", "100")
			put("/proc/100/comm", "nginx")
			put("/proc/101/comm", "rpcbind")
			put("/proc/102/comm", "avahi-daemon")
			put("/proc/103/comm", "rpc.mountd")
			put("/proc/104/comm", "sshd")
			put("/proc/105/comm", "smbd")
			put(ident, "USE_NETBIOS=no\n")
			put(extraConfig, "include_interfaces=\"\"\nexclude_interfaces=\"\"\n")
			portMap := map[string]string{"eth0": "192.0.2.1", "eth1": "198.51.100.1", "extra0": "203.0.113.1"}
			bind := []string{"eth0", "eth1"}
			// The rc scripts re-read their defaults from network-extra.cfg;
			// emulate that by syncing the fixtures with the file on disk.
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
			fileEquals := func(want string) {
				t.Helper()
				b, e := n.extraFile()
				if e != nil || string(b) != want {
					t.Fatalf("network-extra.cfg = %q, want %q (%v)", string(b), want, e)
				}
			}
			var reload []string
			failed := false
			n.run = func(_ context.Context, path string, args ...string) (string, error) {
				switch path {
				case "/sbin/ip":
					if slices.Equal(args, []string{"-j", "route", "get", "192.0.2.10"}) {
						return `[{"dev":"eth0"}]`, nil
					}
					return `[{"ifname":"eth0","addr_info":[{"scope":"global","local":"192.0.2.1"}]},{"ifname":"eth1","addr_info":[{"scope":"global","local":"198.51.100.1"}]},{"ifname":"extra0","addr_info":[{"scope":"global","local":"203.0.113.1"}]}]`, nil
				case "/sbin/ss":
					var out []string
					for _, dev := range bind {
						out = append(out, "LISTEN 0 32 "+portMap[dev]+":80 0.0.0.0:* users:((\"nginx\",pid=100,fd=4))")
					}
					return strings.Join(out, "\n"), nil
				case showInterfaces:
					return strings.Join(bind, " "), nil
				default:
					if path == failAt && !failed {
						failed = true
						// The service consumed the new file before refusing.
						return "", errors.New("synthetic reload failure")
					}
					if !strings.HasPrefix(path, "/etc/rc.d/rc.") || !slices.Equal(args, []string{"update"}) {
						t.Fatalf("unexpected call %s %q", path, args)
					}
					name := strings.TrimPrefix(path, "/etc/rc.d/rc.")
					reload = append(reload, name)
					// rc.nginx re-reads the saved bind list from nginx.ini,
					// which emhttp rebuilds from network-extra.cfg.
					if name == "nginx" {
						if b, _ := n.extraFile(); strings.Contains(string(b), "extra0") {
							bind = []string{"eth0", "extra0"}
						} else {
							bind = []string{"eth0", "eth1"}
						}
						setupFiles()
					}
					return "", nil
				}
			}
			ctx := WithGrant(WithNetworkPeer(t.Context(), "192.0.2.10:54321"), extraAction, []string{"host"})
			include, exclude := []string{"extra0"}, []string{"eth1"}
			want := string(renderExtra(extraSettings{include, exclude}))
			if _, err := n.UpdateExtra(ctx, include, exclude); !errors.Is(err, ErrNotApplied) {
				t.Fatalf("failed reload reported as applied: %v", err)
			}
			fileEquals("include_interfaces=\"\"\nexclude_interfaces=\"\"\n")
			// The forward pass stopped at the failing service (sampled from
			// the second call on) and the restore reloaded every service
			// again so none keeps following the rejected file.
			until := slices.Index(extraServices, strings.TrimPrefix(failAt, "/etc/rc.d/rc."))
			wantReload := append(slices.Clone(extraServices[:until]), extraServices...)
			if !slices.Equal(reload, wantReload) {
				t.Fatalf("reload sequence = %v, want %v", reload, wantReload)
			}
			// Leaving the originally observed bytes untouched: a second
			// Apply with a working reload still converges.
			failed = true
			reload = nil
			if _, err := n.UpdateExtra(ctx, include, exclude); err != nil {
				t.Fatalf("converged config rejected: %v", err)
			}
			fileEquals(want)
			if !slices.Equal(reload, extraServices) {
				t.Fatalf("reload sequence = %v", reload)
			}
		})
	}
}

// P1#6: the 10s readback deadline expired while the file was already the new
// one. Rolling back uses a context that survives the expired caller context.
func TestNativeNetworkExtraTimeoutRestoresConfig(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := NativeNetwork{root: root}
	put := func(path, s string) { putServiceFixture(t, n, path, s) }
	put("/proc/sys/kernel/random/boot_id", "fixture")
	put("/var/run/nginx.pid", "100")
	put("/proc/100/comm", "nginx")
	put("/proc/101/comm", "rpcbind")
	put("/proc/102/comm", "avahi-daemon")
	put("/proc/103/comm", "rpc.mountd")
	put("/proc/104/comm", "sshd")
	put("/proc/105/comm", "smbd")
	put(ident, "USE_NETBIOS=no\n")
	put(extraConfig, "include_interfaces=\"\"\nexclude_interfaces=\"\"\n")
	portMap := map[string]string{"eth0": "192.0.2.1", "eth1": "198.51.100.1", "extra0": "203.0.113.1"}
	bind := []string{"eth0", "eth1"}
	forced := false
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
	var reload []string
	// rc.nginx re-reads its bind list from network-extra.cfg; the other
	// scripts only log a reload. The first pass leaves an old listener
	// behind (the WebUI worker still holds it) so the readback can only time
	// out after the deadline.
	syncBind := func() {
		if forced {
			bind = []string{"eth0", "eth1"}
		} else if b, _ := n.extraFile(); strings.Contains(string(b), "extra0") {
			bind = []string{"eth0", "extra0"}
		} else {
			bind = []string{"eth0", "eth1"}
		}
		forced = false
		setupFiles()
	}
	n.run = func(_ context.Context, path string, args ...string) (string, error) {
		switch path {
		case "/sbin/ip":
			if slices.Equal(args, []string{"-j", "route", "get", "192.0.2.10"}) {
				return `[{"dev":"eth0"}]`, nil
			}
			return `[{"ifname":"eth0","addr_info":[{"scope":"global","local":"192.0.2.1"}]},{"ifname":"eth1","addr_info":[{"scope":"global","local":"198.51.100.1"}]},{"ifname":"extra0","addr_info":[{"scope":"global","local":"203.0.113.1"}]}]`, nil
		case "/sbin/ss":
			var out []string
			for _, dev := range bind {
				out = append(out, "LISTEN 0 32 "+portMap[dev]+":80 0.0.0.0:* users:((\"nginx\",pid=100,fd=4))")
			}
			return strings.Join(out, "\n"), nil
		case showInterfaces:
			return strings.Join(bind, " "), nil
		default:
			if !strings.HasPrefix(path, "/etc/rc.d/rc.") || !slices.Equal(args, []string{"update"}) {
				t.Fatalf("unexpected call %s %q", path, args)
			}
			reload = append(reload, strings.TrimPrefix(path, "/etc/rc.d/rc."))
			if path == "/etc/rc.d/rc.nginx" && len(reload) == slices.Index(extraServices, "nginx")+1 {
				forced = true
			}
			if path == "/etc/rc.d/rc.nginx" {
				syncBind()
			}
			return "", nil
		}
	}
	ctx := WithGrant(WithNetworkPeer(t.Context(), "192.0.2.10:54321"), extraAction, []string{"host"})
	include, exclude := []string{"extra0"}, []string{"eth1"}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := n.UpdateExtra(short, include, exclude); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("stale readback accepted: %v", err)
	}
	// The rejected file was replaced and reverted inside the deadline: the
	// rollback reloaded every service one more time after the caller context
	// had already expired.
	b, err := n.extraFile()
	if err != nil || string(b) != "include_interfaces=\"\"\nexclude_interfaces=\"\"\n" {
		t.Fatalf("rejected config left on disk: %q %v", string(b), err)
	}
	if len(reload) != 2*len(extraServices) {
		t.Fatalf("reload count = %d, want %d", len(reload), 2*len(extraServices))
	}
	// The production deadline is 10s; the restore deadline must outlast it.
	if extraRollbackLimit <= 10*time.Second {
		t.Fatal("rollback deadline must exceed the readback deadline")
	}
}
