package server

import (
	"context"
	"errors"
	"github.com/lrvy/unraid-cli/internal/adapters"
	"strings"
	"testing"
)

// Use a fixed image adapter for gateway tests; native HTTP request/response
// semantics are covered separately in the adapters package.
type gatewayImage struct {
	*adapters.Docker
	image, version string
	writes, reads  int
	wrongID        bool
}

func (d *gatewayImage) Images(ctx context.Context, id string) (adapters.List[adapters.DockerImage], error) {
	d.reads++
	if d.wrongID {
		id = "sha256:" + second
	}
	return adapters.List[adapters.DockerImage]{Items: []adapters.DockerImage{{ID: id, Tags: []string{"fixture:test"}, Digests: []string{}}}}, nil
}
func (d *gatewayImage) ImageVersion(context.Context, string, bool) (string, error) {
	return d.version, nil
}
func (d *gatewayImage) RemoveImage(_ context.Context, id string) (adapters.Reference, error) {
	d.writes++
	if id != d.image {
		return adapters.Reference{}, errors.New("wrong image")
	}
	return adapters.Reference{Ref: "absent:" + id}, nil
}
func TestDockerImageGateway(t *testing.T) {
	f := setup(t)
	id := "sha256:" + first
	other := "sha256:" + second
	d := &gatewayImage{Docker: adapters.NewDocker("unused"), image: id, version: "before"}
	f.s.Docker = d
	f.state.Tokens[0].Targets = []string{"image:" + id}
	f.save()
	const group = "/workflows/docker.image/"
	post := func(path string, m M, key string, code int) M {
		return check(t, f.req("POST", group+path, f.admin, key, m), code)
	}
	post("actions/list", M{"input": M{}}, "", 403)
	post("actions/list", M{"input": M{"target": other}}, "", 403)
	if d.reads != 0 {
		t.Fatal("out-of-scope reads reached adapter")
	}
	out := post("actions/list", M{"input": M{"target": id}}, "", 200)
	if !strings.Contains(out["items"].([]any)[0].(M)["id"].(string), first) {
		t.Fatal(out)
	}
	d.wrongID = true
	post("actions/list", M{"input": M{"target": id}}, "", 502)
	in := M{"target": id}
	plan := func() string { return post("plans", M{"action": "remove", "input": in}, "", 200)["id"].(string) }
	p := plan()
	d.version = "updated"
	post("actions/remove", M{"plan": p, "input": in}, "stale", 409)
	if d.writes != 0 {
		t.Fatal("stale dispatch")
	}
	p = plan()
	out = post("actions/remove", M{"plan": p, "input": in}, "delete", 200)
	if out["status"] != "succeeded" || out["results"].([]any)[0].(M)["target"] != "image:"+id {
		t.Fatal(out)
	}
	post("actions/remove", M{"plan": p, "input": in}, "delete", 200)
	if d.writes != 1 {
		t.Fatal("duplicate dispatch")
	}
}
