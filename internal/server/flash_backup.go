package server

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/artifacts"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/runs"
)

func init() { runObservers[adapters.FlashBackupCreate] = (*Server).observeFlash }
func flashEvidence(m artifacts.FlashArchive) adapters.Reference {
	return adapters.Reference{Ref: m.ID, ExpiresAt: &m.Expires, Values: map[string]string{"size_bytes": strconv.FormatInt(m.Size, 10), "sha256": m.SHA256}}
}
func flashResult(rec runs.Run, status string, ev any) runs.Run {
	rec.Status = status
	rec.Results = []runs.Result{{Target: "host", Status: status, Evidence: ev}}
	return rec
}
func (s *Server) observeFlash(ctx context.Context, rec runs.Run) (runs.Run, error) {
	if len(rec.Results) == 1 {
		if fields, ok := rec.Results[0].Evidence.(M); ok {
			id, _ := fields["ref"].(string)
			if m, e := s.artifacts.GetFlash(id); e == nil && m.RunID == rec.ID && m.Owner == rec.Owner && m.SourceAction == rec.Action {
				return flashResult(rec, "succeeded", flashEvidence(m)), nil
			}
		}
	}
	return flashResult(rec, "unknown", nil), nil
}
func (s *Server) flashMeta(op operation, source, filename string) artifacts.FlashArchive {
	return artifacts.FlashArchive{Meta: artifacts.Meta{ID: disk.ID(), Owner: op.sub.ID, Target: "host", Action: adapters.FlashBackupDownload, Filename: filename}, SourceAction: source}
}

// The request lease stays with the producer until the final receipt is
// persisted. Independent requests can continue during a multi-gigabyte backup.
func (s *Server) launchFlash(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run, lease *os.File) {
	ctx = adapters.WithGrant(ctx, op.a.ID, op.targets)
	level := 6
	if v, ok := op.input["compression"].(float64); ok {
		level = int(v)
	}
	m := s.flashMeta(op, op.a.ID, "unraid-boot-backup-"+s.Now().UTC().Format("20060102-1504")+".zip")
	m.RunID = rec.ID
	version := strings.TrimPrefix(op.versions["host"], s.Backend+":")
	initial := make(chan runs.Run, 1)
	// Once the first receipt is handed off, the producer owns the job timer.
	jobCtx, cancel := jobContext(ctx)
	var producer sync.WaitGroup
	producer.Go(func() {
		defer cancel()
		defer lease.Close()
		started := false
		finished, err := s.artifacts.PublishFlash(jobCtx, m, s.Now, s.TTL, func(job context.Context, dst io.Writer) error {
			return s.Storage.FlashBackup(job, version, level, dst, func() error {
				active := flashResult(rec, "running", M{"ref": m.ID})
				if err := s.runs.Save(active); err != nil {
					return err
				}
				started = true
				initial <- active
				return nil
			})
		})
		end := flashResult(rec, "failed", nil)
		if err == nil {
			end = flashResult(rec, "succeeded", flashEvidence(finished))
		}
		if s.runs.Save(end) != nil {
			end = runs.Run{}
		}
		if !started {
			initial <- end
		}
	})
	var r runs.Run
	select {
	case r = <-initial:
	case <-ctx.Done():
	}
	if err := ctx.Err(); err != nil {
		cancel()
		producer.Wait()
		fail(w, http.StatusRequestTimeout, "canceled", err.Error())
		return
	}
	if r.ID == "" {
		internal(w)
		return
	}
	actionReply(w, op.a, r)
}
func (s *Server) authorizedFlash(w http.ResponseWriter, r *http.Request, id string) (artifacts.FlashArchive, bool) {
	m, e := s.artifacts.GetFlash(id)
	if e != nil {
		lookupError(w, e)
		return m, false
	}
	if m.Owner != auth.From(r.Context()).ID {
		denied(w)
		return m, false
	}
	if !scope(w, r, adapters.FlashBackupDownload, "host") {
		return m, false
	}
	if m.SourceAction != adapters.FlashBackupDownload && m.SourceAction != adapters.FlashBackupCreate {
		denied(w)
		return m, false
	}
	if m.SourceAction == adapters.FlashBackupCreate && !scope(w, r, m.SourceAction, "host") {
		return m, false
	}
	if !s.Now().Before(m.Expires) {
		s.artifacts.RemoveExpiredFlash(id, s.Now())
		fail(w, 410, "expired", "backup expired")
		return m, false
	}
	return m, true
}
func (s *Server) readFlash(w http.ResponseWriter, r *http.Request, op operation) {
	var m artifacts.FlashArchive
	if id, ok := op.input["backup_ref"].(string); ok {
		m, ok = s.authorizedFlash(w, r, id)
		if !ok {
			return
		}
	} else {
		name := op.input["filename"].(string)
		ctx := adapters.WithGrant(r.Context(), op.a.ID, op.targets)
		var err error
		m, err = s.artifacts.PublishFlash(ctx, s.flashMeta(op, op.a.ID, name), s.Now, s.TTL, func(ctx context.Context, dst io.Writer) error { return s.Storage.SavedFlash(ctx, name, dst) })
		if err != nil {
			switch {
			case errors.Is(err, os.ErrNotExist):
				fail(w, 404, "not_found", "saved backup not found")
			case errors.Is(err, artifacts.ErrFlashBusy):
				fail(w, 409, "busy", "another backup is being published")
			case errors.Is(err, artifacts.ErrFlashLimit):
				fail(w, 413, "size_limit", "archive storage limit reached")
			default:
				fail(w, 502, "backup_unavailable", "cannot verify native ZIP")
			}
			return
		}
	}
	actionReply(w, op.a, M{"id": m.ID, "filename": m.Filename, "expires": m.Expires, "size_bytes": m.Size, "sha256": m.SHA256})
}
func (s *Server) serveFlashBytes(w http.ResponseWriter, r *http.Request) {
	m, ok := s.authorizedFlash(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	f, e := s.artifacts.OpenFlash(m)
	if e != nil {
		fail(w, 502, "backup_unavailable", "saved archive unavailable")
		return
	}
	defer f.Close()
	digest, e := hex.DecodeString(m.SHA256)
	if e != nil || len(digest) != 32 {
		fail(w, 502, "backup_unavailable", "saved archive digest unavailable")
		return
	}
	w.Header().Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(digest)+":")
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Length", strconv.FormatInt(m.Size, 10))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": m.Filename}))
	_, _ = io.Copy(w, f)
}
