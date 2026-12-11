package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/runs"
)

func init() {
	for _, a := range catalog.Actions {
		if catalog.StoragePoolAction(a.ID) && strings.HasSuffix(a.ID, ".start") {
			runObservers[a.ID] = (*Server).observePool
		}
	}
}

func poolArgs(op operation) (diskID, pool, kind string) {
	diskID, _ = op.input["target"].(string)
	pool, _ = op.input["pool"].(string)
	kind, _ = op.input["operation"].(string)
	if op.a.ID == catalog.PoolConvert {
		kind = op.input["profile"].(string)
	}
	if kind == "" {
		switch {
		case strings.Contains(op.a.ID, ".balance."):
			kind = "balance"
		case strings.HasSuffix(op.a.ID, ".upgrade"):
			kind = "upgrade"
		default:
			kind = "scrub"
		}
	}
	return
}

func (s *Server) poolVersion(ctx context.Context, op operation) (string, error) {
	id, pool, kind := poolArgs(op)
	ctx = adapters.WithGrant(ctx, op.a.ID, op.targets)
	var v string
	var err error
	if catalog.PoolScheduleAction(op.a.ID) {
		v, err = s.Storage.PoolScheduleVersion(ctx, op.a.ID, pool, poolScheduleInput(op.input))
	} else {
		v, err = s.Storage.PoolVersion(ctx, op.a.ID, id, pool, kind)
	}
	if err != nil || v == "" {
		return "", errors.New("cannot identify filesystem and operation generation")
	}
	return s.Backend + ":" + v, nil
}

func (s *Server) poolStatus(ctx context.Context, op operation) (adapters.Fields, error) {
	id, pool, kind := poolArgs(op)
	return s.Storage.PoolStatus(adapters.WithGrant(ctx, op.a.ID, op.targets), op.a.ID, id, pool, kind)
}

func (s *Server) executePool(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	id, pool, kind := poolArgs(op)
	// All requested selectors must identify one filesystem generation.
	expected := op.versions[op.targets[0]]
	for _, key := range op.targets {
		if expected == "" || op.versions[key] != expected {
			s.finishPool(w, op, rec, "failed", adapters.Reference{})
			return
		}
	}
	version, ok := strings.CutPrefix(expected, s.Backend+":")
	if !ok || version == "" {
		s.finishPool(w, op, rec, "failed", adapters.Reference{})
		return
	}
	ctx = adapters.WithGrant(ctx, op.a.ID, op.targets)
	if catalog.PoolScheduleAction(op.a.ID) {
		ref, err := s.Storage.SetPoolSchedule(ctx, op.a.ID, pool, version, poolScheduleInput(op.input))
		status := "unknown"
		if err == nil && ref.Ref != "" {
			status = "succeeded"
		} else if errors.Is(err, adapters.ErrNotApplied) {
			status = "failed"
		}
		s.finishPool(w, op, rec, status, ref)
		return
	}
	status, ref, err := s.Storage.ChangePool(ctx, op.a.ID, id, pool, kind, s.Dir, rec.ID, version)
	switch {
	case errors.Is(err, adapters.ErrNotApplied):
		status, ref = "failed", adapters.Reference{}
	case err != nil:
		status = "unknown"
	case (status == "running" || status == "succeeded") && (ref.Ref == "" || strings.HasSuffix(op.a.ID, ".start") && ref.Ref != rec.ID):
		status, ref = "unknown", adapters.Reference{}
	}
	s.finishPool(w, op, rec, status, ref)
}

func updatePoolResults(rec runs.Run, status string, ref adapters.Reference) runs.Run {
	switch status {
	case "running", "succeeded", "failed", "unknown":
	default:
		status = "unknown"
	}
	rec.Status = status
	rec.Results = make([]runs.Result, 0, len(rec.Targets))
	for _, key := range rec.Targets {
		row := runs.Result{Target: key, Status: status}
		if ref.Ref != "" {
			row.Evidence = ref
		}
		rec.Results = append(rec.Results, row)
	}
	return rec
}

func (s *Server) finishPool(w http.ResponseWriter, op operation, rec runs.Run, status string, ref adapters.Reference) {
	rec = updatePoolResults(rec, status, ref)
	if s.runs.Save(rec) != nil {
		internal(w)
		return
	}
	actionReply(w, op.a, rec)
}

func (s *Server) observePool(ctx context.Context, rec runs.Run) (runs.Run, error) {
	ctx = adapters.WithGrant(ctx, rec.Action, rec.Targets)
	status, ref, err := s.Storage.ObservePool(ctx, s.Dir, rec.ID)
	if err != nil || ref.Ref != rec.ID {
		// Keep the last verified evidence available, but avoid reporting a task
		// as currently running when its identity can no longer be observed.
		rec.Status = "unknown"
		for i := range rec.Results {
			rec.Results[i].Status = "unknown"
		}
		return rec, nil
	}
	return updatePoolResults(rec, status, ref), nil
}

func poolScheduleInput(input M) adapters.PoolSchedule {
	mode, _ := input["mode"].(string)
	out := adapters.PoolSchedule{Mode: mode}
	for key, dest := range map[string]*int{"minute": &out.Minute, "hour": &out.Hour, "interval": &out.Interval, "day": &out.Day, "day_of_month": &out.DayOfMonth} {
		if v, ok := input[key].(float64); ok {
			*dest = int(v)
		}
	}
	if v, ok := input["usage"].(float64); ok {
		n := int(v)
		out.Usage = &n
	}
	return out
}
