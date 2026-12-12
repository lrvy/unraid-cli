package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/runs"
)

func init() { runObservers["storage.trim.run"] = (*Server).reconcileTrim }

func (s *Server) executeTrim(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	ctx = adapters.WithGrant(ctx, op.a.ID, op.targets)
	pool := op.input["target"].(string)
	version, ok := strings.CutPrefix(op.versions[op.targets[0]], s.Backend+":")
	var ref adapters.Reference
	status := "failed"
	if ok && version != "" {
		var err error
		ref, err = s.Storage.StartTrim(ctx, pool, s.Dir, rec.ID, version)
		switch {
		case errors.Is(err, adapters.ErrNotApplied):
		case err != nil || ref.Ref != rec.ID:
			status = "unknown"
		default:
			status, ref, err = s.Storage.ObserveTrim(ctx, pool, s.Dir, rec.ID)
			if err != nil || ref.Ref != rec.ID {
				status = "unknown"
			}
		}
	}
	s.finishPool(w, op, rec, status, ref)
}
func (s *Server) reconcileTrim(ctx context.Context, rec runs.Run) (runs.Run, error) {
	if len(rec.Targets) != 1 {
		return rec, nil
	}
	pool, ok := strings.CutPrefix(rec.Targets[0], "pool:")
	if !ok {
		return rec, nil
	}
	status, ref, err := s.Storage.ObserveTrim(adapters.WithGrant(ctx, rec.Action, rec.Targets), pool, s.Dir, rec.ID)
	if err != nil || ref.Ref != rec.ID {
		return rec, nil
	}
	return updatePoolResults(rec, status, ref), nil
}
