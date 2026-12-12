package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/runs"
)

func init() {
	for _, a := range []string{"software.os_update.apply", "software.os_rollback"} {
		runObservers[a] = (*Server).reconcileSoftware
	}
}
func (s *Server) reconcileSoftware(ctx context.Context, r runs.Run) (runs.Run, error) {
	if len(r.Results) != 1 || r.Results[0].Target != "host" {
		return r, nil
	}
	data, _ := r.Results[0].Evidence.(M)
	ref, _ := data["ref"].(string)
	if ref == "" {
		return r, nil
	}
	ok, e := s.Software.OSVerify(ctx, ref)
	if e != nil {
		r.Status = "unknown"
	} else if ok {
		r.Status = "succeeded"
	} else {
		return r, nil
	}
	r.Results[0].Status = r.Status
	return r, nil
}
func (s *Server) softwareInventory(ctx context.Context, id string) (adapters.PluginInventory, error) {
	out, e := s.Software.PluginInventory(ctx, id)
	if e != nil {
		return out, e
	}
	if len(out.Items) != len(out.Versions) {
		return adapters.PluginInventory{}, errors.New("plugin registration mismatch")
	}
	if id != "" {
		for key := range out.Versions {
			if key != id {
				return adapters.PluginInventory{}, errors.New("plugin scope mismatch")
			}
		}
	}
	seen := map[string]bool{}
	for _, name := range out.Items {
		if (id != "" && id != name) || out.Versions[name] == "" || seen[name] {
			return adapters.PluginInventory{}, errors.New("plugin scope mismatch")
		}
		seen[name] = true
	}
	return out, nil
}
func (s *Server) changeSelectedPlugins(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	for _, key := range op.targets {
		ref, e := s.Software.ChangePlugin(adapters.WithGrant(ctx, op.a.ID, []string{key}), op.a.ID, strings.TrimPrefix(key, "plugin:"), "")
		r := runs.Result{Target: key, Status: "unknown"}
		if e == nil && ref.Ref != "" {
			r.Status, r.Evidence = "succeeded", ref
		} else if errors.Is(e, adapters.ErrNotApplied) {
			r.Status = "failed"
		}
		rec.Results = append(rec.Results, r)
		rec.Status = "running"
		if len(rec.Results) == len(op.targets) {
			rec.Status = runs.Final(rec.Results)
		}
		if e = s.runs.Save(rec); e != nil {
			internal(w)
			return
		}
	}
	actionReply(w, op.a, rec)
}

// A prepared_request is the caller's idempotency key. Look up exactly that
// subject's private record, including after an agent restart.
func (s *Server) osPreparedRelease(op operation) ([]adapters.PreparedOSRelease, error) {
	request, ok := op.input["prepared_request"].(string)
	if !ok {
		return nil, nil
	}
	id := runs.ID(op.sub.ID, request)
	rec, err := s.runs.Get(id)
	if err != nil || rec.ID != id || rec.RequestID != request || rec.Owner != op.sub.ID || rec.Action != catalog.OSPrepare ||
		rec.Status != "succeeded" || !slices.Equal(rec.Targets, []string{"host"}) || len(rec.Results) != 1 {
		return nil, adapters.ErrNotApplied
	}
	row := rec.Results[0]
	data, ok := row.Evidence.(M)
	if row.Target != "host" || row.Status != "succeeded" || !ok || !catalog.OSPrepareEvidence().Valid(data) {
		return nil, adapters.ErrNotApplied
	}
	values := data["values"].(M)
	release := adapters.PreparedOSRelease{RequestID: request, Version: values["version"].(string), ReleaseSHA256: values["release_sha256"].(string), PluginSHA256: values["plugin_sha256"].(string)}
	if data["ref"] != "os-release-plg:"+release.Version+":"+release.PluginSHA256 {
		return nil, adapters.ErrNotApplied
	}
	// Both documented prepare forms identify the archive by its SHA-256.
	for _, input := range []M{{"sha256": release.ReleaseSHA256}, {"sha256": release.ReleaseSHA256, "version": release.Version}} {
		b, _ := json.Marshal(input)
		if rec.InputHash == disk.Hash(b) {
			return []adapters.PreparedOSRelease{release}, nil
		}
	}
	return nil, adapters.ErrNotApplied
}

func (s *Server) osApplyVersion(ctx context.Context, op operation) (string, error) {
	selected, err := s.osPreparedRelease(op)
	if err != nil {
		return "", err
	}
	return s.Software.OSVersion(adapters.WithGrant(ctx, op.a.ID, op.targets), op.a.ID, selected...)
}

func (s *Server) executeOS(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	ctx = adapters.WithGrant(ctx, op.a.ID, op.targets)
	var intent adapters.Reference
	expected, ok := strings.CutPrefix(op.versions["host"], s.Backend+":")
	selected, e := s.osPreparedRelease(op)
	if e == nil && ok && expected != "" {
		intent, e = s.Software.OSIntent(ctx, op.a.ID, expected, selected...)
	}
	r := runs.Result{Target: "host", Status: "failed"}
	if e == nil && intent.Ref != "" {
		r.Evidence, r.Status = intent, "pending"
		rec.Results = []runs.Result{r}
		if e = s.runs.Save(rec); e != nil {
			internal(w)
			return
		}
		ref, err := s.Software.OSChange(ctx, op.a.ID, intent.Ref, selected...)
		switch {
		case errors.Is(err, adapters.ErrNotApplied):
			r.Status = "failed"
		case errors.Is(err, adapters.ErrOSRebootPending) && ref.Ref == adapters.StagedOSReference(intent.Ref):
			r.Evidence, r.Status = ref, "running"
		default:
			r.Status = "unknown"
		}
	}
	rec.Status, rec.Results = r.Status, []runs.Result{r}
	if e = s.runs.Save(rec); e != nil {
		internal(w)
		return
	}
	actionReply(w, op.a, rec)
}
