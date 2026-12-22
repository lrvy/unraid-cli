package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/artifacts"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/backends"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/policy"
)

type envelope struct {
	Action string `json:"action"`
	Input  M      `json:"input"`
	Plan   string `json:"plan"`
}

func (s *Server) workflow(w http.ResponseWriter, r *http.Request) {
	var body envelope
	if !decode(w, r, &body) {
		return
	}
	s.runWorkflow(w, r, r.PathValue("wf"), r.PathValue("action"), body)
}

const admissionTimeout = 30 * time.Second

func (s *Server) admit(ctx context.Context) (release func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, admissionTimeout)
	defer cancel()
	select {
	case s.dispatch <- struct{}{}:
		if ctx.Err() == nil {
			return func() { <-s.dispatch }, nil
		}
		// Both cases were ready. Don't admit an already canceled waiter.
		<-s.dispatch
	case <-ctx.Done():
	}
	return nil, fmt.Errorf("workflow admission: %w", ctx.Err())
}

func (s *Server) runWorkflow(w http.ResponseWriter, r *http.Request, workflow, name string, body envelope) {
	planning := name == ""
	if planning {
		name = body.Action
	} else if body.Action != "" {
		invalid(w)
		return
	}
	a, ok := catalog.Find(workflow, name)
	if !ok {
		fail(w, 404, "not_found", "unknown action")
		return
	}
	// Reads need no dispatch slot. VirtIO downloads already hold a per-image
	// lease and must not block transfer status or cancellation.
	if planning || (a.Effect != "read" && a.ID != "vm.virtio.download") {
		release, err := s.admit(r.Context())
		if err != nil {
			fail(w, http.StatusRequestTimeout, "canceled", err.Error())
			return
		}
		defer release()
	}
	// A token or policy may have changed while waiting for admission.
	r, ok = s.authenticate(w, r)
	if !ok {
		return
	}
	sub := auth.From(r.Context())
	pol := policy.Policy{State: sub.State}
	if !pol.Visible(sub.Token, a) {
		denied(w)
		return
	}
	targets, e := a.Targets(body.Input)
	if e != nil || body.Input == nil {
		invalid(w)
		return
	}
	if !permitted(sub, a, targets) || !permittedShareQueueOperation(sub, a, body.Input) {
		denied(w)
		return
	}
	if a.ID == "hardware.cpu.pinning.update" && body.Input["recreate"] == true {
		a.Requires = []string{"docker_socket", "/boot/config/plugins"}
	}
	if a.Domain() == "network" {
		ctx := adapters.WithNetworkPeer(r.Context(), r.RemoteAddr)
		if local, ok := ctx.Value(http.LocalAddrContextKey).(net.Addr); ok {
			ctx = adapters.WithRouteConnection(ctx, r.RemoteAddr, local.String())
		}
		r = r.WithContext(ctx)
	}
	if planning && !networkRoutePeerAllowed(a.ID, body.Input, r.RemoteAddr) {
		fail(w, 409, "management_route", "route includes the active client connection")
		return
	}

	var argv []string
	if a.ID == "system.exec.host" || a.ID == "docker.container.exec" {
		for _, v := range body.Input["argv"].([]any) {
			argv = append(argv, v.(string))
		}
		if !pol.Command(a.ID, targets[0], argv) {
			denied(w)
			return
		}
	}
	b, _ := json.Marshal(body.Input)
	op := operation{a: a, sub: sub, input: body.Input, hash: disk.Hash(b), targets: targets, argv: argv}
	switch {
	case planning:
		s.createPlan(w, r.Context(), op)
	case a.Effect == "read":
		s.read(w, r, op)
	default:
		s.execute(w, r, body.Plan, op)
	}
}

type operation struct {
	a                catalog.Action
	sub              auth.Subject
	input            M
	hash, policyHash string
	versions         map[string]string
	expires          time.Time
	containers       []adapters.Container
	targets, argv    []string
}

