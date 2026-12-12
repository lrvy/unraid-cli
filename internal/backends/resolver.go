// Package backends selects implementations from observed capabilities, not permissions.
package backends

import (
	"context"
	"maps"
	"strings"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/backends/graphql"
	"github.com/lrvy/unraid-cli/internal/capabilities"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

type Backend interface {
	Name() string
	Version(context.Context) string
	Supports(actionID string) bool
}

type LocalBackend struct{ adapters.Adapters }

func (LocalBackend) Name() string { return "local" }

// Use the OS boot generation as version evidence. Never publish raw adapter output.
func (b LocalBackend) Version(ctx context.Context) string {
	v, err := b.System.Version(ctx, "host")
	if err != nil || v == "" {
		return ""
	}
	return "boot:" + disk.Hash([]byte(v))
}
func (b LocalBackend) Info(ctx context.Context) (adapters.HostInfo, error) { return b.System.Info(ctx) }

func (LocalBackend) Supports(id string) bool {
	wf, _, ok := strings.CutLast(id, ".")
	if !ok {
		return false
	}
	_, ok = catalog.Find(wf, id)
	return ok
}

type ErrCapabilityUnavailable struct{ Keys []string }

func (ErrCapabilityUnavailable) Error() string { return "capability_unavailable" }

type ErrBackendChanged struct{}

func (ErrBackendChanged) Error() string { return "backend_changed" }

type ErrNativeVersionChanged struct{}

func (ErrNativeVersionChanged) Error() string { return "native_version_changed" }

type Resolver struct{ local, graph Backend }

func NewResolver(local, graph Backend) *Resolver { return &Resolver{local, graph} }

// Resolve does no I/O. In particular a rejected version probe must not turn
// into a successful local read under different credentials.
func (r *Resolver) Resolve(a catalog.Action, s capabilities.Snapshot) (Backend, error) {
	var missing []string
	for _, k := range a.Requires {
		if !s.Keys[k].Available {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return nil, ErrCapabilityUnavailable{missing}
	}
	switch a.Backend {
	case "", "local":
	case "graphql", "auto":
		f, observed := s.Keys["graphql"]
		registered := r.graph != nil && r.graph.Supports(a.ID) && (a.Effect == "read" || (a.Backend == "graphql" && graphql.IdentityAction(a.ID)))
		if registered && f.Available && graphql.SupportedVersion(f.Version) {
			return r.graph, nil
		}
		if a.Backend == "graphql" || registered && (!observed || f.Reachable && !f.Available) {
			return nil, ErrCapabilityUnavailable{[]string{"graphql"}}
		}
	default:
		return nil, ErrCapabilityUnavailable{[]string{a.Backend}}
	}
	if r.local == nil || !r.local.Supports(a.ID) {
		return nil, ErrCapabilityUnavailable{[]string{"local"}}
	}
	return r.local, nil
}

// Binding includes only facts this action depends on, never the probe time.
type Binding struct {
	Backend            string            `json:"backend,omitempty"`
	NativeVersion      string            `json:"native_version,omitempty"`
	CapabilityVersions map[string]string `json:"capability_versions,omitempty"`
}

func Bind(b Backend, a catalog.Action, s capabilities.Snapshot) (Binding, error) {
	f := s.Keys[b.Name()]
	if !f.Available || f.Version == "" {
		return Binding{}, ErrCapabilityUnavailable{[]string{b.Name()}}
	}
	binding := Binding{Backend: b.Name(), NativeVersion: f.Version}
	if len(a.Requires) > 0 {
		binding.CapabilityVersions = make(map[string]string, len(a.Requires))
		for _, k := range a.Requires {
			binding.CapabilityVersions[k] = s.Keys[k].Version
		}
	}
	return binding, nil
}
func (pin Binding) Check(current Binding) error {
	if pin.Backend != current.Backend {
		return ErrBackendChanged{}
	}
	if pin.NativeVersion != current.NativeVersion || !maps.Equal(pin.CapabilityVersions, current.CapabilityVersions) {
		return ErrNativeVersionChanged{}
	}
	return nil
}
