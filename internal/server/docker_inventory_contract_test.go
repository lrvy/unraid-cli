package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/config"
)

const inventoryPath = "/workflows/docker.container/actions/list"

func grantHostInventory(f *fixture) {
	f.t.Helper()
	f.state.Tokens[0].Grants = []config.Grant{{Action: "docker.container.list", Targets: []string{"host"}}}
	f.save()
}

func TestDockerInventoryHost(t *testing.T) {
	f := setup(t)
	grantHostInventory(f)
	if err := f.docker.Change(t.Context(), second, "stop"); err != nil {
		t.Fatal(err)
	}
	paths := check(t, f.req("GET", "/openapi.json", f.admin, "", nil), 200)["paths"].(M)
	if paths[inventoryPath] == nil || paths[life+"actions/stop"] != nil {
		t.Fatal("host list grant must advertise inventory but not stop")
	}
	for _, input := range []M{{}, {"target": "host"}} {
		out := check(t, f.req("POST", inventoryPath, f.admin, "", M{"input": input}), 200)
		items, ok := out["items"].([]any)
		if !ok || len(items) != 2 {
			t.Fatalf("list(%v): want both containers, got %v", input, out)
		}
		states := map[string]string{}
		for _, item := range items {
			row := item.(M)
			for _, field := range []string{"name", "image", "status"} {
				if s, ok := row[field].(string); !ok || s == "" {
					t.Errorf("missing %s in inventory row %v", field, row)
				}
			}
			states[row["id"].(string)] = row["state"].(string)
		}
		if !reflect.DeepEqual(states, map[string]string{first: "running", second: "exited"}) {
			t.Errorf("list(%v): unexpected IDs or states: %v", input, states)
		}
	}
	check(t, f.req("POST", life+"plans", f.admin, "", M{"action": "stop", "input": M{"target": first}}), 403)
}

func TestDockerInventoryEngineReadback(t *testing.T) {
	var calls atomic.Int32
	d, _ := newGatewayDocker(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" || r.URL.RequestURI() != "/containers/json?all=true" {
			t.Errorf("unexpected Engine request: %s %s", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode([]M{
			{"Id": first, "Names": []string{"/web"}, "Image": "web:v2", "State": "running", "Status": "Up 3 hours"},
			{"Id": second, "Names": []string{"/db"}, "Image": "db:v1", "State": "exited", "Status": "Exited (0)"},
		})
	})
	f := setup(t)
	f.s.Docker = d
	grantHostInventory(f)
	check(t, f.req("POST", inventoryPath, f.admin, "", M{"input": M{"unexpected": true}}), 422)
	if calls.Load() != 0 {
		t.Fatal("invalid request reached Engine")
	}
	out := check(t, f.req("POST", inventoryPath, f.admin, "", M{"input": M{}}), 200)
	want := M{"items": []any{
		M{"id": first, "name": "web", "image": "web:v2", "state": "running", "status": "Up 3 hours"},
		M{"id": second, "name": "db", "image": "db:v1", "state": "exited", "status": "Exited (0)"},
	}}
	if calls.Load() != 1 || !reflect.DeepEqual(out, want) {
		t.Fatalf("Engine requests=%d; inventory=%v", calls.Load(), out)
	}
	t.Log("ledger-readback", "docker.container.list")
}

func TestDockerInventoryScopedDenialBeforeEngineIO(t *testing.T) {
	var requests atomic.Int32
	d, _ := newGatewayDocker(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected Engine request", http.StatusInternalServerError)
	})
	f := setup(t)
	f.s.Docker = d
	// Legacy action/target lists can name the action without granting host.
	f.state.Tokens[0].Actions = []string{"docker.container.list"}
	f.state.Tokens[0].Targets = []string{"container:" + first}
	f.save()
	paths := check(t, f.req("GET", "/openapi.json", f.admin, "", nil), 200)["paths"].(M)
	if paths[inventoryPath] != nil {
		t.Fatal("container-only grant discovered host inventory")
	}
	for _, input := range []M{{}, {"target": "host"}} {
		check(t, f.req("POST", inventoryPath, f.admin, "", M{"input": input}), 403)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("container-only grant made %d Engine requests", n)
	}
}

func TestDockerInventoryEmpty(t *testing.T) {
	f := setup(t)
	clear(f.docker.States)
	grantHostInventory(f)
	out := check(t, f.req("POST", inventoryPath, f.admin, "", M{"input": M{}}), 200)
	if !reflect.DeepEqual(out, M{"items": []any{}}) {
		t.Fatalf("want empty items array, got %v", out)
	}
}

func TestDockerInventoryMalformedEngineID(t *testing.T) {
	assertRejected := func(t *testing.T, f *fixture) {
		t.Helper()
		grantHostInventory(f)
		out := check(t, f.req("POST", inventoryPath, f.admin, "", M{"input": M{}}), 500)
		if _, partial := out["items"]; partial || out["code"] != "internal" {
			t.Fatalf("malformed inventory must fail closed, got %v", out)
		}
	}
	t.Run("fake", func(t *testing.T) {
		f := setup(t)
		f.docker.States["short"] = adapters.Container{ID: "short", State: "exited"}
		assertRejected(t, f)
	})
	for _, badID := range []any{"short", 123} {
		t.Run(fmt.Sprint("engine-", badID), func(t *testing.T) {
			d, _ := newGatewayDocker(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/containers/json" || r.URL.Query().Get("all") != "true" {
					t.Errorf("unexpected Engine request: %s %s", r.Method, r.URL)
				}
				json.NewEncoder(w).Encode([]M{{"Id": first}, {"Id": badID}})
			})
			f := setup(t)
			f.s.Docker = d
			assertRejected(t, f)
		})
	}
}
