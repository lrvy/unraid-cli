package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/runs"
)

func (s *Server) execute(w http.ResponseWriter, r *http.Request, plan string, op operation) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 128 {
		invalid(w)
		return
	}
	id := runs.ID(op.sub.ID, key)
	old, e := s.runs.Get(id)
	if e == nil {
		if old.Action != op.a.ID || old.InputHash != op.hash {
			fail(w, 409, "idempotency_conflict", "key already bound to different input")
			return
		}
		actionReply(w, op.a, old)
		return
	}
	if !errors.Is(e, os.ErrNotExist) {
		internal(w)
		return
	}
	before := map[string]adapters.Container{}
	if op.a.Preflight {
		if !s.checkPlan(w, r.Context(), plan, op, before) {
			return
		}
	} else if _, _, err := s.selectBackend(op.a, s.registry.Refresh(r.Context())); err != nil {
		backendError(w, err)
		return
	}
	rec := runs.Run{ID: id, RequestID: key, Owner: op.sub.ID, Action: op.a.ID, Targets: op.targets, InputHash: op.hash, Created: s.Now(), Status: "pending", Results: []runs.Result{}}
	// From this point onward, a retry returns this record and never dispatches.
	if s.runs.Save(rec) != nil {
		internal(w)
		return
	}
	ctx := context.WithoutCancel(r.Context())
	if op.a.Domain() != "docker" && op.a.Effect != "exec" {
		s.executeDomain(w, ctx, op, rec)
		return
	}
	for _, t := range op.targets {
		var res runs.Result
		if op.a.Effect == "exec" {
			res = s.executeHost(ctx, op, t)
		} else {
			verb := strings.TrimPrefix(op.a.ID, "docker.lifecycle.")
			err := s.Docker.Change(ctx, t, verb)
			if err == nil {
				rec.Status = "running"
				if s.runs.Save(rec) != nil {
					internal(w)
					return
				}
			}
			res = s.verify(ctx, t, verb, before[t], err)
		}
		rec.Results = append(rec.Results, res)
		rec.Status = "running"
		if len(rec.Results) == len(op.targets) {
			rec.Status = runs.Final(rec.Results)
		}
		if s.runs.Save(rec) != nil {
			internal(w)
			return
		}
	}
	actionReply(w, op.a, rec)
}

func (s *Server) checkPlan(w http.ResponseWriter, ctx context.Context, id string, op operation, before map[string]adapters.Container) bool {
	if id == "" {
		fail(w, 409, "plan_required", "valid plan required")
		return false
	}
	p, e := s.plans.Get(id)
	if e != nil {
		lookupError(w, e)
		return false
	}
	if p.Owner != op.sub.ID {
		denied(w)
		return false
	}
	if !s.Now().Before(p.Expires) {
		fail(w, 410, "expired", "plan expired")
		return false
	}
	if p.Action != op.a.ID || p.InputHash != op.hash || p.PolicyVersion != op.sub.State.PolicyVersion || p.PolicyHash != op.sub.State.Fingerprint() {
		fail(w, 409, "stale", "plan binding changed")
		return false
	}
	_, binding, err := s.selectBackend(op.a, s.registry.Refresh(ctx))
	if err == nil {
		err = p.CheckBinding(binding)
	}
	if err != nil {
		backendError(w, err)
		return false
	}
	for _, t := range op.targets {
		v, e := s.version(ctx, op, t, before)
		if e != nil || v == "" || v != p.Versions[t] {
			fail(w, 409, "stale", "target changed or unavailable")
			return false
		}
	}
	return true
}

func (s *Server) executeHost(ctx context.Context, op operation, t string) runs.Result {
	secs := 30
	if v, ok := op.input["timeout"].(float64); ok {
		secs = int(v)
	}
	x, e := s.Exec.Run(ctx, op.argv, time.Duration(secs)*time.Second, op.sub.State.Allowlist)
	status := "failed"
	if e != nil {
		status = "unknown"
	} else if x.ExitCode != nil && *x.ExitCode == 0 && !x.Timeout {
		status = "succeeded"
	}
	return runs.Result{Target: t, Status: status, Evidence: x}
}

func (s *Server) verify(ctx context.Context, t, op string, prev adapters.Container, changeErr error) runs.Result {
	res := runs.Result{Target: t, Status: "unknown"}
	c, e := s.Docker.Inspect(ctx, t)
	if e != nil || c.ID != t {
		return res
	}
	res.Evidence = c
	matched := op == "stop" && c.State == "exited" || op == "start" && c.State == "running" || op == "restart" && c.State == "running" && c.Started != "" && prev.Started != c.Started
	if matched {
		res.Status = "succeeded"
	} else if changeErr == nil {
		res.Status = "failed"
	}
	return res
}
