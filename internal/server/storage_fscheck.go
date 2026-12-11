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

func init() { runObservers[catalog.FSCheckStart] = (*Server).observeFSCheck }

func (s *Server) executeFSCheck(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	expected, ok := strings.CutPrefix(op.versions[op.targets[0]], s.Backend+":")
	if !ok || expected == "" {
		s.finishPool(w, op, rec, "failed", adapters.Reference{})
		return
	}
	mode, _ := op.input["mode"].(string)
	ctx = adapters.WithGrant(ctx, op.a.ID, op.targets)
	status, ref, e := s.Storage.ChangeFSCheck(ctx, op.a.ID, op.input["target"].(string), mode, s.Dir, rec.ID, expected)
	switch {
	case errors.Is(e, adapters.ErrNotApplied):
		status, ref = "failed", adapters.Reference{}
	case e != nil || ref.Ref != rec.ID:
		status = "unknown"
	}
	s.finishPool(w, op, rec, status, ref)
}
func (s *Server) observeFSCheck(ctx context.Context, rec runs.Run) (runs.Run, error) {
	status, ref, e := s.Storage.ObserveFSCheck(adapters.WithGrant(ctx, rec.Action, rec.Targets), s.Dir, rec.ID)
	if e != nil || ref.Ref != rec.ID {
		status = "unknown"
	}
	return updatePoolResults(rec, status, ref), nil
}
