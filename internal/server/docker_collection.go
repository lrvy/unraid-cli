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

func (s *Server) dockerCollectionVersion(ctx context.Context, op operation, key string, before *[]adapters.Container) (string, error) {
	rows, e := s.dockerCollectionRows(ctx, op, []string{key})
	if e != nil {
		return "", e
	}
	if before != nil {
		*before = append(*before, rows...)
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if seen[row.ID] || row.ID == "" || row.Version == "" {
			return "", errDockerManagement
		}
		seen[row.ID] = true
		if op.a.ID == "docker.containers.rebuild_all" {
			op.versions[row.ID] = row.Version
		}
	}
	if key != "*" {
		if len(rows) == 0 {
			return "", errDockerManagement
		}
		return rows[0].Version, nil
	}
	b, e := json.Marshal(rows)
	return disk.Hash(b), e
}

// Update and rebuild pins cover deployment inputs, not just Engine inspect.
// Their native calls also enforce the pinned version at replacement time.
func (s *Server) currentDockerMember(ctx context.Context, op operation, row adapters.Container) bool {
	switch op.a.ID {
	case "docker.containers.update_all":
		if _, ok := s.Docker.(dockerBulkUpdater); !ok {
			return false
		}
		rows, err := s.dockerCollectionRows(ctx, op, op.targets)
		return err == nil && slices.Contains(rows, row)
	case "docker.containers.rebuild_all":
		rows, err := s.dockerCollectionRows(ctx, op, []string{row.ID})
		return err == nil && len(rows) == 1 && rows[0] == row
	default:
		c, err := s.Docker.Inspect(ctx, row.ID)
		return err == nil && c.ID == row.ID && c.Version == row.Version
	}
}

// Store provider IDs separately from write targets. Crash recovery can then
// report unknown writes only for the containers that might have been replaced.
func rebuildReceiptProviders(before []adapters.Container) []string {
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
	return permittedQueueReceipt(sub, a, rec) && permitted(sub, a, rec.Targets) &&
		(len(rec.Dependencies) == 0 || permitted(sub, a, rec.Dependencies)) &&
		(len(rec.Members) == 0 || permitted(sub, a, rec.Members)) && (len(rec.NetworkProviders) == 0 || permitted(sub, a, rec.NetworkProviders))
}
