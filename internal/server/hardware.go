package server

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/capabilities"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/policy"
	"github.com/lrvy/unraid-cli/internal/runs"
)

func pinDiscovery(a catalog.Action, sub auth.Subject, snap capabilities.Snapshot, targets []string) (catalog.Action, bool) {
	p := policy.Policy{State: sub.State}
	workload := a.Input.Properties["target"]
	if targets != nil && !slices.ContainsFunc(targets, func(key string) bool { return workload.Valid(key) }) {
		return a, false
	}
	update, ok := catalog.Find("docker.container", "update")
	canRecreate := ok && p.Visible(sub.Token, update) && snap.Keys[capabilities.Docker].Available && snap.Keys[capabilities.Plugins].Available
	if targets != nil {
		// The Docker update grant must cover the same container as pinning.
		canRecreate = canRecreate && slices.ContainsFunc(targets, func(key string) bool {
			return update.ValidScope(key) && p.Allowed(sub.Token, update, key)
		}) && slices.ContainsFunc(targets, func(key string) bool {
			return strings.HasPrefix(key, "template:") && a.ValidScope(key)
		})
	}
	if !canRecreate {
		a.Input.Properties = maps.Clone(a.Input.Properties)
		delete(a.Input.Properties, "template")
		delete(a.Input.Properties, "recreate")
	}
	return a, true
}

func (s *Server) executeHardware(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	var observations map[string]map[string]any
	var err error
	if op.a.ID == "hardware.cpu.pinning.update" && op.input["recreate"] == true {
		version, ok := strings.CutPrefix(op.versions[op.targets[0]], s.Backend+":")
		if !ok || version == "" {
			err = adapters.ErrNotApplied
		} else {
			var ev map[string]any
			ev, err = s.Hardware.RecreatePinnedContainer(ctx, op.input, version)
			observations = make(map[string]map[string]any, len(op.targets))
			for _, key := range op.targets {
				observations[key] = ev
			}
		}
	} else if op.a.ID == "hardware.pci.vfio.update" && op.input["members"] != nil {
		observations, err = s.Hardware.ChangeVFIOGroup(ctx, op.input)
	} else {
		target := op.targets[0]
		var evidence map[string]any
		evidence, err = s.Hardware.ChangeHardware(ctx, op.a.ID, target, op.input)
		observations = map[string]map[string]any{target: evidence}
	}
	for _, target := range op.targets {
		evidence := observations[target]
		result := runs.Result{Target: target, Status: "unknown"}
		switch {
		case errors.Is(err, adapters.ErrNotApplied):
			result.Status = "failed"
		case err == nil && len(evidence) > 0 && evidence["reboot_required"] != true:
			result.Status = "succeeded"
		}
		if len(evidence) > 0 {
			result.Evidence = evidence
		}
		rec.Results = append(rec.Results, result)
	}
	rec.Status = runs.Final(rec.Results)
	if s.runs.Save(rec) != nil {
		internal(w)
		return
	}
	actionReply(w, op.a, rec)
}

func (s *Server) reconcileHardware(ctx context.Context, rec runs.Run) (runs.Run, error) {
	if len(rec.Results) == 0 || len(rec.Results) != len(rec.Targets) {
		return rec, nil
	}
	for i, row := range rec.Results {
		if row.Status != "unknown" || row.Target != rec.Targets[i] {
			continue
		}
		prior, ok := row.Evidence.(map[string]any)
		if !ok || prior["reboot_required"] != true {
			continue
		}
		ev, confirmed, err := s.Hardware.VerifyHardwareBoot(ctx, rec.Action, row.Target, prior)
		if err == nil && confirmed {
			rec.Results[i].Status = "succeeded"
			rec.Results[i].Evidence = ev
		}
	}
	rec.Status = runs.Final(rec.Results)
	return rec, nil
}

func init() {
	runObservers["hardware.pci.vfio.update"] = (*Server).reconcileHardware
	runObservers["hardware.cpu.isolation.update"] = (*Server).reconcileHardware
}

func hwReadings(data adapters.Fields, err error, reason string) (any, error) {
	if err != nil {
		return nil, err
	}
	result := map[string]any{"values": data.Values, "available": len(data.Values) > 0}
	if len(data.Values) == 0 {
		result["reason"] = reason
	}
	return result, nil
}
