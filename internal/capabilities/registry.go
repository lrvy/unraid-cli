// Package capabilities collects read-only observations, independent of authorization.
package capabilities

import (
	"context"
	"fmt"
	"maps"
	"os"
	"sync"
	"syscall"
	"time"
)

type Fact struct {
	Available bool   `json:"available"`
	Reachable bool   `json:"reachable,omitzero"` // An HTTP response, even when GraphQL rejected the request.
	Version   string `json:"version,omitempty"`
	Evidence  string `json:"evidence"`
}
type Snapshot struct {
	ProbedAt time.Time       `json:"probed_at"`
	Keys     map[string]Fact `json:"keys"`
}
type Probe func(context.Context) map[string]Fact

type Registry struct {
	probe   Probe
	ttl     time.Duration
	mu      sync.Mutex
	cached  Snapshot
	pending chan struct{}
}

func New(ttl time.Duration, probe Probe) *Registry { return &Registry{ttl: ttl, probe: probe} }

// NewNative combines filesystem evidence with the fixed GraphQL version probe.
// The backend supplies a digest of the OS boot generation, not raw host data.
func NewNative(localVersion func(context.Context) string, graphProbe func(context.Context) Fact) *Registry {
	return New(time.Minute, func(ctx context.Context) map[string]Fact {
		keys := LocalFiles()
		version := localVersion(ctx)
		keys["local"] = Fact{Available: version != "", Version: version, Evidence: "OS boot generation"}
		keys["graphql"] = graphProbe(ctx)
		return keys
	})
}

func (r *Registry) Snapshot(ctx context.Context) Snapshot { return r.get(ctx, false) }

// Refresh bypasses the TTL before a new write. Concurrent probes are coalesced.
func (r *Registry) Refresh(ctx context.Context) Snapshot { return r.get(ctx, true) }
func (r *Registry) get(ctx context.Context, fresh bool) Snapshot {
	r.mu.Lock()
	if !fresh && !r.cached.ProbedAt.IsZero() && time.Since(r.cached.ProbedAt) < r.ttl {
		s := r.cached
		s.Keys = maps.Clone(s.Keys)
		r.mu.Unlock()
		return s
	}
	done := r.pending
	if done == nil {
		done = make(chan struct{})
		r.pending = done
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			start := time.Now().UTC()
			var keys map[string]Fact
			// A probe is a read-only observation of the host; a panic there
			// must degrade the snapshot, not kill the agent or leave the
			// coalescing channel open so every later Snapshot waits 3s.
			defer func() {
				if recover() != nil {
					keys = nil
				}
				r.mu.Lock()
				if ctx.Err() != nil {
					keys = nil
				}
				r.cached = Snapshot{start, maps.Clone(keys)}
				r.pending = nil
				close(done)
				r.mu.Unlock()
			}()
			keys = r.probe(ctx)
		}()
	}
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	select {
	case <-done:
		r.mu.Lock()
		defer r.mu.Unlock()
		return Snapshot{r.cached.ProbedAt, maps.Clone(r.cached.Keys)}
	case <-ctx.Done():
		return Snapshot{ProbedAt: time.Now().UTC()}
	}
}

const (
	BootConfig = "/boot/config"
	Plugins    = "/boot/config/plugins"
	Emhttp     = "/var/local/emhttp"
	Docker     = "docker_socket"
)

