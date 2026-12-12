package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDockerRebuildDependencies(t *testing.T) {
	old := strings.Repeat("a", 64)
	provider := strings.Repeat("b", 64)
	mode := "container:" + old
	peerPresent := true
	failLookup := false
	ctx := context.Background()
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Fatalf("unplanned request %s", r.Method)
		}
		switch r.URL.Path {
		case "/containers/" + old + "/json":
			return dockerResponse(404, nil), nil
		case "/containers/provider/json":
			if failLookup {
				return dockerResponse(500, nil), nil
			}
			if peerPresent {
				return dockerResponse(200, map[string]any{"Id": provider, "Name": "/provider", "State": map[string]string{"Status": "running"}}), nil
			}
			return dockerResponse(404, nil), nil
		}
		t.Fatal(r.URL.Path)
		return nil, nil
	})
	newSpec := func() deploySpec {
		spec := deploySpec{Template: userTemplate{Network: "container:provider"}}
		spec.Container.ID = strings.Repeat("c", 64)
		spec.Container.HostConfig = map[string]json.RawMessage{"NetworkMode": json.RawMessage(`"` + mode + `"`)}
		spec.Container.State.Status = "running"
		return spec
	}
	s := newSpec()
	if err := d.resolveRebuildNetwork(ctx, &s); err != nil || s.rebuildProvider != provider || s.Template.Network != "container:"+provider || s.rebuildDetached {
		t.Fatal("provider rebind", s, err)
	}
	peerPresent = false
	s = newSpec()
	if err := d.resolveRebuildNetwork(ctx, &s); err != nil || s.rebuildProvider != "" || s.Template.Network != "none" || !s.rebuildDetached {
		t.Fatal("missing provider", s, err)
	}
	failLookup = true
	s = newSpec()
	if err := d.resolveRebuildNetwork(ctx, &s); err == nil {
		t.Fatal("lookup failure treated as missing")
	}
	for _, extra := range []string{"--net=container:provider", `--network "container:provider"`, "--network='container:provider'"} {
		if rebuildNetworkOption(extra) != "provider" {
			t.Fatal(extra)
		}
	}
	for _, extra := range []string{"--net=container:peer --foo", `--network="container:peer'`, "--net=container:/bad"} {
		if rebuildNetworkOption(extra) != "" {
			t.Fatal(extra)
		}
	}
}

// Exercise both native replacement paths with strict Engine request checks.
func TestDockerRebuildMember(t *testing.T) {
	for _, providerPresent := range []bool{true, false} {
		t.Run(map[bool]string{true: "join", false: "detach"}[providerPresent], func(t *testing.T) {
			id, stale, provider, next := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)
			const name, repo = "demo", "demo:latest"
			image := "sha256:" + strings.Repeat("f", 64)
			type object = map[string]any
			original := object{"Id": id, "Name": "/" + name, "Image": image, "Config": object{"Hostname": "former", "Domainname": "example", "Image": repo, "Labels": map[string]string{"net.unraid.docker.managed": "dockerman"}}, "HostConfig": object{"NetworkMode": "container:" + stale}, "State": object{"Status": "running"}}
			objects := map[string]object{id: original}
			createCalls, startCalls, deleteCalls := 0, 0, 0
			d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
				p := r.URL.Path
				q := r.URL.Query()
				switch p {
				case "/images/" + repo + "/json":
					return dockerResponse(200, object{"Id": image, "RepoTags": []string{repo}}), nil
				case "/containers/json":
					var list []object
					for _, obj := range objects {
						list = append(list, obj)
					}
					return dockerResponse(200, list), nil
				case "/containers/provider/json":
					if providerPresent {
						return dockerResponse(200, object{"Id": provider, "Name": "/provider", "State": object{"Status": "running"}}), nil
					}
					return dockerResponse(404, nil), nil
				case "/containers/create":
					createCalls++
					var runtime object
					if e := json.NewDecoder(r.Body).Decode(&runtime); e != nil {
						t.Fatal(e)
					}
					wantMode := "none"
					if providerPresent {
						wantMode = "container:" + provider
					}
					host := runtime["HostConfig"].(object)
					if host["NetworkMode"] != wantMode || runtime["Hostname"] != nil || runtime["Domainname"] != nil {
						t.Fatal("wrong namespace configuration", host)
					}
					delete(runtime, "HostConfig")
					objects[next] = object{"Id": next, "Name": "/" + q.Get("name"), "Image": image, "Config": runtime, "HostConfig": host, "State": object{"Status": "created"}}
					return dockerResponse(201, object{"Id": next}), nil
				}
				key, op, _ := strings.Cut(strings.TrimPrefix(p, "/containers/"), "/")
				obj := objects[key]
				if obj == nil {
					for _, row := range objects {
						if row["Name"] == "/"+key {
							obj = row
							break
						}
					}
				}
				if obj == nil {
					return dockerResponse(404, nil), nil
				}
				switch {
				case op == "json":
					return dockerResponse(200, obj), nil
				case op == "rename":
					obj["Name"] = "/" + q.Get("name")
				case op == "stop":
					obj["State"] = object{"Status": "exited"}
				case op == "start":
					startCalls++
					obj["State"] = object{"Status": "running"}
				case r.Method == "DELETE":
					if q.Get("v") != "false" || q.Get("force") != "false" || obj["Id"] != id {
						t.Fatal("unsafe removal")
					}
					deleteCalls++
					delete(objects, key)
				default:
					t.Fatalf("unexpected request %s %s", r.Method, p)
				}
				return dockerResponse(204, nil), nil
			})
			path, _ := d.templateFile(name)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			b := []byte(`<Container><Name>demo</Name><Network>bridge</Network><ExtraParams>--net=&quot;container:provider&quot;</ExtraParams><Repository>demo:latest</Repository></Container>`)
			if err := os.WriteFile(path, b, 0600); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			members, err := d.RebuildCandidates(ctx, "*")
			if err != nil || len(members) != 1 || members[0].ID != id || members[0].Version == "" {
				t.Fatal(members, err)
			}
			row := members[0]
			grant := WithGrant(ctx, dockerRebuildAll, rebuildKeys(id, row.NetworkProvider))
			for _, test := range []struct {
				ctx     context.Context
				version string
			}{{ctx, row.Version}, {WithGrant(ctx, dockerRebuildAll, []string{"*"}), row.Version}, {grant, "stale"}} {
				if _, err := d.RebuildMember(test.ctx, id, row.NetworkProvider, test.version); !errors.Is(err, ErrNotApplied) || createCalls != 0 {
					t.Fatal("unapproved write", err)
				}
			}
			result, err := d.RebuildMember(grant, id, row.NetworkProvider, row.Version)
			if err != nil || result.Ref != next || createCalls != 1 || deleteCalls != 1 || (startCalls == 1) != providerPresent {
				t.Fatal(result, err, createCalls, startCalls, deleteCalls)
			}
			fresh := objects[next]
			if len(objects) != 1 || fresh["Name"] != "/demo" {
				t.Fatal(objects)
			}
		})
	}
}
