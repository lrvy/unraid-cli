package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/policy"
	"github.com/lrvy/unraid-cli/internal/runs"
)

var errDockerState = errors.New("container state does not allow this action")

const serverJobBudget = 300 * time.Second

// Admitted work retains the request's grants, but not its lifetime.
func jobContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), serverJobBudget)
}

func (s *Server) execute(w http.ResponseWriter, r *http.Request, plan string, op operation) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 128 {
		invalid(w)
		return
	}
	id := runs.ID(op.sub.ID, key)
	lease := s.claimRequest(w, r, id, op)
	if lease == nil {
		return
	}
	retainLease := false
	defer func() {
		if !retainLease {
			lease.Close()
		}
	}()
	if !networkRoutePeerAllowed(op.a.ID, op.input, r.RemoteAddr) {
		fail(w, 409, "management_route", "route includes the active client connection")
		return
	}
	op.versions = make(map[string]string)
	op.policyHash = op.sub.State.Fingerprint()
	if op.a.Preflight {
		if !s.checkPlan(w, r.Context(), plan, &op) {
			return
		}
	} else if _, _, err := s.selectBackend(op.a, s.registry.Refresh(r.Context())); err != nil {
		backendError(w, err)
		return
	}
	release := s.claimResources(w, op)
	if release == nil {
		return
	}
	defer release()
	rec := runs.Run{ID: id, RequestID: key, Owner: op.sub.ID, Action: op.a.ID, Targets: op.targets, InputHash: op.hash, Status: "pending", Results: []runs.Result{}}
	if op.a.ID == "storage.disk.settings.update" {
		target := "disk:" + op.input["target"].(string)
		rec.Targets = []string{target}
		for _, grant := range op.targets {
			if grant != target {
				rec.Dependencies = append(rec.Dependencies, grant)
			}
		}
	}
	if isQueuedMkdir(op) {
		job, _ := op.input["job"].(string)
		rec = mkdirRunResults(rec, "pending", adapters.Reference{Values: map[string]string{"original_job": job}})
	}
	if op.a.Workflow() == "docker.containers" && op.targets[0] == "*" {
		rec.Members = make([]string, len(op.containers))
		for i, row := range op.containers {
			rec.Members[i] = row.ID
		}
	} else if op.a.ID == "docker.containers.rebuild_all" {
		rec.NetworkProviders = rebuildReceiptProviders(op.containers)
	}
	if op.a.ID == "system.notifications.send" {
		rec.Results = []runs.Result{notificationIntent(op.sub.State.NotificationReceiptURL)}
	}
	// Check expanded membership and dependency bounds before binding the key or
	// starting native work. A wildcard expansion need not fit an explicit selector.
	if validatedOutput(op.a, rec) == nil {
		internal(w)
		return
	}
	if failure := s.admitMutation(r, op, &rec, slices.Concat(rec.Members, rec.NetworkProviders)); failure != nil {
		failure.reply(w)
		return
	}
	if op.a.ID == adapters.FlashBackupCreate {
		retainLease = true
		s.launchFlash(w, r.Context(), op, rec, lease)
		return
	}
	execCtx, cancel := jobContext(r.Context())
	defer cancel()
	if independentMembers(op.a.ID) {
		s.executeMembers(w, r.WithContext(execCtx), op, rec)
		return
	}
	switch op.a.ID {
	case "system.exec.host", "docker.container.exec":
		rec.Results = []runs.Result{s.executeCommand(execCtx, op, op.targets[0])}
		s.finishMembers(w, op, rec, nil)
	case "system.notifications.send":
		s.sendNotification(w, execCtx, op, rec)
	default:
		s.executeDomain(w, execCtx, op, rec)
	}
}

