package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/runs"
)

// Observers inspect native evidence without dispatching a write. The subject
// and every target have already been reauthorized. Callers hold dispatch.
var runObservers = map[string]func(*Server, context.Context, runs.Run) (runs.Run, error){
	"system.notifications.send": (*Server).observeDelivery,
}

func observeRun(rec runs.Run) bool {
	if rec.Action == "system.notifications.send" && rec.Status == "succeeded" && len(rec.Results) == 1 {
		ev, _ := rec.Results[0].Evidence.(M)
		return ev["delivery"] == nil // Older agents recorded notifier acceptance as success.
	}
	if rec.Status == "partial" {
		return slices.ContainsFunc(rec.Results, func(row runs.Result) bool {
			return row.Status == "unknown" || row.Status == "running" || row.Status == "pending"
		})
	}
	return rec.Status == "pending" || rec.Status == "running" || rec.Status == "unknown"
}

func missingResults(rec runs.Run) bool {
	// Always reconcile an abandoned batch. The final status can be missing
	// even with every row saved, and a legacy wildcard gives no member count.
	return (rec.Status == "pending" || rec.Status == "running") &&
		(independentMembers(rec.Action) || len(rec.Results) < len(rec.DispatchTargets()))
}

func (s *Server) replyExisting(w http.ResponseWriter, ctx context.Context, a catalog.Action, rec runs.Run) {
	if missingResults(rec) || runObservers[a.ID] != nil && observeRun(rec) {
		lease, err := s.runs.TryLease(rec.ID)
		if err != nil {
			internal(w)
			return
		}
		if lease == nil {
			actionReply(w, a, rec)
			return
		}
		defer lease.Close()
		// The writer may have persisted its terminal receipt just before unlock.
		rec, err = s.runs.Get(rec.ID)
		if err != nil {
			internal(w)
			return
		}
		if missingResults(rec) {
			observed := make(map[string]bool, len(rec.Results))
			for _, result := range rec.Results {
				observed[result.Target] = true
			}
			// New batches checkpoint one handoff at a time. Never infer
			// non-dispatch for that handoff or for legacy receipts.
			tracksHandoffs := rec.PolicyVersion != 0 && independentMembers(rec.Action)
			for _, target := range rec.DispatchTargets() {
				if !observed[target] {
					rec.Results = append(rec.Results, runs.Result{Target: target, Status: "unknown", NotStarted: tracksHandoffs && target != rec.Dispatching})
				}
			}
			rec.Dispatching = ""
			rec.Status = runs.Final(rec.Results)
			if s.runs.Save(rec) != nil {
				internal(w)
				return
			}
		}
	}
	if observe := runObservers[a.ID]; observe != nil && observeRun(rec) {
		original, err := json.Marshal(rec)
		if err == nil {
			rec, err = observe(s, ctx, rec)
		}
		out, encodeErr := json.Marshal(rec)
		if err != nil || encodeErr != nil {
			internal(w)
			return
		}
		if !bytes.Equal(original, out) {
			var wire any
			if json.Unmarshal(out, &wire) != nil || !a.Output.Valid(wire) || s.runs.Save(rec) != nil {
				internal(w)
				return
			}
		}
	}
	actionReply(w, a, rec)
}
