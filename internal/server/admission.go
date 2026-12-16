package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/runs"
)

// Independent requests can overlap during agent handover. Use the existing
// cross-process lease with a resource namespace, not the subject/request ID.
// Acquire in stable order without changing the caller's dispatch order.
func (s *Server) claimResources(w http.ResponseWriter, op operation) func() {
	var keys []string
	switch {
	case len(op.containers) != 0:
		for _, row := range op.containers {
			keys = append(keys, "container:"+row.ID)
			if row.NetworkProvider != "" {
				keys = append(keys, "container:"+row.NetworkProvider)
			}
		}
	case op.a.Target == "container" && op.targets[0] != "*",
		op.a.ID == "hardware.cpu.pinning.update" && !strings.HasPrefix(op.targets[0], "vm:"):
		keys = []string{"container:" + op.targets[0]}
	case op.a.Target == "plugin", op.a.Target == "task":
		keys = slices.Clone(op.targets) // already qualified
	}
	var leases []*os.File
	release := func() {
		for _, lease := range leases {
			lease.Close()
		}
	}
	slices.Sort(keys)
	for _, key := range slices.Compact(keys) {
		lease, err := s.runs.TryLease("resource:" + key)
		if err != nil || lease == nil {
			release()
			if err != nil {
				internal(w)
			} else {
				fail(w, 409, "busy", "another request holds a target")
			}
			return nil
		}
		leases = append(leases, lease)
	}
	return release
}

func (s *Server) checkDispatch(r *http.Request, state config.State, op operation, grants []string) *requestFailure {
	fresh, failure := s.authenticateState(r, state)
	if failure != nil {
		return failure
	}
	sub := auth.From(fresh.Context())
	if !permittedMutation(sub, op) || len(grants) != 0 && !permitted(sub, op.a, grants) {
		return &requestFailure{403, "forbidden", "not authorized"}
	}
	// Includes PolicyVersion, and detects edits without a counter bump.
	if state.Fingerprint() != op.policyHash {
		return &requestFailure{409, "stale", "policy changed before dispatch"}
	}
	return nil
}

// The caller holds the request lease. The first save binds the entire request;
// each independently dispatched member also gets a durable handoff marker.
// A policy edit either precedes the check or sees the intent. Never hold
// state.lock across native calls (including the potentially slow version read).
func (s *Server) admitMutation(r *http.Request, op operation, rec *runs.Run, grants []string) *requestFailure {
	err := config.WithLockedState(s.Dir, func(state config.State) error {
		if failure := s.checkDispatch(r, state, op, grants); failure != nil {
			return failure
		}
		now := s.Now()
		if op.a.Preflight && !now.Before(op.expires) {
			return &requestFailure{410, "expired", "plan expired"}
		}
		if rec.PolicyVersion == 0 {
			rec.Created = now
			rec.PolicyVersion = state.PolicyVersion
		}
		// Waiting for state.lock can outlive the request. Check at the save,
		// not just before taking the lock. Later handoffs use the job context.
		if err := r.Context().Err(); err != nil {
			return &requestFailure{http.StatusRequestTimeout, "canceled", err.Error()}
		}
		return s.runs.Save(*rec)
	})
	if err == nil {
		return nil
	}
	if failure, ok := errors.AsType[*requestFailure](err); ok {
		return failure
	}
	return &requestFailure{500, "internal", "local state unavailable"}
}

// Only these actions admit one native call per target. Other multi-target
// actions make a single native call covering all selectors and dependencies.
func independentMembers(action string) bool {
	switch action {
	case "docker.containers.start_all", "docker.containers.stop_all", "docker.containers.pause_all", "docker.containers.unpause_all", "docker.containers.update_all", "docker.containers.rebuild_all",
		"docker.lifecycle.start", "docker.lifecycle.stop", "docker.lifecycle.restart", "docker.lifecycle.pause", "docker.lifecycle.unpause", "docker.container.remove",
		"system.tasks.clear", "software.plugins.update_all", "software.plugins.remove_selected":
		return true
	}
	return false
}

