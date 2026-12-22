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
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

const base = "/api/v2"

type M = map[string]any
type Server struct {
	Dir, Version string
	adapters.Adapters
	Now         func() time.Time
	TTL         time.Duration
	registry    *capabilities.Registry
	resolver    *backends.Resolver
	plans       plans.Store
	runs        runs.Store
	artifacts   artifacts.Store
	mux         *http.ServeMux
	dispatch    chan struct{}
	issued      issuedKeyStore
	vault       vault
	mcpSessions mcpSessions
	mcpTools    map[string]string
	stopReclaim context.CancelFunc
	reclaimDone chan struct{}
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
	tools, err := indexMCPTools(catalog.Actions)
	if err != nil {
		return nil, err
	}
	registry.Snapshot(context.Background())
	s := &Server{registry: registry, resolver: resolver, Dir: dir, Version: version, Adapters: a, Now: time.Now, TTL: 300 * time.Second, plans: plans.Store{Dir: dir}, runs: runs.Store{Dir: dir}, artifacts: artifacts.Store{Dir: dir}, mux: http.NewServeMux()}
	s.dispatch = make(chan struct{}, 1)
	s.mcpTools = tools
	if err := s.artifacts.Sweep(s.Now()); err != nil {
		return nil, err
	}
	s.artifacts.RestoreFlash(s.Now)
	if err := s.recoverOSCancellations(context.Background()); err != nil {
		return nil, err
	}
	s.routes()
	ctx, cancel := context.WithCancel(context.Background())
	s.stopReclaim, s.reclaimDone = cancel, make(chan struct{})
	go s.reclaim(ctx)
	return s, nil
}

const reclaimInterval = time.Minute

func (s *Server) reclaim(ctx context.Context) {
	defer close(s.reclaimDone)
	ticker := time.NewTicker(reclaimInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := s.artifacts.Sweep(now); err != nil {
				log.Print("ordinary artifact sweep failed")
			}
			s.issued.sweep(now)
		}
	}
}

// Close stops background reclamation. Call after shutting down the HTTP server.
func (s *Server) Close() {
	s.stopReclaim()
	<-s.reclaimDone
	s.vault.clear()
}

func (s *Server) routes() {
	for _, method := range []string{"POST", "GET", "DELETE"} {
		s.mux.HandleFunc(method+" /mcp", s.mcp)
	}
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
	s.mux.HandleFunc("POST "+base+"/issued-keys/{ref}/claim", s.claimIssuedKey)
	s.mux.HandleFunc("POST "+base+"/credentials", s.credentials)
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// A panic must not take the agent down or leave a half-written body: answer
	// with a structured 500 and keep serving.
	defer func() {
		if v := recover(); v != nil {
			fail(w, 500, "internal", "unexpected failure")
		}
	}()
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
	current, failure := s.authenticateState(r, state)
	if failure != nil {
		failure.reply(w)
		return nil, false
	}
	return current, true
}

// Keep response I/O outside the administrative lock, including on denial.
type requestFailure struct {
	status        int
	code, message string
}

func (f *requestFailure) Error() string { return f.message }

func (f *requestFailure) reply(w http.ResponseWriter) {
	if f.status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	fail(w, f.status, f.code, f.message)
}

func (s *Server) authenticateState(r *http.Request, state config.State) (*http.Request, *requestFailure) {
	ctx, ok := auth.Authenticate(r, state)
	if !ok {
		if r.URL.Path == "/mcp" && r.Header.Get(mcpSessionHeader) != "" {
			s.mcpSessions.invalidate(r.Header.Get(mcpSessionHeader), state)
		}
		return nil, &requestFailure{401, "unauthorized", "valid bearer token required"}
	}
	r = r.WithContext(ctx)
	if r.URL.Path == "/mcp" {
		// Repeat the session binding on the workflow's in-lock rechecks too.
		return s.bindMCPSession(r)
	}
	return r, nil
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
	// A custom identity provider can grant logins and trigger issuer discovery.
	// Its exact local provider and issuer grants are required even on a general token.
	if catalog.SSOProviderWrite(a.ID) {
		if scope, ok := p.Scope(sub.Token, a); !ok || scope == nil {
			return false
		}
	}
	if len(targets) == 0 {
		return false
	}
	if a.ID == "hardware.cpu.pinning.update" && len(targets) == 2 {
		update, ok := catalog.Find("docker.container", "update")
		if !ok || !p.Allowed(sub.Token, update, targets[0]) {
			return false
		}
	}
	for _, t := range targets {
		if !p.Allowed(sub.Token, a, t) {
			return false
		}
	}
	return true
}

