package server

import (
	"context"
	"errors"
	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/runs"
	"net/http"
	"strings"
)

func systemVersioned(action string) bool {
	return action == "system.tasks.clear" || action == "system.tasks.cancel" || action == "system.tasks.dismiss" || action == "system.time.set" || action == "system.reboot" || action == "system.shutdown" || action == "system.notifications.hide" || action == "system.notifications.archive" || action == "system.notifications.delete" || action == "system.logs.delete" || strings.HasSuffix(action, ".update")
}
func systemValues(input M) map[string]string {
	values := map[string]string{}
	for k, v := range input {
		if k != "target" {
			if s, ok := v.(string); ok {
				values[k] = s
			}
		}
	}
	return values
}

// Persist the old boot before dispatch. A crash before acknowledgement leaves
// an explicit intent and cannot cause an unrelated future reboot to be credited.
func (s *Server) executeSystemPower(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	ctx = adapters.WithGrant(ctx, op.a.ID, op.targets)
	row := runs.Result{Target: "host", Status: "failed"}
	before, err := s.System.BootFingerprint(ctx)
	if err == nil && strings.HasPrefix(before, "boot:") && len(before) == 69 {
		if mode, ok := op.input["safe_mode"].(string); ok {
			before += ";safe=" + mode
		}
		row.Status = "unknown"
		row.Evidence = adapters.Reference{Ref: "intent:" + before}
		rec.Status, rec.Results = row.Status, []runs.Result{row}
		if err = s.runs.Save(rec); err != nil {
			internal(w)
			return
		}
		ref, err := s.change(ctx, op)
		switch {
		case errors.Is(err, adapters.ErrPowerObservation) && ref.Ref == before:
			row.Evidence = ref
		case errors.Is(err, adapters.ErrNotApplied):
			row.Status = "failed"
		}
	}
	rec.Status, rec.Results = row.Status, []runs.Result{row}
	if err = s.runs.Save(rec); err != nil {
		internal(w)
		return
	}
	actionReply(w, op.a, rec)
}

func init() { runObservers["system.reboot"] = (*Server).reconcileSystem }
func (s *Server) reconcileSystem(ctx context.Context, r runs.Run) (runs.Run, error) {
	if r.Action != "system.reboot" || r.Status != "unknown" || len(r.Results) != 1 || r.Results[0].Target != "host" {
		return r, nil
	}
	ev, _ := r.Results[0].Evidence.(M)
	before, _ := ev["ref"].(string)
	old, mode, hasMode := strings.Cut(before, ";safe=")
	if hasMode {
		if mode != "yes" && mode != "no" {
			return r, nil
		}
		observed, e := s.System.SafeMode(ctx)
		if e != nil || observed != mode {
			return r, nil
		}
	}
	if !strings.HasPrefix(old, "boot:") || len(old) != 69 {
		return r, nil
	}
	after, e := s.System.BootFingerprint(ctx)
	if e != nil || old == after || len(after) != 69 || !strings.HasPrefix(after, "boot:") {
		return r, nil
	}
	r.Results[0].Evidence = M{"ref": before + "->" + after}
	r.Status = "succeeded"
	r.Results[0].Status = "succeeded"
	return r, nil
}

func init() { runObservers["system.tasks.cancel"] = (*Server).reconcileTask }
func (s *Server) reconcileTask(ctx context.Context, r runs.Run) (runs.Run, error) {
	if len(r.Results) != 1 || r.Status != "unknown" {
		return r, nil
	}
	id, ok := strings.CutPrefix(r.Results[0].Target, "task:")
	if !ok {
		return r, nil
	}
	ev, _ := r.Results[0].Evidence.(M)
	if ev["ref"] != id+":aborting" {
		return r, nil
	}
	confirmed, e := s.System.TaskCancelled(ctx, id)
	if e == nil && confirmed {
		r.Status = "succeeded"
		r.Results[0].Status = "succeeded"
		r.Results[0].Evidence = M{"ref": id + ":cancelled"}
	}
	return r, nil
}

func (s *Server) clearSystemTasks(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	for _, id := range op.targets {
		ref, e := s.System.Manage(adapters.WithGrant(ctx, op.a.ID, []string{id}), op.a.ID, id, nil)
		row := runs.Result{Target: id, Status: "unknown"}
		switch {
		case e == nil && ref.Ref != "":
			row.Status = "succeeded"
			row.Evidence = ref
		case errors.Is(e, adapters.ErrNotApplied):
			row.Status = "failed"
		}
		rec.Results = append(rec.Results, row)
		rec.Status = "running"
		if len(rec.Results) == len(op.targets) {
			rec.Status = runs.Final(rec.Results)
		}
		if e := s.runs.Save(rec); e != nil {
			internal(w)
			return
		}
	}
	actionReply(w, op.a, rec)
}