func (s *Server) executeMembers(w http.ResponseWriter, r *http.Request, op operation, rec runs.Run) {
	ctx := r.Context()
	targets := rec.DispatchTargets()
	if op.a.Workflow() == "docker.containers" {
		rows, err := s.dockerCollectionRows(ctx, op, op.targets)
		if err != nil || !slices.Equal(rows, op.containers) {
			s.stopMembers(w, op, rec, targets, nil)
			return
		}
	}
	for i, id := range targets {
		grants := []string{id}
		if op.a.ID == "docker.containers.rebuild_all" && op.containers[i].NetworkProvider != "" {
			grants = append(grants, op.containers[i].NetworkProvider)
		}
		// After a slow previous write, don't even inspect a newly denied
		// target. This snapshot never authorizes a write: admitMutation
		// repeats the check under state.lock after the native version read.
		if i > 0 {
			state, err := config.Load(s.Dir)
			if err != nil {
				s.stopMembers(w, op, rec, targets[i:], &requestFailure{500, "internal", "local state unavailable"})
				return
			}
			if failure := s.checkDispatch(r, state, op, grants); failure != nil {
				s.stopMembers(w, op, rec, targets[i:], failure)
				return
			}
		}
		if !s.memberCurrent(ctx, op, i, id) {
			s.stopMembers(w, op, rec, targets[i:], nil)
			return
		}
		rec.Dispatching = id
		if failure := s.admitMutation(r, op, &rec, grants); failure != nil {
			s.stopMembers(w, op, rec, targets[i:], failure)
			return
		}
		result, err := s.dispatchMember(ctx, op, rec, i, grants)
		if err != nil {
			internal(w)
			return
		}
		rec.Dispatching = ""
		rec.Results = append(rec.Results, result)
		if len(rec.Results) < len(targets) {
			rec.Status = "running"
			if s.runs.Save(rec) != nil {
				internal(w)
				return
			}
		}
	}
	s.finishMembers(w, op, rec, nil)
}

func (s *Server) memberCurrent(ctx context.Context, op operation, i int, id string) bool {
	if op.a.Workflow() == "docker.containers" {
		return s.currentDockerMember(ctx, op, op.containers[i])
	}
	version, err := s.version(ctx, op, id, nil)
	return err == nil && version != "" && version == op.versions[id]
}

// Backend outcomes, including lost acknowledgements, belong in the result.
// Only a failed local checkpoint aborts execution without a result.
func (s *Server) dispatchMember(ctx context.Context, op operation, rec runs.Run, i int, grants []string) (runs.Result, error) {
	id := rec.Dispatching
	var ref adapters.Reference
	var err error
	switch op.a.ID {
	case "system.tasks.clear":
		ref, err = s.System.Manage(adapters.WithGrant(ctx, op.a.ID, grants), op.a.ID, id, nil)
	case "software.plugins.update_all", "software.plugins.remove_selected":
		ref, err = s.Software.ChangePlugin(adapters.WithGrant(ctx, op.a.ID, grants), op.a.ID, strings.TrimPrefix(id, "plugin:"), "")
	case "docker.containers.update_all":
		ref, err = s.Docker.(dockerBulkUpdater).UpdateMember(adapters.WithGrant(ctx, op.a.ID, op.targets), id, op.containers[i].Version)
	case "docker.containers.rebuild_all":
		row := op.containers[i]
		ref, err = s.Docker.(dockerRebuilder).RebuildMember(adapters.WithGrant(ctx, op.a.ID, grants), id, row.NetworkProvider, row.Version)
	default:
		_, verb, _ := strings.CutLast(op.a.ID, ".")
		verb = strings.TrimSuffix(verb, "_all")
		changeErr := s.Docker.Change(ctx, id, verb)
		if changeErr == nil && rec.Status == "pending" {
			rec.Status = "running"
			if err := s.runs.Save(rec); err != nil {
				return runs.Result{}, err
			}
		}
		return s.verify(ctx, id, verb, op.containers[i], changeErr), nil
	}
	result := runs.Result{Target: id, Status: "unknown"}
	if err == nil && ref.Ref != "" {
		result.Status, result.Evidence = "succeeded", ref
	} else if errors.Is(err, adapters.ErrNotApplied) {
		result.Status = "failed"
	}
	return result, nil
}

func (s *Server) stopMembers(w http.ResponseWriter, op operation, rec runs.Run, remaining []string, failure *requestFailure) {
	for _, id := range remaining {
		rec.Results = append(rec.Results, runs.Result{Target: id, Status: "unknown", NotStarted: true})
	}
	rec.Dispatching = ""
	s.finishMembers(w, op, rec, failure)
}

func (s *Server) finishMembers(w http.ResponseWriter, op operation, rec runs.Run, failure *requestFailure) {
	rec.Status = runs.Final(rec.Results)
	if s.runs.Save(rec) != nil {
		internal(w)
		return
	}
	if failure != nil {
		// Do not disclose a receipt to a now-revoked or narrowed credential.
		failure.reply(w)
		return
	}
	actionReply(w, op.a, rec)
}