// visibleActions is the shared OpenAPI and MCP projection, including scoped
// schema variants and the capabilities of the currently selected backends.
func (s *Server) visibleActions(sub auth.Subject, snap capabilities.Snapshot) []catalog.Action {
	var actions []catalog.Action
	p := policy.Policy{State: sub.State}
	for _, a := range catalog.Actions {
		targets, visible := p.Scope(sub.Token, a)
		if !visible {
			continue
		}
		if a.ID == "system.exec.host" && len(sub.State.Allowlist) == 0 || a.ID == "docker.container.exec" && !p.HasContainerCommand(sub.Token, a) {
			continue
		}
		if catalog.ShareQueueDispatchAction(a.ID) && targets != nil && !slices.Contains(targets, "host") {
			continue
		}
		if targets != nil && !slices.ContainsFunc(targets, func(t string) bool { return validScope(a, t) }) {
			continue
		}
		if a.ID == "docker.container.update_image" && targets != nil && !slices.ContainsFunc(targets, (catalog.Action{Target: "container"}).ValidScope) {
			continue
		}
		if catalog.ExternalVMSnapshot(a.ID) && !catalog.HasExternalSnapshotScopes(targets) {
			continue
		}
		if a.ID == "hardware.cpu.pinning.update" {
			a, visible = pinDiscovery(a, sub, snap, targets)
			if !visible {
				continue
			}
		}
		if !catalog.HasIdentityGrantTargets(a, targets) {
			continue
		}
		if (catalog.StoragePoolAction(a.ID) && a.Target == "disk" || a.ID == "storage.disk.settings.update") && targets != nil && !slices.ContainsFunc(targets, func(key string) bool { return strings.HasPrefix(key, "disk:") && a.ValidScope(key) }) {
			continue
		}
		if a.ID == "identity.share_access.update" && targets != nil && !slices.ContainsFunc(targets, func(t string) bool { return (catalog.Action{Target: "share"}).ValidScope(t) }) {
			continue
		}
		if _, _, err := s.selectBackend(a, snap); err != nil {
			continue
		}
		actions = append(actions, a)
	}
	return actions
}

func (s *Server) discovery(w http.ResponseWriter, r *http.Request) {
	sub := auth.From(r.Context())
	snap := s.registry.Snapshot(r.Context())
	actions := s.visibleActions(sub, snap)
	work := map[string][]catalog.Action{}
	var domains []string
	var workflows []string
	for _, a := range actions {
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
		p := policy.Policy{State: sub.State}
		var lookupActions []catalog.Action
		for _, a := range catalog.Actions {
			if a.Effect != "read" && p.Visible(sub.Token, a) {
				lookupActions = append(lookupActions, a)
			}
		}
		out = catalog.OpenAPIWithRuns(actions, lookupActions, s.Version)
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
	if !ok || rec.Owner != sub.ID || !permittedRun(sub, a, rec) {
		denied(w)
		return
	}
	if !missingResults(rec) && (runObservers[rec.Action] == nil || !observeRun(rec)) {
		actionReply(w, a, rec)
		return
	}
	// A caller that lost its dispatch connection can inspect the current
	// receipt while the native write still holds the request lease.
	lease, err := s.runs.TryLease(rec.ID)
	if err != nil {
		internal(w)
		return
	}
	if lease == nil {
		actionReply(w, a, rec)
		return
	}
	lease.Close()
	// Refresh and persist under the same admission slot used for an idempotent replay.
	release, err := s.admit(r.Context())
	if err != nil {
		fail(w, http.StatusRequestTimeout, "canceled", err.Error())
		return
	}
	defer release()
	r, ok = s.authenticate(w, r)
	if !ok {
		return
	}
	sub = auth.From(r.Context())
	rec, e = s.runs.Get(id)
	if e != nil {
		lookupError(w, e)
		return
	}
	if rec.Owner != sub.ID || rec.Action != a.ID || !permittedRun(sub, a, rec) {
		denied(w)
		return
	}
	s.replyExisting(w, r.Context(), a, rec)
}
