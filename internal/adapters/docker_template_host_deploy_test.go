package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A socat-style proxy container needs host networking, a custom command and
// mounts. Create and update_image must both work from the saved template.
func TestDockerHostNetworkTemplateDeployAndImageUpdate(t *testing.T) {
	ctx := context.Background()
	const name = "proxy"
	repo := "alpine/socat:latest"
	image := "sha256:" + strings.Repeat("a", 64)
	nextImage := "sha256:" + strings.Repeat("b", 64)
	currentImage := image
	rows := map[string]*deployedContainer{}
	serial := 0
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		p := r.URL.Path
		if p == "/images/"+repo+"/json" {
			return dockerResponse(200, map[string]any{"Id": currentImage, "RepoTags": []string{repo}, "RepoDigests": []string{"alpine/socat@" + currentImage}}), nil
		}
		if p == "/images/create" {
			currentImage = nextImage
			return pullCompleted(currentImage, repo), nil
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
			var cmd []string
			if b := fields["Cmd"]; b != nil {
				if e := json.Unmarshal(b, &cmd); e != nil {
					t.Fatal("Cmd is not an argv array:", string(b))
				}
			}
			if len(cmd) != 2 || cmd[0] != "TCP-LISTEN:17890,fork,reuseaddr,bind=0.0.0.0" || cmd[1] != "TCP:127.0.0.1:7890" {
				t.Fatalf("unexpected command %q", cmd)
			}
			if string(host["NetworkMode"]) != `"host"` {
				t.Fatalf("NetworkMode = %s", host["NetworkMode"])
			}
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
			for _, row := range rows {
				if row.Name == "/"+key {
					v = row
					break
				}
			}
		}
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
		case op == "rename":
			v.Name = "/" + q.Get("name")
		case op == "stop":
			v.State.Status = "exited"
		case op == "start":
			v.State.Status = "running"
		case r.Method == "DELETE":
			if v.State.Status == "running" || q.Get("v") != "false" || q.Get("force") != "false" {
				t.Fatal("unsafe deletion")
			}
			delete(rows, v.ID)
		default:
			t.Fatal(r.Method, p)
		}
		return dockerResponse(204, nil), nil
	})
	if e := os.MkdirAll(d.localPath(dockerTemplates), 0700); e != nil {
		t.Fatal(e)
	}
	in := map[string]any{
		"target": name, "repository": repo, "network": "host",
		"post_args": "TCP-LISTEN:17890,fork,reuseaddr,bind=0.0.0.0 TCP:127.0.0.1:7890",
		"config": []any{
			map[string]any{"type": "path", "target": "/etc/localtime", "value": "/etc/localtime", "mode": "ro"},
		},
	}
	saveCtx := WithGrant(ctx, "docker.template.save", []string{"template:" + name})
	v, e := d.TemplateSaveVersion(saveCtx, in, nil)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = d.SaveTemplateFields(saveCtx, in, nil, v); e != nil {
		t.Fatal(e)
	}
	create := "docker.container.create"
	version, e := d.DeploymentVersion(ctx, create, name)
	if e != nil {
		t.Fatal(e)
	}
	ref, e := d.Deploy(WithGrant(ctx, create, []string{"template:" + name}), create, name, true, version)
	if e != nil {
		t.Fatal(e)
	}
	created := rows[ref.Ref]
	if created == nil || string(created.HostConfig["NetworkMode"]) != `"host"` {
		t.Fatal("created container is not on the host network")
	}
	if !strings.Contains(string(created.HostConfig["Binds"]), "/etc/localtime:/etc/localtime:ro") {
		t.Fatalf("bind missing: %s", created.HostConfig["Binds"])
	}
	// update_image replaces the container, and a host-network template must
	// not be rejected as an unsupported network.
	updateImage := "docker.container.update_image"
	grant := WithGrant(ctx, updateImage, []string{ref.Ref})
	version, e = d.DeploymentVersion(ctx, updateImage, ref.Ref)
	if e != nil {
		t.Fatal("host network rejected by update_image plan:", e)
	}
	out, e := d.Deploy(grant, updateImage, ref.Ref, false, version)
	if e != nil || out.Ref == ref.Ref || len(rows) != 1 {
		t.Fatal(out, e, len(rows))
	}
	if rows[out.Ref].Image != nextImage || string(rows[out.Ref].HostConfig["NetworkMode"]) != `"host"` {
		t.Fatal("image update lost image or network mode")
	}
	if string(rows[out.Ref].Runtime["Cmd"]) == "" {
		t.Fatal("image update lost the custom command")
	}
	_ = filepath.Dir
}
