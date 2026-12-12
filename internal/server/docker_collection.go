package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/runs"
	"net/http"
	"slices"
	"strings"
)

type dockerBulkUpdater interface {
	UpdateMember(context.Context, string, string) (adapters.Reference, error)
}
type dockerCollection interface {
	LifecycleCollection(context.Context, string) ([]adapters.Container, error)
}

func dockerCollectionVerb(id string) string {
	return strings.TrimSuffix(strings.TrimPrefix(id, "docker.containers."), "_all")
}

type dockerRebuilder interface {
	RebuildCandidates(context.Context, string) ([]adapters.Container, error)
	RebuildMember(context.Context, string, string, string) (adapters.Reference, error)
}

var errDockerProviderScope = errors.New("network provider outside token scope")

func (s *Server) dockerCollectionRows(ctx context.Context, op operation, keys []string) ([]adapters.Container, error) {
	if op.a.ID == "docker.containers.rebuild_all" {
		d, ok := s.Docker.(dockerRebuilder)
		if !ok {
			return nil, errDockerManagement
		}
		rows := []adapters.Container{}
		for _, key := range keys {
			members, err := d.RebuildCandidates(ctx, key)
			if err != nil {
				return nil, err
			}
			if key != "*" && (len(members) != 1 || members[0].ID != key) {
				return nil, errDockerManagement
			}
			for _, member := range members {
				if !op.a.ValidScope(member.ID) || member.Version == "" || !permitted(op.sub, op.a, []string{member.ID}) {
					return nil, errDockerProviderScope
				}
				if member.NetworkProvider != "" && (!op.a.ValidScope(member.NetworkProvider) || !permitted(op.sub, op.a, []string{member.NetworkProvider})) {
					return nil, errDockerProviderScope
				}
			}
			rows = append(rows, members...)
		}
		return rows, nil
	}
	d, ok := s.Docker.(dockerCollection)
	if !ok {
		return nil, errDockerManagement
	}
	return d.LifecycleCollection(ctx, dockerCollectionVerb(op.a.ID))
}

func (s *Server) dockerCollectionVersion(ctx context.Context, op operation, key string, before map[string]adapters.Container) (string, error) {
	rows, e := s.dockerCollectionRows(ctx, op, []string{key})
	if e != nil {
		return "", e
	}
	for _, row := range rows {
		if before != nil {
			before[row.ID] = row
		}
		if op.a.ID == "docker.containers.rebuild_all" {
			op.versions[row.ID] = row.Version
		}
	}
	if key != "*" {
		return rows[0].Version, nil
	}
	b, e := json.Marshal(rows)
	return disk.Hash(b), e
}
func (s *Server) executeDockerCollection(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run, before map[string]adapters.Container) {
	// Bind one exact member grant only after checking the full selected set.
	verb := dockerCollectionVerb(op.a.ID)
	rows, e := s.dockerCollectionRows(ctx, op, op.targets)
	same := e == nil && len(rows) == len(before)
	for _, row := range rows {
		if prior, exists := before[row.ID]; !exists || row.Version != prior.Version {
			same = false
			break
		}
	}
	if !same {
		rec.Status = "failed"
	} else {
		for _, row := range rows {
			// Another local controller can still change the container after preflight.
			result := runs.Result{Target: row.ID, Status: "failed"}
			if verb == "update" || verb == "rebuild" {
				var ref adapters.Reference
				var err error
				if verb == "rebuild" {
					keys := []string{row.ID}
					if row.NetworkProvider != "" {
						keys = append(keys, row.NetworkProvider)
					}
					ref, err = s.Docker.(dockerRebuilder).RebuildMember(adapters.WithGrant(ctx, op.a.ID, keys), row.ID, row.NetworkProvider, row.Version)
				} else {
					updater, ok := s.Docker.(dockerBulkUpdater)
					if !ok {
						internal(w)
						return
					}
					ref, err = updater.UpdateMember(adapters.WithGrant(ctx, op.a.ID, op.targets), row.ID, row.Version)
				}
				if err == nil && ref.Ref != "" {
					result.Status = "succeeded"
					result.Evidence = ref
				} else if !errors.Is(err, adapters.ErrNotApplied) {
					result.Status = "unknown"
				}
			} else if c, e := s.Docker.Inspect(ctx, row.ID); e == nil && c.ID == row.ID && c.Version == row.Version {
				change := s.Docker.Change(ctx, row.ID, verb)
				result = s.verify(ctx, row.ID, verb, row, change)
			}
			rec.Results = append(rec.Results, result)
			rec.Status = "running"
			if s.runs.Save(rec) != nil {
				internal(w)
				return
			}
		}
		rec.Status = runs.Final(rec.Results)
	}
	if s.runs.Save(rec) != nil {
		internal(w)
		return
	}
	actionReply(w, op.a, rec)
}

// Store provider IDs separately from write targets. Crash recovery can then
// report unknown writes only for the containers that might have been replaced.
func rebuildReceiptProviders(before map[string]adapters.Container) []string {
	var providers []string
	for _, row := range before {
		if row.NetworkProvider != "" && !slices.Contains(providers, row.NetworkProvider) {
			providers = append(providers, row.NetworkProvider)
		}
	}
	slices.Sort(providers)
	return providers
}

func permittedRun(sub auth.Subject, a catalog.Action, rec runs.Run) bool {
	return permittedQueueReceipt(sub, a, rec) && permitted(sub, a, rec.Targets) && (len(rec.NetworkProviders) == 0 || permitted(sub, a, rec.NetworkProviders))
}
