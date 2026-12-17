package server

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

type rebuildEngine struct {
	*adapters.FakeDocker
	rows            []adapters.Container
	queries, writes []string
}

func (d *rebuildEngine) RebuildCandidates(_ context.Context, key string) ([]adapters.Container, error) {
	d.queries = append(d.queries, key)
	if key == "*" {
		return slices.Clone(d.rows), nil
	}
	for _, row := range d.rows {
		if row.ID == key {
			return []adapters.Container{row}, nil
		}
	}
	return nil, adapters.ErrNotApplied
}

func (d *rebuildEngine) RebuildMember(_ context.Context, id, provider, version string) (adapters.Reference, error) {
	for _, row := range d.rows {
		if id == row.ID && provider == row.NetworkProvider && version == row.Version {
			d.writes = append(d.writes, id)
			return adapters.Reference{Ref: strings.Repeat("e", 64)}, nil
		}
	}
	return adapters.Reference{}, adapters.ErrNotApplied
}

func TestDockerRebuildAuthorizationAndReplay(t *testing.T) {
	const action = "docker.containers.rebuild_all"
	provider := strings.Repeat("c", 64)
	engine := &rebuildEngine{FakeDocker: &adapters.FakeDocker{}, rows: []adapters.Container{
		{ID: first, Version: "v1", State: "running", NetworkProvider: provider},
		{ID: second, Version: "v2", State: "exited"},
	}}
	h := newDockerGatewayHarness(t, engine, first)
	input := M{"targets": []any{first}}
	h.deny(action, M{})
	h.deny(action, M{"targets": []any{first, second}})
	if len(engine.queries) != 0 {
		t.Fatal("denial enumerated container IDs")
	}
	plan, apply, verb := gatewayDockerPaths(action)
	check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": input}), 403)
	if !slices.Equal(engine.queries, []string{first}) || len(engine.writes) != 0 {
		t.Fatal("provider denial escaped requested targets")
	}
	h.state.Tokens[0].Targets = []string{first, provider}
	h.save()
	p := check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": input}), 200)
	body := M{"plan": p["id"], "input": input}
	engine.rows[0].Version = "changed-provider"
	check(t, h.req("POST", apply, h.admin, "stale", body), 409)
	if len(engine.writes) != 0 {
		t.Fatal("stale provider reached dispatch")
	}
	engine.rows[0].Version = "v1"
	got := h.apply(action, input, "scope-rebuild", first, strings.Repeat("e", 64))
	doc := check(t, h.req("GET", "/openapi.json", h.admin, "", nil), 200)
	generic := publishedSchema(t, doc["components"].(M)["schemas"].(M)["Run"])
	submission := publishedSchema(t, doc["paths"].(M)[apply].(M)["post"].(M)["x-action"].(M)["output_schema"])
	if !reflect.DeepEqual(got["network_providers"], []any{provider}) || !generic.Valid(got) || !submission.Valid(got) {
		t.Fatal("scoped rebuild does not match both advertised receipt schemas")
	}
	malformed := maps.Clone(got)
	malformed["results"] = []any{M{"target": first, "status": "succeeded", "evidence": M{"not_a_ref": true}}}
	if generic.Valid(malformed) || submission.Valid(malformed) {
		t.Fatal("untyped rebuild evidence was accepted")
	}
	if slices.Contains(engine.queries, "*") || slices.Contains(engine.queries, second) || !slices.Equal(engine.writes, []string{first}) {
		t.Fatal("scoped apply disclosed or repeated unrelated work")
	}
	h.state.Tokens[0].Targets = []string{first}
	h.save()
	check(t, h.req("GET", "/runs/by-request/scope-rebuild", h.admin, "", nil), 403)
	check(t, h.req("POST", apply, h.admin, "scope-rebuild", body), 403)
	h.state.Tokens[0].Targets = []string{provider}
	h.save()
	check(t, h.req("GET", "/runs/"+got["id"].(string), h.admin, "", nil), 403)
	h.state.Tokens[0].Targets = nil
	h.save()
	global := check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": M{}}), 200)
	versions := global["versions"].(M)
	if versions[first] != "v1" || versions[second] != "v2" || versions["*"] == "" {
		t.Fatal("unrestricted preflight omitted per-ID versions", versions)
	}
	engine.rows = engine.rows[:1]
	check(t, h.req("POST", apply, h.admin, "global-stale", M{"plan": global["id"], "input": M{}}), 409)
	if !reflect.DeepEqual(engine.writes, []string{first}) {
		t.Fatal("membership drift caused a side effect")
	}
}
