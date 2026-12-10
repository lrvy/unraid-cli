package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/backends"
	"github.com/lrvy/unraid-cli/internal/backends/graphql"
	"github.com/lrvy/unraid-cli/internal/capabilities"
	"github.com/lrvy/unraid-cli/internal/catalog"
)

func NewWithAdapters(dir, version string, a adapters.Adapters) (*Server, error) {
	local := backends.LocalBackend{Adapters: a}
	if a.Backend == "fake" {
		registry := capabilities.New(time.Minute, func(context.Context) map[string]capabilities.Fact { return capabilities.Simulated() })
		return NewWithBackends(dir, version, a, registry, backends.NewResolver(local, nil))
	}
	graph := graphql.NewFromEnv()
	return NewWithBackends(dir, version, a, capabilities.NewNative(local.Version, graph.Probe), backends.NewResolver(local, graph))
}

// Selection and binding use the same observation. Never probe a second time
// between deciding which backend to use and recording its version.
func (s *Server) selectBackend(a catalog.Action, snap capabilities.Snapshot) (backends.Backend, backends.Binding, error) {
	b, err := s.resolver.Resolve(a, snap)
	if err != nil || a.Effect == "read" {
		return b, backends.Binding{}, err
	}
	binding, err := backends.Bind(b, a, snap)
	return b, binding, err
}

func backendError(w http.ResponseWriter, err error) {
	if e, ok := errors.AsType[backends.ErrCapabilityUnavailable](err); ok {
		reply(w, http.StatusUnprocessableEntity, M{"code": e.Error(), "message": "required capability unavailable", "missing": e.Keys})
	} else if e, ok := errors.AsType[backends.ErrBackendChanged](err); ok {
		fail(w, http.StatusUnprocessableEntity, e.Error(), "backend changed; preflight again")
	} else if e, ok := errors.AsType[backends.ErrNativeVersionChanged](err); ok {
		fail(w, http.StatusUnprocessableEntity, e.Error(), "native version changed; preflight again")
	} else {
		internal(w)
	}
}
