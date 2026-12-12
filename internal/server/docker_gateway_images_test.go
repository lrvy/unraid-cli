package server

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func TestDockerGatewayImagePull(t *testing.T) {
	const action = "docker.image.pull"
	const repo = "registry.test/team/tool"
	const ref = repo + ":stable"
	image, manifest := "sha256:"+first, "sha256:"+second
	for _, tc := range []struct {
		name, inspectedRepo string
	}{
		{"matching_digest", repo},
		{"digest_belongs_to_different_repository", "registry.test/team/other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var absent, pulls, inspected atomic.Int32
			d, _ := newGatewayDocker(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == "GET" && r.URL.Path == "/images/"+ref+"/json":
					if pulls.Load() == 0 {
						absent.Add(1)
						http.NotFound(w, r)
						return
					}
					inspected.Add(1)
					_ = json.NewEncoder(w).Encode(M{"Id": image, "RepoTags": []string{ref}, "RepoDigests": []string{tc.inspectedRepo + "@" + manifest}})
				case r.Method == "POST" && r.URL.Path == "/images/create" && r.URL.Query().Get("fromImage") == repo && r.URL.Query().Get("tag") == "stable":
					pulls.Add(1)
					out := json.NewEncoder(w)
					_ = out.Encode(M{"status": "Digest: " + manifest})
					_ = out.Encode(M{"status": "Status: Downloaded newer image for " + ref})
				default:
					t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.RequestURI())
					http.NotFound(w, r)
				}
			})
			target := "image:" + ref
			h := newDockerGatewayHarness(t, d, target)
			h.deny(action, M{"target": repo + ":another"})
			if absent.Load()+pulls.Load()+inspected.Load() != 0 {
				t.Fatal("reader reached the private socket with an ungranted tag")
			}
			input := M{"target": ref}
			if tc.inspectedRepo == repo {
				h.apply(action, input, "pull", target, image)
			} else {
				plan, apply, verb := gatewayDockerPaths(action)
				p := check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": input}), 200)
				body := M{"plan": p["id"], "input": input}
				out := check(t, h.req("POST", apply, h.admin, "pull", body), 200)
				row := out["results"].([]any)[0].(M)
				if out["status"] != "unknown" || row["status"] != "unknown" || row["target"] != target || row["evidence"] != nil {
					t.Fatalf("uncorroborated digest produced an unexpected receipt: %v", out)
				}
				got := check(t, h.req("GET", "/runs/by-request/pull", h.admin, "", nil), 200)
				replay := check(t, h.req("POST", apply, h.admin, "pull", body), 200)
				if !reflect.DeepEqual(out, got) || !reflect.DeepEqual(out, replay) {
					t.Fatal("unverified pull changed on lookup or replay")
				}
			}
			if absent.Load() == 0 || pulls.Load() != 1 || inspected.Load() == 0 {
				t.Fatalf("expected initial 404, one pull and native image inspect; observed %d/%d/%d", absent.Load(), pulls.Load(), inspected.Load())
			}
		})
	}
}

type gatewayUpdateMember struct{ id, version string }

type gatewayUpdateCollection struct {
	*adapters.FakeDocker
	members      []adapters.Container
	replacements map[string]string
	calls        []gatewayUpdateMember
	lists        int
}

func (d *gatewayUpdateCollection) LifecycleCollection(_ context.Context, verb string) ([]adapters.Container, error) {
	d.lists++
	if verb != "update" {
		return nil, adapters.ErrNotApplied
	}
	return slices.Clone(d.members), nil
}

func (d *gatewayUpdateCollection) UpdateMember(_ context.Context, id, version string) (adapters.Reference, error) {
	d.calls = append(d.calls, gatewayUpdateMember{id, version})
	for _, member := range d.members {
		if member.ID == id && member.Version == version {
			return adapters.Reference{Ref: d.replacements[id]}, nil
		}
	}
	return adapters.Reference{}, adapters.ErrNotApplied
}

func TestDockerGatewayUpdateAll(t *testing.T) {
	const action = "docker.containers.update_all"
	const request = "upgrade-candidates"
	initial := []adapters.Container{
		{ID: first, State: "running", Version: "first-template-and-digest"},
		{ID: second, State: "exited", Version: "second-template-and-digest"},
	}
	d := &gatewayUpdateCollection{FakeDocker: &adapters.FakeDocker{}, members: slices.Clone(initial),
		replacements: map[string]string{first: strings.Repeat("c", 64), second: strings.Repeat("d", 64)}}
	h := newDockerGatewayHarness(t, d, first)
	h.deny(action, M{})
	if d.lists != 0 || len(d.calls) != 0 {
		t.Fatal("scoped token enumerated or updated the collection")
	}
	h.state.Tokens[0].Targets = nil
	h.save()
	plan, apply, verb := gatewayDockerPaths(action)
	planBody := func() M {
		t.Helper()
		p := check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": M{}}), 200)
		serialized, err := json.Marshal(d.members)
		if err != nil {
			t.Fatal(err)
		}
		if p["action"] != action || !reflect.DeepEqual(p["targets"], []any{"*"}) || p["versions"].(M)["*"] != disk.Hash(serialized) {
			t.Fatal("collection plan did not bind the current member IDs and their versions")
		}
		return M{"plan": p["id"], "input": M{}}
	}

	for _, change := range []struct {
		name    string
		members []adapters.Container
	}{
		{"member-removed", initial[:1]},
		{"version-changed", []adapters.Container{initial[0], {ID: second, State: "exited", Version: "changed-digest"}}},
	} {
		body := planBody()
		d.members = change.members
		check(t, h.req("POST", apply, h.admin, change.name, body), 409)
		if len(d.calls) != 0 {
			t.Fatal("stale collection plan dispatched a member update", change.name)
		}
		d.members = slices.Clone(initial)
	}
	body := planBody()
	out := check(t, h.req("POST", apply, h.admin, request, body), 200)
	if out["action"] != action || out["status"] != "succeeded" || out["request_id"] != request || !reflect.DeepEqual(out["targets"], []any{"*"}) {
		t.Fatalf("incorrect aggregate update receipt: %v", out)
	}
	rows := out["results"].([]any)
	if len(rows) != len(initial) {
		t.Fatal("receipt omitted an eligible container")
	}
	wantCalls := make([]gatewayUpdateMember, 0, len(initial))
	for i, member := range initial {
		row := rows[i].(M)
		if row["target"] != member.ID || row["status"] != "succeeded" || row["evidence"].(M)["ref"] != d.replacements[member.ID] {
			t.Fatalf("unexpected per-container replacement evidence: %v", row)
		}
		wantCalls = append(wantCalls, gatewayUpdateMember{member.ID, member.Version})
	}
	d.members = nil
	for _, path := range []string{"/runs/" + out["id"].(string), "/runs/by-request/" + request} {
		if got := check(t, h.req("GET", path, h.admin, "", nil), 200); !reflect.DeepEqual(got, out) {
			t.Fatal("collection lookup disagreed with stored result")
		}
	}
	replay := check(t, h.req("POST", apply, h.admin, request, body), 200)
	if !reflect.DeepEqual(replay, out) || !slices.Equal(d.calls, wantCalls) {
		t.Fatalf("replay changed the result or dispatched new member updates: %v", d.calls)
	}
}
