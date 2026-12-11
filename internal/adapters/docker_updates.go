package adapters

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
)

// DockerMan exposes Update All for containers flagged by its update checker.
// Bind the cached remote digest and the template to each eligible container.
func (d *Docker) dockerUpdates(ctx context.Context) ([]Container, error) {
	b, exists, e := dockerFile(d.localPath("/var/lib/docker/unraid-update-status.json"))
	if e != nil || !exists {
		return nil, errTarget
	}
	var cache map[string]struct{ Local, Remote, Status string }
	if e = json.Unmarshal(b, &cache); e != nil {
		return nil, e
	}
	r, e := d.engine(ctx, http.MethodGet, "/containers/json?all=true", nil)
	if e != nil {
		return nil, e
	}
	defer r.Body.Close()
	var rows []struct {
		ID, Image string
		Names     []string
		Labels    map[string]string
	}
	if e = json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&rows); e != nil {
		return nil, e
	}
	out := []Container{}
	seen := map[string]bool{}
	for _, row := range rows {
		ref := row.Image
		if name := row.Labels[deploymentLabel]; name != "" {
			t, _, e := d.readUserTemplate(name)
			if e != nil {
				return nil, e
			}
			ref = t.Repository
		}
		if !strings.Contains(ref[strings.LastIndex(ref, "/")+1:], ":") {
			ref += ":latest"
		}
		st, ok := cache[ref]
		if !ok || st.Status != "false" || st.Local == st.Remote {
			continue
		}
		if !fullContainerID.MatchString(row.ID) || seen[row.ID] || !imageID.MatchString(st.Remote) {
			return nil, errTarget
		}
		seen[row.ID] = true
		spec, e := d.deployment(ctx, "docker.container.update_image", row.ID)
		if e != nil {
			return nil, e
		}
		if spec.Image.ID == spec.Container.Image && matchesDigest(spec.Image, st.Remote) {
			continue
		}
		if spec.Template.Repository != ref {
			return nil, errTarget
		}
		out = append(out, Container{ID: row.ID, State: spec.Container.State.Status, Version: hash(spec.Version + ":" + st.Remote)})
	}
	slices.SortFunc(out, func(a, b Container) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}
func (d *Docker) UpdateMember(ctx context.Context, id, version string) (Reference, error) {
	if authorize(ctx, "docker.containers.update_all", "*") != nil {
		return Reference{}, ErrNotApplied
	}
	b, present, e := dockerFile(d.localPath("/var/lib/docker/unraid-update-status.json"))
	if e != nil || !present {
		return Reference{}, ErrNotApplied
	}
	var cache map[string]struct{ Remote, Status string }
	if e = json.Unmarshal(b, &cache); e != nil {
		return Reference{}, ErrNotApplied
	}
	spec, e := d.deployment(ctx, "docker.container.update_image", id)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	st := cache[spec.Template.Repository]
	if st.Status != "false" || !imageID.MatchString(st.Remote) || version != hash(spec.Version+":"+st.Remote) {
		return Reference{}, ErrNotApplied
	}
	return d.applyDeployment(ctx, "docker.container.update_image", id, false, st.Remote, spec.Version)
}
func matchesDigest(v DockerImage, digest string) bool {
	for _, s := range v.Digests {
		if strings.HasSuffix(s, "@"+digest) {
			return true
		}
	}
	return false
}
