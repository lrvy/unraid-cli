package server

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/backends"
	"github.com/lrvy/unraid-cli/internal/backends/graphql"
	"github.com/lrvy/unraid-cli/internal/capabilities"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

// The fixture probe runs on demand; tests change its observations only between
// completed requests. No host probes or GraphQL transport are needed.
func backendFixture(t *testing.T) (*fixture, map[string]capabilities.Fact) {
	t.Helper()
	f := setup(t)
	facts := capabilities.Simulated()
	f.s.registry = capabilities.New(time.Hour, func(context.Context) map[string]capabilities.Fact { return facts })
	f.s.resolver = backends.NewResolver(backends.LocalBackend{Adapters: f.s.Adapters}, new(graphql.GraphQLBackend))
	return f, facts
}

func TestGraphQLRequiredUnavailable(t *testing.T) {
	f, _ := backendFixture(t)
	// The published system.info.get is auto. Exercise the same read handler
	// with a required backend without mutating the shared production catalog.
	a, ok := catalog.Find("system.info", "get")
	if !ok {
		t.Fatal("system.info.get not registered")
	}
	a.Backend = "graphql"
	w := httptest.NewRecorder()
	f.s.read(w, httptest.NewRequest("POST", "/", nil), operation{a: a, targets: []string{"host"}})
	got := check(t, w, 422)
	if got["code"] != "capability_unavailable" || !reflect.DeepEqual(got["missing"], []any{"graphql"}) {
		t.Fatalf("unexpected refusal: %v", got)
	}
}

func TestBackendReadSelection(t *testing.T) {
	f, facts := backendFixture(t)
	body := M{"input": M{}}
	path := "/workflows/system.info/actions/get"
	got := check(t, f.req("POST", path, f.reader, "", body), 200)
	if got["hostname"] != "mock" || got["version"] != f.s.Version {
		t.Fatalf("auto did not read local host info: %v", got)
	}
	facts["graphql"] = capabilities.Fact{Reachable: true}
	f.s.registry.Refresh(t.Context())
	got = check(t, f.req("POST", path, f.reader, "", body), 422)
	if got["code"] != "capability_unavailable" || !reflect.DeepEqual(got["missing"], []any{"graphql"}) {
		t.Fatalf("reachable but rejected probe should not fall back: %v", got)
	}
	facts["graphql"] = capabilities.Fact{Reachable: true, Available: true, Version: graphql.VerifiedVersion}
	f.s.registry.Refresh(t.Context())
	got = check(t, f.req("POST", "/workflows/docker.inspect/actions/get", f.reader, "", M{"input": M{"target": first}}), 200)
	if got["id"] != first || got["state"] != "running" || f.docker.Inspections != 1 {
		t.Fatalf("inspect did not use the local Engine: %v", got)
	}
}

func TestPlanBindingJSON(t *testing.T) {
	f, facts := backendFixture(t)
	input := M{"target": first}
	plan := check(t, f.req("POST", life+"plans", f.admin, "", M{"action": "stop", "input": input}), 200)
	id := plan["id"].(string)
	path := filepath.Join(f.dir, "plans", disk.Hash([]byte(id))+".json")
	var stored M
	if err := disk.Load(path, &stored); err != nil {
		t.Fatal(err)
	}
	for _, doc := range []M{plan, stored} {
		if doc["backend"] != "local" || doc["native_version"] != facts["local"].Version || !reflect.DeepEqual(doc["capability_versions"], M{capabilities.Docker: facts[capabilities.Docker].Version}) {
			t.Fatalf("missing pin in plan JSON: %v", doc)
		}
	}
	// A plan file from before backend pinning is intentionally unsupported:
	// it is rejected before dispatch rather than silently treated as local.
	for _, k := range []string{"backend", "native_version", "capability_versions"} {
		delete(stored, k)
	}
	if err := disk.Save(path, stored); err != nil {
		t.Fatal(err)
	}
	f.restart()
	got := check(t, f.call("stop", id, "legacy", input), 422)
	if got["code"] != "backend_changed" || len(f.docker.Calls) != 0 {
		t.Fatalf("unbound legacy plan was not refused: %v", got)
	}
}

// No production write currently has two implementations. Model replacement of
// the installed backend without editing the persisted pin or issuing a write.
type replacementBackend struct{ backends.LocalBackend }

func (replacementBackend) Name() string { return "replacement" }

func TestExecuteRefusesBindingDrift(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"missing socket", "capability_unavailable"},
		{"replacement backend", "backend_changed"},
		{"new boot", "native_version_changed"},
		{"replaced socket", "native_version_changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, facts := backendFixture(t)
			input := M{"target": first}
			id := f.plan("stop", input)
			switch tc.name {
			case "missing socket":
				delete(facts, capabilities.Docker)
			case "replacement backend":
				facts["replacement"] = facts["local"]
				f.s.resolver = backends.NewResolver(replacementBackend{Adapters: f.s.Adapters}, nil)
			case "new boot":
				facts["local"] = capabilities.Fact{Available: true, Version: "next-boot"}
			case "replaced socket":
				facts[capabilities.Docker] = capabilities.Fact{Available: true, Version: "next-socket"}
			}
			got := check(t, f.call("stop", id, "drift", input), 422)
			if got["code"] != tc.code || tc.code == "capability_unavailable" && !reflect.DeepEqual(got["missing"], []any{capabilities.Docker}) {
				t.Fatalf("wrong refusal: %v", got)
			}
			if f.docker.Inspections != 1 || len(f.docker.Calls) != 0 {
				t.Fatal("binding refusal reached target adapter after preflight")
			}
			check(t, f.req("GET", "/runs/by-request/drift", f.admin, "", nil), 404)
		})
	}
}