func (s *Server) read(w http.ResponseWriter, r *http.Request, op operation) {
	a, t := op.a, op.targets[0]
	backend, _, err := s.selectBackend(a, s.registry.Snapshot(r.Context()))
	if err != nil {
		backendError(w, err)
		return
	}

	switch a.ID {
	case adapters.FlashBackupDownload:
		s.readFlash(w, r, op)
	case "docker.inspect.get":
		c, e := s.Docker.Inspect(r.Context(), t)
		if e != nil || c.ID != t {
			fail(w, 502, "backend", "cannot inspect target")
			return
		}
		actionReply(w, a, c)
	case "docker.container.logs.get", "docker.container.stats.get", "docker.container.size.get":
		v, e := s.readContainer(r.Context(), op)
		if e != nil {
			fail(w, 502, "backend", "cannot read container")
			return
		}
		actionReply(w, a, v)
	case "system.info.get":
		source, ok := backend.(interface {
			Info(context.Context) (adapters.HostInfo, error)
		})
		if !ok {
			internal(w)
			return
		}
		info, e := source.Info(r.Context())
		if e != nil {
			if backend.Name() == "graphql" {
				backendError(w, backends.ErrCapabilityUnavailable{Keys: []string{"graphql"}})
				return
			}
			internal(w)
			return
		}
		info.Version = s.Version
		actionReply(w, a, info)
	default:
		v, e := s.domainRead(r.Context(), op)
		if errors.Is(e, adapters.ErrInvalidDockerInventory) {
			internal(w) // Same fail-closed response as an invalid row in actionReply.
			return
		}
		if errors.Is(e, artifacts.ErrLimit) {
			artifactLimit(w)
			return
		}
		if e != nil {
			// Keep adapter detail out of the response body: a token scoped to
			// one action must not learn host paths or command output. The full
			// error stays on the server log.
			log.Printf("read target %s: %v", a.ID, e)
			fail(w, 502, "backend", "cannot read target")
			return
		}
		actionReply(w, a, v)
	}
}

// Fail closed if an adapter or persisted receipt no longer matches its contract.
func validatedOutput(a catalog.Action, value any) json.RawMessage {
	b, err := json.Marshal(value)
	var v any
	if err != nil || json.Unmarshal(b, &v) != nil || !a.Output.Valid(v) {
		return nil
	}
	return b
}

func actionReply(w http.ResponseWriter, a catalog.Action, value any) {
	b := validatedOutput(a, value)
	if b == nil {
		internal(w)
		return
	}
	reply(w, 200, b)
}

func (s *Server) createPlan(w http.ResponseWriter, ctx context.Context, op operation) {
	if !op.a.Preflight {
		invalid(w)
		return
	}
	_, binding, err := s.selectBackend(op.a, s.registry.Refresh(ctx))
	if err != nil {
		backendError(w, err)
		return
	}
	p := s.plans.New(op.sub.ID, op.a.ID, op.hash, op.targets, op.sub.State, s.Now().Add(s.TTL))
	p.Binding = binding
	op.versions = p.Versions
	for _, t := range op.targets {
		v, e := s.version(ctx, op, t, nil)
		if errors.Is(e, errDockerProviderScope) {
			denied(w)
			return
		}
		if errors.Is(e, errDockerState) {
			fail(w, 409, "invalid_state", "container state does not allow this action")
			return
		}
		if errors.Is(e, adapters.ErrContainerExists) {
			fail(w, 409, "container_exists", adapters.ErrContainerExists.Error())
			return
		}
		if e != nil || v == "" {
			// Stable text only: the adapter's own error may carry host paths.
			if e != nil {
				log.Printf("inspect target %s: %v", t, e)
			}
			fail(w, 502, "backend", "cannot inspect target")
			return
		}
		p.Versions[t] = v
	}
	p.Expires = s.Now().Add(s.TTL)
	if s.plans.Save(p) != nil {
		internal(w)
		return
	}
	reply(w, 200, p)
}
