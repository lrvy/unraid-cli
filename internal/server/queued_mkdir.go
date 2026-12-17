package server

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/runs"
)

const shareQueueStart = "shares.jobs.start"

const shareQueueEnqueue = "shares.jobs.enqueue"
const shareQueueUndo = "shares.jobs.undo"

func init() {
	runObservers[shareQueueUndo] = (*Server).observeQueuedMkdir
	runObservers[shareQueueStart] = (*Server).observeQueuedMkdir
	runObservers[shareQueueEnqueue] = (*Server).observeQueuedMkdir
}

func isQueuedMkdir(op operation) bool {
	return (catalog.ShareQueueDispatchAction(op.a.ID) || op.a.ID == shareQueueUndo) && op.input["operation"] == "mkdir"
}

// Every persisted result, including the initial intent before any native
// dispatch, identifies the additional operation grant needed for lookup.
func mkdirRunResults(rec runs.Run, status string, ref adapters.Reference) runs.Run {
	if ref.Values == nil {
		ref.Values = map[string]string{}
	}
	if original := mkdirReceiptValue(rec, "original_job"); original != "" {
		ref.Values["original_job"] = original
	} else if rec.Action == shareQueueEnqueue && status == "succeeded" {
		ref.Values["original_job"] = ref.Ref
	}
	ref.Values["operation"] = "mkdir"
	rec.Status = status
	rec.Results = make([]runs.Result, 0, len(rec.Targets))
	for _, target := range rec.Targets {
		rec.Results = append(rec.Results, runs.Result{Target: target, Status: status, Evidence: ref})
	}
	return rec
}

func mkdirReceiptValue(rec runs.Run, key string) string {
	if (!catalog.ShareQueueDispatchAction(rec.Action) && rec.Action != shareQueueUndo) || len(rec.Results) == 0 {
		return ""
	}
	switch ev := rec.Results[0].Evidence.(type) {
	case adapters.Reference:
		return ev.Values[key]
	case M:
		v, _ := ev["values"].(M)
		value, _ := v[key].(string)
		return value
	}
	return ""
}

func isQueuedMkdirReceipt(rec runs.Run) bool {
	return mkdirReceiptValue(rec, "operation") == "mkdir"
}

func permittedQueueReceipt(sub auth.Subject, a catalog.Action, rec runs.Run) bool {
	if !isQueuedMkdirReceipt(rec) {
		return true
	}
	for _, target := range rec.Targets {
		if name, ok := strings.CutPrefix(target, "share:"); ok {
			return permittedShareQueueOperation(sub, a, M{"operation": "mkdir", "share": name})
		}
	}
	return false
}

func (s *Server) mkdirRequest(ctx context.Context, op operation, rec runs.Run) (context.Context, adapters.ShareQueueDispatch, error) {
	r := shareDispatch(op)
	ctx = adapters.WithShareQueueDirectoryGrant(adapters.WithGrant(ctx, op.a.ID, op.targets), r.Share)
	r.RunID = rec.ID
	var err error
	r.StateDir, err = filepath.Abs(s.Dir)
	return ctx, r, err
}

func (s *Server) executeQueuedMkdir(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	ctx, req, err := s.mkdirRequest(ctx, op, rec)
	if err != nil {
		internal(w)
		return
	}
	v, ok := strings.CutPrefix(op.versions["host"], s.Backend+":")
	if !ok || v == "" || op.versions["host"] != op.versions["share:"+req.Share] {
		s.replyMkdir(w, op, rec, "failed", adapters.Reference{})
		return
	}
	req.ExpectedVersion = v
	ref, err := s.Shares.DispatchQueue(ctx, op.a.ID, req)
	status := "unknown"
	if err == nil && verifiedQueueMkdirResult(op.a.ID, ref, req.Job) {
		status = "succeeded"
	} else if ref.Values["state"] == "running" {
		status, ref = mkdirRecoveryResult(op.a.ID, "running", ref, err, req.Job)
	} else if errors.Is(err, adapters.ErrNotApplied) {
		status = "failed"
	}
	if status != "succeeded" && status != "running" {
		ref = adapters.Reference{}
	}
	s.replyMkdir(w, op, rec, status, ref)
}

func (s *Server) replyMkdir(w http.ResponseWriter, op operation, rec runs.Run, status string, ref adapters.Reference) {
	rec = mkdirRunResults(rec, status, ref)
	if s.runs.Save(rec) != nil {
		internal(w)
		return
	}
	actionReply(w, op.a, rec)
}

type mkdirRecovery interface {
	ObserveQueuedMkdir(ctx context.Context, state, run, action string) (string, adapters.Reference, error)
	ResumeQueuedMkdir(ctx context.Context, action string, req adapters.ShareQueueDispatch) (string, adapters.Reference, error)
}

func (s *Server) observeQueuedMkdir(ctx context.Context, rec runs.Run) (runs.Run, error) {
	if !isQueuedMkdirReceipt(rec) {
		return rec, nil
	}
	native, ok := s.Shares.(mkdirRecovery)
	state, err := filepath.Abs(s.Dir)
	if !ok || err != nil {
		return rec, nil
	}
	ctx = adapters.WithGrant(ctx, rec.Action, rec.Targets)
	for _, target := range rec.Targets {
		if share, ok := strings.CutPrefix(target, "share:"); ok {
			ctx = adapters.WithShareQueueDirectoryGrant(ctx, share)
		}
	}
	status, ref, err := native.ObserveQueuedMkdir(ctx, state, rec.ID, rec.Action)
	status, ref = mkdirRecoveryResult(rec.Action, status, ref, err, mkdirReceiptValue(rec, "original_job"))
	return mkdirRunResults(rec, status, ref), nil
}

// On a duplicate POST the request hash and both current grants have already
// been verified. Take the same cross-process lease as the original executor.
// Passive GET callers only run the observer above.
func (s *Server) replayQueuedMkdir(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) bool {
	if !isQueuedMkdir(op) || !isQueuedMkdirReceipt(rec) || !observeRun(rec) {
		return false
	}
	native, ok := s.Shares.(mkdirRecovery)
	if !ok {
		return false
	}
	lease, err := s.runs.TryLease(rec.ID)
	if err != nil {
		internal(w)
		return true
	}
	if lease == nil {
		actionReply(w, op.a, rec)
		return true
	}
	defer lease.Close()
	rec, err = s.runs.Get(rec.ID)
	if err != nil || validatedOutput(op.a, rec) == nil {
		internal(w)
		return true
	}
	if !observeRun(rec) {
		actionReply(w, op.a, rec)
		return true
	}
	ctx, req, err := s.mkdirRequest(ctx, op, rec)
	if err != nil {
		internal(w)
		return true
	}
	status, ref, err := native.ResumeQueuedMkdir(ctx, op.a.ID, req)
	status, ref = mkdirRecoveryResult(op.a.ID, status, ref, err, req.Job)
	s.replyMkdir(w, op, rec, status, ref)
	return true
}

func mkdirRecoveryResult(action, status string, ref adapters.Reference, err error, job string) (string, adapters.Reference) {
	if err == nil {
		switch status {
		case "succeeded":
			if verifiedQueueMkdirResult(action, ref, job) {
				return status, ref
			}
		case "failed":
			return status, adapters.Reference{}
		case "running":
			if action == shareQueueStart && mkdirQueueDigest.MatchString(job) && ref.Ref == job && ref.Values["job"] == job && ref.Values["state"] == "running" && mkdirQueueDigest.MatchString(ref.Values["generation"]) {
				return status, ref
			}
		}
	}
	return "unknown", adapters.Reference{}
}
