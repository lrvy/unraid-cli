package adapters

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const dockerRebuildAll = "docker.containers.rebuild_all"

// DockerMan also permits a namespace selector in ExtraParams. Interpret a
// single option as data. Reject combinations with arbitrary extra arguments.
var rebuildNetworkFlag = regexp.MustCompile(`^--(?:net|network)(?:=|[ \t]+)('[^']+'|"[^"]+"|[^"' \t]+)$`)

func rebuildNetworkOption(extra string) string {
	match := rebuildNetworkFlag.FindStringSubmatch(strings.TrimSpace(extra))
	if match == nil {
		return ""
	}
	value := match[1]
	if value[0] == '\'' || value[0] == '"' {
		value = value[1 : len(value)-1]
	}
	name, ok := strings.CutPrefix(value, "container:")
	if !ok || !dockerName.MatchString(name) {
		return ""
	}
	return name
}

func rebuildKeys(id, provider string) []string {
	if provider != "" {
		return []string{id, provider}
	}
	return []string{id}
}

// An Engine 404 distinguishes a removed provider from a daemon/transport
// failure. Inspecting a provider never requires pulling or starting an image.
func (d *Docker) networkProvider(ctx context.Context, key string) (id string, running bool, err error) {
	if !dockerName.MatchString(key) {
		return "", false, errTarget
	}
	response, err := d.engine(ctx, http.MethodGet, "/containers/"+url.PathEscape(key)+"/json", nil)
	if errors.Is(err, errEngineAbsent) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer response.Body.Close()
	var v struct {
		ID, Name string
		State    struct{ Status string }
	}
	if json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&v) != nil || !fullContainerID.MatchString(v.ID) ||
		(v.ID != key && v.Name != "/"+key) || v.State.Status == "" {
		return "", false, errTarget
	}
	return v.ID, v.State.Status == "running", nil
}

func (d *Docker) brokenNetwork(ctx context.Context, mode string) (bool, error) {
	key, shared := strings.CutPrefix(mode, "container:")
	if !shared {
		return false, nil
	}
	id, _, err := d.networkProvider(ctx, key)
	return id == "", err
}

func (d *Docker) resolveRebuildNetwork(ctx context.Context, s *deploySpec) error {
	var mode string
	if json.Unmarshal(s.Container.HostConfig["NetworkMode"], &mode) != nil {
		return errTarget
	}
	broken, err := d.brokenNetwork(ctx, mode)
	if err != nil || !broken {
		return errTarget
	}
	peer, shared := strings.CutPrefix(s.Template.Network, "container:")
	if !shared {
		return nil
	}
	s.rebuildPeer = peer
	id, running, err := d.networkProvider(ctx, peer)
	if err != nil || id == s.Container.ID || id != "" && s.Container.State.Status == "running" && !running {
		return errTarget
	}
	s.rebuildProvider = id
	if id == "" {
		s.Template.Network = "none"
		s.rebuildDetached = true
	} else {
		s.Template.Network = "container:" + id
	}
	return nil
}

func (d *Docker) verifyRebuild(ctx context.Context, s deploySpec, fresh deployedContainer, wasRunning bool) bool {
	var mode string
	state := "created"
	if wasRunning && !s.rebuildDetached {
		state = "running"
	}
	if fresh.State.Status != state || json.Unmarshal(fresh.HostConfig["NetworkMode"], &mode) != nil || mode != s.Template.Network {
		return false
	}
	if s.rebuildPeer != "" {
		id, _, err := d.networkProvider(ctx, s.rebuildPeer)
		if err != nil || id != s.rebuildProvider {
			return false
		}
	}
	return true
}

func (d *Docker) rebuildCandidate(ctx context.Context, id string) (Container, error) {
	spec, err := d.deployment(ctx, dockerRebuildAll, id)
	if err != nil {
		return Container{}, err
	}
	return Container{ID: id, State: spec.Container.State.Status, Version: spec.Version, NetworkProvider: spec.rebuildProvider}, nil
}

func (d *Docker) RebuildCandidates(ctx context.Context, key string) ([]Container, error) {
	if key != "*" {
		// A scoped plan may inspect only its requested container and network
		// provider. It must never enumerate the host's container collection.
		member, err := d.rebuildCandidate(ctx, key)
		if err != nil {
			return nil, err
		}
		return []Container{member}, nil
	}
	response, err := d.engine(ctx, http.MethodGet, "/containers/json?all=true", nil)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	var rows []struct {
		ID         string
		HostConfig struct{ NetworkMode string }
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 16<<20)).Decode(&rows); err != nil {
		return nil, err
	}
	out := []Container{}
	seen := map[string]bool{}
	for _, row := range rows {
		broken, err := d.brokenNetwork(ctx, row.HostConfig.NetworkMode)
		if err != nil {
			return nil, err
		}
		if !broken {
			continue
		}
		if !fullContainerID.MatchString(row.ID) || seen[row.ID] {
			return nil, errTarget
		}
		member, err := d.rebuildCandidate(ctx, row.ID)
		if err != nil {
			return nil, err
		}
		seen[row.ID] = true
		out = append(out, member)
	}
	slices.SortFunc(out, func(a, b Container) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func (d *Docker) RebuildMember(ctx context.Context, id, provider, version string) (Reference, error) {
	if authorize(ctx, dockerRebuildAll, rebuildKeys(id, provider)...) != nil {
		return Reference{}, ErrNotApplied
	}
	return d.applyDeployment(ctx, dockerRebuildAll, id, false, "", version)
}
