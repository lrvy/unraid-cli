package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/runs"
)

const managementUpdate = "network.management_access.update"
const managementConfirm = "network.management_access.confirm"

type managementAccess interface {
	ManagementVersion(context.Context) (string, error)
	StageManagement(ctx context.Context, owner, runID string, updates map[string]string, origin string) (adapters.ManagementStage, error)
	ConfirmManagement(ctx context.Context, owner, id, proof string) (adapters.Reference, error)
	ManagementStageStatus(ctx context.Context, owner, id string) (string, adapters.Reference, error)
}

func init() { runObservers[managementUpdate] = (*Server).reconcileManagement }

func (s *Server) managementVersion(ctx context.Context, op operation) (string, error) {
	n, ok := s.Network.(managementAccess)
	if !ok {
		return "", errors.New("management adapter unavailable")
	}
	if op.a.ID == managementConfirm {
		id := op.input["stage_id"].(string)
		rec, e := s.runs.Get(id)
		a, defined := actionID(managementUpdate)
		if !defined || e != nil || rec.Owner != op.sub.ID || rec.Action != managementUpdate || !permitted(op.sub, a, []string{"host"}) {
			return "", errors.New("management stage unavailable")
		}
		state, _, e := n.ManagementStageStatus(ctx, rec.Owner, id)
		if e != nil || state != "pending" {
			return "", errors.New("management stage no longer pending")
		}
	}
	return n.ManagementVersion(ctx)
}

func (s *Server) executeManagement(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	ctx = adapters.WithGrant(ctx, op.a.ID, op.targets)
	n, ok := s.Network.(managementAccess)
	if !ok {
		internal(w)
		return
	}
	rec.Status = "unknown"
	var evidence any
	var err error
	if op.a.ID == managementUpdate {
		settings := map[string]string{}
		for k, v := range op.input {
			if k != "target" && k != "public_origin" {
				settings[k] = v.(string)
			}
		}
		stage, e := n.StageManagement(ctx, rec.Owner, rec.ID, settings, op.input["public_origin"].(string))
		err = e
		if e == nil && stage.ID == rec.ID {
			rec.Status = "pending"
			evidence = M{"ref": stage.ID, "verification_url": stage.URL, "expires_at": stage.ExpiresAt, "configuration_saved": true, "service_listening": true, "client_confirmed": false}
		}
	} else {
		proof, found := s.vault.take(op.input["credential_ref"].(string), rec.Owner, op.a.ID, "host", s.Now())
		if !found {
			err = adapters.ErrNotApplied
		} else {
			var ref adapters.Reference
			ref, err = n.ConfirmManagement(ctx, rec.Owner, op.input["stage_id"].(string), proof)
			if err == nil && ref.Ref != "" {
				rec.Status = "succeeded"
				evidence = ref
			}
		}
	}
	if errors.Is(err, adapters.ErrNotApplied) {
		rec.Status = "failed"
	}
	rec.Results = []runs.Result{{Target: "host", Status: rec.Status, Evidence: evidence}}
	if s.runs.Save(rec) != nil {
		internal(w)
		return
	}
	actionReply(w, op.a, rec)
}

func (s *Server) reconcileManagement(ctx context.Context, rec runs.Run) (runs.Run, error) {
	n, ok := s.Network.(managementAccess)
	if !ok {
		return rec, nil
	}
	state, ref, err := n.ManagementStageStatus(ctx, rec.Owner, rec.ID)
	if err != nil {
		return rec, nil
	}
	var evidence any
	switch state {
	case "confirmed", "succeeded":
		if ref.Ref == "" {
			return rec, nil
		}
		rec.Status = "succeeded"
		evidence = M{"ref": rec.ID, "configuration_saved": true, "service_listening": true, "client_confirmed": true}
	case "rolled_back", "failed":
		rec.Status = "failed"
		evidence = M{"ref": rec.ID, "client_confirmed": false}
	case "pending":
		// A replay while the confirmation page is active returns its original URL.
		if rec.Status == "pending" && len(rec.Results) == 1 {
			return rec, nil
		}
		rec.Status = "pending"
		e := M{"ref": rec.ID, "configuration_saved": true, "service_listening": true, "client_confirmed": false}
		if ref.Ref != "" {
			e["verification_url"] = ref.Ref
		}
		if ref.ExpiresAt != nil {
			e["expires_at"] = ref.ExpiresAt
		}
		evidence = e
	default:
		rec.Status = "unknown"
	}
	rec.Results = []runs.Result{{Target: "host", Status: rec.Status, Evidence: evidence}}
	return rec, nil
}