var paths = map[string]string{
	"update_btrfs":       "/usr/local/emhttp/webGui/include/update.btrfs.php",
	"update_zfs":         "/usr/local/emhttp/webGui/include/update.zfs.php",
	"btrfs_scrub":        "/usr/local/emhttp/plugins/dynamix/scripts/btrfs_scrub",
	"btrfs_balance":      "/usr/local/emhttp/plugins/dynamix/scripts/btrfs_balance",
	"zfs_scrub":          "/usr/local/emhttp/plugins/dynamix/scripts/zfs_scrub",
	"notify":             "/usr/local/emhttp/webGui/scripts/notify",
	"lsblk":              "/bin/lsblk",
	"btrfs":              "/sbin/btrfs",
	"zpool":              "/usr/sbin/zpool",
	"findmnt":            "/bin/findmnt",
	"trim_schedule":      "/usr/local/emhttp/webGui/include/update.trim.php",
	"parity_schedule":    "/usr/local/emhttp/webGui/include/update.parity.php",
	"update_cron":        "/usr/local/sbin/update_cron",
	"sysdrivers_init":    "/usr/local/emhttp/plugins/dynamix/include/SysDriversInit.php",
	"cpu_powermode":      "/usr/local/emhttp/webGui/scripts/powermode",
	"mover":              "/usr/local/sbin/mover",
	"wg":                 "/usr/bin/wg",
	"iw":                 "/usr/sbin/iw",
	"wireless":           "/usr/local/emhttp/webGui/scripts/wireless",
	"wlan0":              "/sys/class/net/wlan0/wireless",
	"samba_net":          "/usr/bin/net",
	"tdbbackup":          "/usr/bin/tdbbackup",
	"create_network_ini": "/usr/local/sbin/create_network_ini",
	"show_interfaces":    "/usr/local/emhttp/webGui/scripts/show_interfaces",
	"set_proxy":          "/usr/local/emhttp/plugins/dynamix/scripts/set_proxy",
	"file_manager":       "/usr/local/emhttp/plugins/dynamix/nchan/file_manager",
	"network_rules":      "/boot/config/network-rules.cfg",
	"openssl":            "/usr/bin/openssl",
	"provision_cert":     "/usr/local/emhttp/plugins/dynamix/include/ProvisionCert.php",
	"rc_nginx":           "/etc/rc.d/rc.nginx",
	"plugin_manager":     "/usr/local/sbin/plugin",
	"ip":                 "/sbin/ip",
	"inet1":              "/etc/rc.d/rc.inet1",
	"ss":                 "/sbin/ss",
	"ftpusers":           "/usr/local/emhttp/webGui/scripts/ftpusers",
	"nfsSettings":        "/usr/local/emhttp/plugins/dynamix/scripts/nfsSettings",
	"exportfs":           "/usr/sbin/exportfs",
	"emhttp_socket":      "/var/run/emhttpd.socket",
	"php":                "/usr/bin/php",
	"ssh-keygen":         "/usr/bin/ssh-keygen",
	"flash_backup":       "/usr/local/emhttp/webGui/scripts/flash_backup",
	"smbclient":          "/usr/bin/smbclient",
	"testparm":           "/usr/bin/testparm",
	"emcmd":              "/usr/local/sbin/emcmd",
	"mdcmd":              "/usr/local/sbin/mdcmd",
	"parity_control":     "/usr/local/emhttp/webGui/scripts/parity_control",
	"qemu_img":           "/usr/bin/qemu-img",
	"wipefs":             "/sbin/wipefs",
	"virsh":              "/usr/bin/virsh",
	"smartctl":           "/usr/sbin/smartctl",
	"upsc":               "/usr/bin/upsc",
	BootConfig:           BootConfig,
	Plugins:              Plugins,
	Emhttp:               Emhttp,
	Docker:               "/var/run/docker.sock",
}

// LocalFiles checks the exact paths used by the adapters, never running a tool.
func LocalFiles() map[string]Fact {
	keys := map[string]Fact{}
	for key, path := range paths {
		f := Fact{Evidence: "missing or wrong file type"}
		st, err := os.Stat(path)
		if err == nil {
			switch key {
			case BootConfig, Plugins, Emhttp, "wlan0":
				f.Available = st.IsDir()
			case "provision_cert", "trim_schedule", "parity_schedule", "language_upload", "os_release_check":
				f.Available = st.Mode().IsRegular() && st.Mode().Perm()&0444 != 0
			case "update_btrfs", "update_zfs", "network_rules", "system_task_queue", "system_reset_timezone":
				f.Available = st.Mode().IsRegular()
			case Docker, "emhttp_socket":
				f.Available = st.Mode().Type() == os.ModeSocket
			default:
				f.Available = st.Mode().IsRegular() && st.Mode().Perm()&0111 != 0
			}
			if f.Available {
				f.Evidence = "file type verified"
				stat := st.Sys().(*syscall.Stat_t)
				f.Version = fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
				if st.Mode().IsRegular() {
					f.Version += fmt.Sprintf(":%d:%d", st.Size(), st.ModTime().UnixNano())
				}
			}
		}
		keys[key] = f
	}
	return keys
}

// Simulated is used by the agent's explicit fake adapter mode. No host I/O.
func Simulated() map[string]Fact {
	keys := map[string]Fact{
		"local":   {Available: true, Version: "fixture", Evidence: "simulated OS generation"},
		"graphql": {Evidence: "not configured in simulation"},
	}
	for k := range paths {
		keys[k] = Fact{Available: true, Version: "fixture", Evidence: "simulated"}
	}
	return keys
}
