package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/artifacts"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/backends"
	"github.com/lrvy/unraid-cli/internal/capabilities"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/plans"
	"github.com/lrvy/unraid-cli/internal/policy"
	"github.com/lrvy/unraid-cli/internal/runs"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const base = "/api/v2"

type M = map[string]any
type Server struct {
	Dir, Version string
	adapters.Adapters
	Now       func() time.Time
	TTL       time.Duration
	registry  *capabilities.Registry
	resolver  *backends.Resolver
	plans     plans.Store
	runs      runs.Store
	artifacts artifacts.Store
	mux       *http.ServeMux
	dispatch  sync.Mutex
	vault     vault
}

func New(dir, version string, d adapters.DockerAPI, x adapters.Execer) (*Server, error) {
	a := adapters.NewNative(nil)
	a.Docker = d
	a.Exec = x
	return NewWithAdapters(dir, version, a)
}
func NewWithBackends(dir, version string, a adapters.Adapters, registry *capabilities.Registry, resolver *backends.Resolver) (*Server, error) {
	if e := config.Init(dir); e != nil {
		return nil, e
	}
	registry.Snapshot(context.Background())
	s := &Server{registry: registry, resolver: resolver, Dir: dir, Version: version, Adapters: a, Now: time.Now, TTL: 300 * time.Second, plans: plans.Store{Dir: dir}, runs: runs.Store{Dir: dir}, artifacts: artifacts.Store{Dir: dir}, mux: http.NewServeMux()}
	s.routes()
	return s, nil
}
func (s *Server) routes() {
	for _, p := range []string{"/info", "/domains", "/workflows", "/workflows/{wf}", "/openapi.json"} {
		s.mux.HandleFunc("GET "+base+p, s.discovery)
	}
	s.mux.HandleFunc("GET /openapi.json", s.discovery)
	s.mux.HandleFunc("POST "+base+"/workflows/{wf}/plans", s.workflow)
	s.mux.HandleFunc("POST "+base+"/workflows/{wf}/actions/{action}", s.workflow)
	s.mux.HandleFunc("GET "+base+"/runs/{id}", s.lookup)
	s.mux.HandleFunc("GET "+base+"/runs/by-request/{request}", s.lookup)
	s.mux.HandleFunc("POST "+base+"/artifacts", s.upload)
	s.mux.HandleFunc("GET "+base+"/artifacts/{id}", s.download)
	s.mux.HandleFunc("POST "+base+"/credentials", s.credentials)
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	r, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if _, pattern := s.mux.Handler(r); pattern == "" {
		fail(w, 404, "not_found", "unknown route")
		return
	}
	s.mux.ServeHTTP(w, r)
}
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	state, e := config.Load(s.Dir)
	if e != nil {
		internal(w)
		return nil, false
	}
	ctx, ok := auth.Authenticate(r, state)
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, 401, "unauthorized", "valid bearer token required")
		return nil, false
	}
	return r.WithContext(ctx), true
}
func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, n int, c, m string) { reply(w, n, M{"code": c, "message": m}) }
func internal(w http.ResponseWriter)                 { fail(w, 500, "internal", "local state unavailable") }
func denied(w http.ResponseWriter)                   { fail(w, 403, "forbidden", "not authorized") }
func invalid(w http.ResponseWriter)                  { fail(w, 422, "validation", "invalid request fields") }
func lookupError(w http.ResponseWriter, e error) {
	if errors.Is(e, os.ErrNotExist) {
		fail(w, 404, "not_found", "record not found")
	} else {
		internal(w)
	}
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(&struct{}{}) != io.EOF {
		invalid(w)
		return false
	}
	return true
}
func permitted(sub auth.Subject, a catalog.Action, targets []string) bool {
	p := policy.Policy{State: sub.State}
	for _, t := range targets {
		if !p.Allowed(sub.Token, a, t) {
			return false
		}
	}
	return true
}
func (s *Server) discovery(w http.ResponseWriter, r *http.Request) {
	sub := auth.From(r.Context())
	snap := s.registry.Snapshot(r.Context())
	var actions []catalog.Action
	work := map[string][]catalog.Action{}
	var domains []string
	var workflows []string
	for _, a := range catalog.Actions {
		p := policy.Policy{State: sub.State}
		if !p.Visible(sub.Token, a) {
			continue
		}
		if sub.Token.Targets != nil && !slices.ContainsFunc(sub.Token.Targets, func(t string) bool { return validScope(a, t) }) {
			continue
		}
		if a.ID == "identity.share_access.update" && sub.Token.Targets != nil && !slices.ContainsFunc(sub.Token.Targets, func(t string) bool { return (catalog.Action{Target: "share"}).ValidScope(t) }) {
			continue
		}
		if _, _, err := s.selectBackend(a, snap); err != nil {
			continue
		}
		actions = append(actions, a)
		wf := a.Workflow()
		if work[wf] == nil {
			workflows = append(workflows, wf)
		}
		work[wf] = append(work[wf], a)
		if !slices.Contains(domains, a.Domain()) {
			domains = append(domains, a.Domain())
		}
	}
	slices.Sort(domains)
	slices.Sort(workflows)
	var out any
	switch strings.TrimPrefix(r.URL.Path, base) {
	case "/info":
		out = M{"capabilities": snap, "version": s.Version, "api": "v2", "policy_version": sub.State.PolicyVersion}
	case "/domains":
		out = M{"domains": append([]string{}, domains...)}
	case "/workflows":
		out = M{"workflows": append([]string{}, workflows...)}
	case "/openapi.json":
		out = catalog.OpenAPI(actions, s.Version)
	default:
		wf := r.PathValue("wf")
		if work[wf] == nil {
			fail(w, 404, "not_found", "unknown workflow")
			return
		}
		out = M{"workflow": wf, "actions": work[wf]}
	}
	reply(w, 200, out)
}
func actionID(id string) (catalog.Action, bool) {
	i := strings.LastIndexByte(id, '.')
	if i < 0 {
		return catalog.Action{}, false
	}
	return catalog.Find(id[:i], id)
}
func (s *Server) lookup(w http.ResponseWriter, r *http.Request) {
	sub := auth.From(r.Context())
	id := r.PathValue("id")
	if key := r.PathValue("request"); key != "" {
		id = runs.ID(sub.ID, key)
	}
	rec, e := s.runs.Get(id)
	if e != nil {
		lookupError(w, e)
		return
	}
	a, ok := actionID(rec.Action)
	if !ok || rec.Owner != sub.ID || !permitted(sub, a, rec.Targets) {
		denied(w)
		return
	}
	reply(w, 200, rec)
}