// Two processes can overlap during a restart or handover. A preflight must
// never race a competing dispatch of the same subject-bound request key.
func (s *Server) claimRequest(w http.ResponseWriter, r *http.Request, id string, op operation) *os.File {
	ctx := r.Context()
	for {
		lease, err := s.runs.TryLease(id)
		if err != nil {
			internal(w)
			return nil
		}
		old, err := s.runs.Get(id)
		if errors.Is(err, os.ErrNotExist) && lease != nil {
			return lease
		}
		if lease != nil {
			lease.Close()
		}
		if err == nil {
			if old.Owner != op.sub.ID || old.Action != op.a.ID || old.InputHash != op.hash {
				fail(w, 409, "idempotency_conflict", "key already bound to different input")
			} else if current, ok := s.recheckMutation(w, r, op); ok {
				if !permittedRun(auth.From(current.Context()), op.a, old) {
					denied(w)
				} else if !s.replayQueuedMkdir(w, current.Context(), op, old) {
					s.replyExisting(w, current.Context(), op.a, old)
				}
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			internal(w)
			return nil
		}
		// The other process is validating the plan, before its first receipt.
		select {
		case <-ctx.Done():
			fail(w, http.StatusRequestTimeout, "canceled", "request canceled")
			return nil
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *Server) recheckMutation(w http.ResponseWriter, r *http.Request, op operation) (*http.Request, bool) {
	fresh, ok := s.authenticate(w, r)
	if !ok {
		return nil, false
	}
	if !permittedMutation(auth.From(fresh.Context()), op) {
		denied(w)
		return nil, false
	}
	return fresh, true
}

func permittedMutation(sub auth.Subject, op operation) bool {
	return sub.ID == op.sub.ID && permitted(sub, op.a, op.targets) && permittedShareQueueOperation(sub, op.a, op.input) &&
		(len(op.argv) == 0 || (policy.Policy{State: sub.State}).Command(op.a.ID, op.targets[0], op.argv))
}

func (s *Server) checkPlan(w http.ResponseWriter, ctx context.Context, id string, op *operation) bool {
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
	if p.Action != op.a.ID || p.InputHash != op.hash || !slices.Equal(p.Targets, op.targets) || p.PolicyVersion != op.sub.State.PolicyVersion || p.PolicyHash != op.policyHash {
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
		v, e := s.version(ctx, *op, t, &op.containers)
		if e != nil || v == "" || v != p.Versions[t] {
			fail(w, 409, "stale", "target changed or unavailable")
			return false
		}
		op.versions[t] = v
	}
	op.expires = p.Expires
	return true
}

func (s *Server) executeCommand(ctx context.Context, op operation, t string) runs.Result {
	secs := 30
	if v, ok := op.input["timeout"].(float64); ok {
		secs = int(v)
	}
	timeout := time.Duration(secs) * time.Second
	var x adapters.ExecResult
	var e error
	switch op.a.ID {
	case "system.exec.host":
		x, e = s.Exec.Run(ctx, op.argv, timeout, op.sub.State.Allowlist)
	case "docker.container.exec":
		engine, ok := s.Docker.(adapters.ContainerExecer)
		if !ok {
			return runs.Result{Target: t, Status: "failed"}
		}
		ctx = adapters.WithGrant(ctx, op.a.ID, []string{t})
		x, e = engine.RunContainer(ctx, t, op.argv, timeout, op.sub.State.ContainerAllowlist[t])
	default:
		return runs.Result{Target: t, Status: "failed"}
	}
	if x.Timeout && x.TimeoutReason == "" {
		x.TimeoutReason = "execution deadline exceeded"
	}
	status := "unknown"
	switch {
	case errors.Is(e, adapters.ErrNotApplied):
		status = "failed"
	case e != nil:
	case x.Timeout:
		status = "failed"
	case x.ExitCode != nil:
		status = "failed"
		if *x.ExitCode == 0 {
			status = "succeeded"
		}
	}
	return runs.Result{Target: t, Status: status, Evidence: x}
}

func (s *Server) verify(ctx context.Context, t, op string, prev adapters.Container, changeErr error) runs.Result {
	res := runs.Result{Target: t, Status: "unknown"}
	c, e := s.Docker.Inspect(ctx, t)
	if op == "remove" {
		switch {
		case errors.Is(e, adapters.ErrContainerNotFound):
			res.Status, res.Evidence = "succeeded", M{"id": t, "absent": true}
		case e == nil && c.ID == t:
			res.Evidence = M{"id": t, "absent": false}
			if changeErr == nil {
				res.Status = "failed"
			}
		}
		return res
	}
	if e != nil || c.ID != t {
		return res
	}
	res.Evidence = c
	var matched bool
	switch op {
	case "stop":
		matched = c.State == "exited"
	case "start":
		matched = c.State == "running"
		if engineRejectedStart(prev, c, changeErr) {
			res.Status = "failed"
		}
	case "restart":
		matched = c.State == "running" && c.Started != "" && prev.Started != c.Started
	case "pause":
		matched = prev.State == "running" && c.State == "paused"
	case "unpause":
		matched = prev.State == "paused" && c.State == "running" && c.Started == prev.Started
	}
	if matched {
		res.Status = "succeeded"
	} else if changeErr == nil {
		res.Status = "failed"
	}
	return res
}

// A transport error alone cannot establish whether Engine accepted the request.
// A refused start leaves a new daemon error on the same stopped instance.
func engineRejectedStart(before, after adapters.Container, changeErr error) bool {
	var rejection *adapters.EngineStatusError
	return errors.As(changeErr, &rejection) && !errors.Is(changeErr, adapters.ErrNotApplied) &&
		rejection.StatusCode >= 400 && rejection.StatusCode < 600 &&
		before.ID == after.ID && before.Started == after.Started &&
		(before.State == "created" || before.State == "exited") &&
		(after.State == "created" || after.State == "exited") &&
		after.StartErrorDigest != "" && after.StartErrorDigest != before.StartErrorDigest
}
