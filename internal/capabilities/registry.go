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
			keys := r.probe(ctx)
			r.mu.Lock()
			defer r.mu.Unlock()
			if ctx.Err() != nil {
				keys = nil
			}
			r.cached = Snapshot{start, maps.Clone(keys)}
			r.pending = nil
			close(done)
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
	Plugins = "/boot/config/plugins"
	Emhttp  = "/var/local/emhttp"
	Docker  = "docker_socket"
)

var paths = map[string]string{"mdcmd": "/usr/local/sbin/mdcmd", "virsh": "/usr/bin/virsh", "smartctl": "/usr/sbin/smartctl", "upsc": "/usr/bin/upsc", Plugins: Plugins, Emhttp: Emhttp, Docker: "/var/run/docker.sock"}

// LocalFiles checks the exact paths used by the adapters, never running a tool.
func LocalFiles() map[string]Fact {
	keys := map[string]Fact{}
	for key, path := range paths {
		f := Fact{Evidence: "missing or wrong file type"}
		st, err := os.Stat(path)
		if err == nil {
			switch key {
			case Plugins, Emhttp:
				f.Available = st.IsDir()
			case Docker:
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
