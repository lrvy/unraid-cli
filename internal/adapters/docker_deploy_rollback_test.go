package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
)

// P1#3 (docker_deploy.go:612): a create that fails to start must not leave the
// half-created container behind under the requested name, otherwise every
// retry plans into ErrContainerExists forever.
func TestDockerCreateStartFailureRemovesContainer(t *testing.T) {
	ctx := context.Background()
	const name = "demo"
	const ref = "busybox:latest"
	image := "sha256:" + strings.Repeat("a", 64)
	rows := map[string]*deployedContainer{}
	serial := 0
	failStart := true
	removals := 0
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		p := r.URL.Path
		if p == "/images/"+ref+"/json" {
			return dockerResponse(200, map[string]any{"Id": image, "RepoTags": []string{ref}, "RepoDigests": []string{"busybox@" + image}}), nil
		}
		if p == "/containers/json" {
			items := []map[string]any{}
			for _, v := range rows {
				items = append(items, map[string]any{"Id": v.ID, "Image": v.Image, "Labels": v.Config.Labels, "Names": []string{v.Name}})
			}
			return dockerResponse(200, items), nil
		}
		if p == "/containers/create" {
			var fields map[string]json.RawMessage
			if e := json.NewDecoder(r.Body).Decode(&fields); e != nil {
				t.Fatal(e)
			}
			var host map[string]json.RawMessage
			_ = json.Unmarshal(fields["HostConfig"], &host)
			delete(fields, "HostConfig")
			var body struct {
				Image  string
				Labels map[string]string
			}
			b, _ := json.Marshal(fields)
			_ = json.Unmarshal(b, &body)
			serial++
			id := fmt.Sprintf("%064x", serial)
			v := &deployedContainer{ID: id, Name: "/" + q.Get("name"), Image: body.Image}
			v.HostConfig = host
			v.Runtime = fields
			v.State.Status = "created"
			v.Config.Labels = body.Labels
			rows[id] = v
			return dockerResponse(201, map[string]string{"Id": id}), nil
		}
		key, op, _ := strings.Cut(strings.TrimPrefix(p, "/containers/"), "/")
		v := rows[key]
		if v == nil {
			return dockerResponse(404, nil), nil
		}
		switch {
		case op == "json":
			b, _ := json.Marshal(v)
			var m map[string]json.RawMessage
			_ = json.Unmarshal(b, &m)
			m["Config"], _ = json.Marshal(v.Runtime)
			return dockerResponse(200, m), nil
		case op == "start":
			if failStart {
				return dockerResponse(500, nil), nil
			}
			v.State.Status = "running"
		case r.Method == "DELETE":
			if v.State.Status == "running" || q.Get("v") != "false" || q.Get("force") != "false" {
				t.Fatal("unsafe deletion")
			}
			removals++
			delete(rows, v.ID)
		default:
			t.Fatal(r.Method, p)
		}
		return dockerResponse(204, nil), nil
	})
	if e := os.MkdirAll(d.localPath(dockerTemplates), 0700); e != nil {
		t.Fatal(e)
	}
	_, e := d.SaveTemplate(WithGrant(ctx, "docker.template.save", []string{"template:" + name}), name, ref, "bridge")
	if e != nil {
		t.Fatal(e)
	}
	create := "docker.container.create"
	grant := func() context.Context { return WithGrant(ctx, create, []string{"template:" + name}) }
	version, e := d.DeploymentVersion(ctx, create, name)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = d.Deploy(grant(), create, name, true, version); e == nil {
		t.Fatal("start failure must fail the create")
	}
	if removals != 1 || len(rows) != 0 {
		t.Fatalf("start failure left the created container: removals=%d rows=%d", removals, len(rows))
	}
	if _, e = d.DeploymentVersion(ctx, create, name); e != nil {
		t.Fatalf("failed create still blocks the name: %v", e)
	}
	failStart = false
	version, e = d.DeploymentVersion(ctx, create, name)
	if e != nil {
		t.Fatal(e)
	}
	got, e := d.Deploy(grant(), create, name, true, version)
	if e != nil || len(rows) != 1 || rows[got.Ref].State.Status != "running" {
		t.Fatalf("retry after failed start: %+v %v rows=%d", got, e, len(rows))
	}
}

// A failure before the container exists must not attempt compensation: the
// create request never returned an immutable ID.
func TestDockerCreateFailureDoesNotRemoveUnknownContainer(t *testing.T) {
	ctx := context.Background()
	const name = "demo"
	const ref = "busybox:latest"
	image := "sha256:" + strings.Repeat("a", 64)
	deletes := 0
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == "/images/"+ref+"/json":
			return dockerResponse(200, map[string]any{"Id": image, "RepoTags": []string{ref}, "RepoDigests": []string{"busybox@" + image}}), nil
		case r.URL.Path == "/containers/json":
			return dockerResponse(200, []map[string]any{}), nil
		case r.URL.Path == "/containers/create":
			return dockerResponse(400, map[string]string{"message": "invalid name"}), nil
		case r.Method == "DELETE":
			deletes++
			return dockerResponse(204, nil), nil
		case strings.HasPrefix(r.URL.Path, "/containers/"):
			return dockerResponse(404, nil), nil
		}
		t.Fatal(r.Method, r.URL.Path)
		return nil, errors.New("unreachable")
	})
	if e := os.MkdirAll(d.localPath(dockerTemplates), 0700); e != nil {
		t.Fatal(e)
	}
	_, e := d.SaveTemplate(WithGrant(ctx, "docker.template.save", []string{"template:" + name}), name, ref, "bridge")
	if e != nil {
		t.Fatal(e)
	}
	create := "docker.container.create"
	version, e := d.DeploymentVersion(ctx, "docker.container.create", name)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = d.Deploy(WithGrant(ctx, create, []string{"template:" + name}), create, name, true, version); e == nil {
		t.Fatal("create failure must be reported")
	}
	if deletes != 0 {
		t.Fatalf("compensation targeted a container this create never obtained: deletes=%d", deletes)
	}
}
