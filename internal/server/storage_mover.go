package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/runs"
)

func init() { runObservers["storage.mover.run"] = (*Server).reconcileMover }

// Startup and short passes can finish between PID-file polls. Only the
// supervisor for this exact run ID may attest to its exit code and markers.
func (s *Server) reconcileMover(ctx context.Context, rec runs.Run) (runs.Run, error) {
	if len(rec.Targets) != 1 || rec.Targets[0] != "host" {
		return rec, nil
	}
	status, ref, err := s.Storage.ObserveMover(ctx, s.Dir, rec.ID)
	if err != nil || ref.Ref != rec.ID {
		rec.Status = "unknown"
		rec.Results = []runs.Result{{Target: "host", Status: "unknown"}}
		return rec, nil
	}
	switch status {
	case "running", "unknown", "succeeded", "failed":
	default:
		status = "unknown"
	}
	rec.Status = status
	rec.Results = []runs.Result{{Target: "host", Status: status, Evidence: ref}}
	return rec, nil
}

func (s *Server) executeMover(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	err := s.Storage.StartMover(adapters.WithGrant(ctx, op.a.ID, op.targets), s.Dir, rec.ID)
	if errors.Is(err, adapters.ErrNotApplied) {
		rec.Status = "failed"
		rec.Results = []runs.Result{{Target: "host", Status: "failed"}}
	} else {
		deadline := time.Now().Add(time.Second)
		for {
			rec, _ = s.reconcileMover(ctx, rec)
			if rec.Status != "unknown" || time.Now().After(deadline) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if s.runs.Save(rec) != nil {
		internal(w)
		return
	}
	actionReply(w, op.a, rec)
}
