package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestDockerServiceSettingsNative(t *testing.T) {
	ctx := context.Background()
	up := false
	calls := 0
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/_ping" {
			t.Fatal(r.URL.Path)
		}
		if !up {
			return nil, syscall.ECONNREFUSED
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("OK"))}, nil
	})
	d.run = func(_ context.Context, path string, argv ...string) (string, error) {
		if path != "/usr/local/sbin/emcmd" || strings.Join(argv, ",") != "cmdStatus=Apply" {
			t.Fatal(path, argv)
		}
		calls++
		b, _ := os.ReadFile(d.localPath(dockerSettings))
		up = strings.Contains(string(b), "DOCKER_ENABLED=\"yes\"")
		return "", nil
	}
	for path, b := range map[string]string{dockerSettings: "DOCKER_ENABLED=\"no\"\nOTHER=\"retained\"\n", "/var/local/emhttp/var.ini": "fsState=\"Started\"\n"} {
		p := d.localPath(path)
		if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(p, []byte(b), 0600); e != nil {
			t.Fatal(e)
		}
	}
	grant := WithGrant(ctx, "docker.settings.update", []string{"host"})
	v, e := d.SettingsVersion(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = d.UpdateSettings(ctx, map[string]string{"DOCKER_ENABLED": "yes"}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("missing grant")
	}
	if _, e = d.UpdateSettings(grant, map[string]string{"DOCKER_LOG_FILES": "2", "DOCKER_ENABLED": "yes"}); e != nil || !up {
		t.Fatal(e)
	}
	next, e := d.SettingsVersion(ctx)
	if e != nil || v == next {
		t.Fatal("settings generation")
	}
	if _, e = d.UpdateSettings(grant, map[string]string{"DOCKER_LOG_FILES": "1"}); !errors.Is(e, ErrNotApplied) || calls != 1 {
		t.Fatal("changed daemon options while running")
	}
	if _, e = d.UpdateSettings(grant, map[string]string{"DOCKER_ENABLED": "no"}); e != nil || up || calls != 2 {
		t.Fatal(e)
	}
	for _, path := range []string{"/mnt/user/system", "/mnt/user/appdata"} {
		if e = os.MkdirAll(d.localPath(path), 0700); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = d.UpdateSettings(grant, map[string]string{"DOCKER_IMAGE_TYPE": "xfs", "DOCKER_IMAGE_FILE": "/mnt/user/system/docker-xfs.img", "DOCKER_IMAGE_SIZE": "20", "DOCKER_APP_CONFIG_PATH": "/mnt/user/appdata/"}); e != nil {
		t.Fatal(e)
	}
	if _, e = d.UpdateSettings(grant, map[string]string{"DOCKER_IMAGE_FILE": "/mnt/user/../../etc/docker.img"}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("escaped data root accepted")
	}
	b, _ := os.ReadFile(d.localPath(dockerSettings))
	if !strings.Contains(string(b), "OTHER=\"retained\"") {
		t.Fatal("lost unrelated config")
	}
}

func TestDockerHostFieldReadback(t *testing.T) {
	tests := []struct {
		key, requested, observed string
		match                    bool
	}{
		{"OomKillDisable", "null", "false", true},
		{"OomKillDisable", "false", "null", false},
		{"OomKillDisable", "true", "false", false},
		{"OomKillDisable", "null", "true", false},
		{"OomKillDisable", "null", "", false},
		{"OomKillDisable", "true", "true", true},
		{"AutoRemove", "null", "false", false},
	}
	for _, tc := range tests {
		if got := sameDockerHostField(tc.key, json.RawMessage(tc.requested), json.RawMessage(tc.observed)); got != tc.match {
			t.Errorf("%s requested %q, observed %q: match = %t, want %t", tc.key, tc.requested, tc.observed, got, tc.match)
		}
	}
}

func TestDockerDeploymentPreservesOriginalOnFailure(t *testing.T) {
	ctx := context.Background()
	const name = "demo"
	const ref = "busybox:latest"
	currentImage := "sha256:" + strings.Repeat("a", 64)
	nextImage := "sha256:" + strings.Repeat("b", 64)
	rows := map[string]*deployedContainer{}
	serial := 0
	failStart := false
	pulled := 0
	stops := 0
	dropHost := false
	createdOOMValue := ""
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		p := r.URL.Path
		if p == "/images/"+ref+"/json" {
			return dockerResponse(200, map[string]any{"Id": currentImage, "RepoTags": []string{ref}, "RepoDigests": []string{"busybox@" + currentImage}}), nil
		}
		if p == "/images/create" {
			pulled++
			currentImage = nextImage
			return pullCompleted(currentImage, ref), nil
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
			if dropHost {
				delete(host, "RestartPolicy")
			}
			if createdOOMValue != "" {
				host["OomKillDisable"] = json.RawMessage(createdOOMValue)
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
			stops++
			v.State.Status = "exited"
		case op == "start":
			if failStart && v.ID != fmt.Sprintf("%064x", 1) {
				return dockerResponse(500, nil), nil
			}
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
	_, e := d.SaveTemplate(WithGrant(ctx, "docker.template.save", []string{"template:" + name}), name, ref, "bridge")
	if e != nil {
		t.Fatal(e)
	}
	deploy := func(grant context.Context, action, target string, start bool) (Reference, error) {
		version, e := d.DeploymentVersion(ctx, action, target)
		if e != nil {
			return Reference{}, e
		}
		return d.Deploy(grant, action, target, start, version)
	}
	create := "docker.container.create"
	id, e := deploy(WithGrant(ctx, create, []string{"template:" + name}), create, name, true)
	if e != nil || rows[id.Ref].State.Status != "running" {
		t.Fatal(id, e)
	}
	if _, e = d.DeploymentVersion(ctx, create, name); !errors.Is(e, ErrContainerExists) {
		t.Fatalf("plan for existing name returned %v, want ErrContainerExists", e)
	}
	update := "docker.container.update"
	grant := WithGrant(ctx, update, []string{id.Ref})
	initial, e := d.DeploymentVersion(ctx, update, id.Ref)
	if e != nil {
		t.Fatal(e)
	}
	rows[id.Ref].Runtime["Env"] = json.RawMessage(`["VAR=retained"]`)
	rows[id.Ref].HostConfig["RestartPolicy"] = json.RawMessage(`{"Name":"always"}`)
	if _, e = d.Deploy(grant, update, id.Ref, false, initial); !errors.Is(e, ErrNotApplied) || stops != 0 {
		t.Fatal("stale config reached dispatch")
	}
	dropHost = true
	if _, e = deploy(grant, update, id.Ref, false); e == nil || stops != 0 || len(rows) != 1 {
		t.Fatal("unverified config caused outage")
	}
	dropHost = false
	rows[id.Ref].HostConfig["OomKillDisable"] = json.RawMessage("null")
	createdOOMValue = "true"
	if _, e = deploy(grant, update, id.Ref, false); e == nil || stops != 0 || len(rows) != 1 {
		t.Fatal("explicitly disabling the OOM killer reached the original container")
	}
	createdOOMValue = "false"
	failStart = true
	if _, e = deploy(grant, update, id.Ref, false); e == nil || len(rows) != 1 || rows[id.Ref].State.Status != "running" || rows[id.Ref].Name != "/demo" {
		t.Fatal("rollback lost original", e, rows)
	}
	failStart = false
	replacement, e := deploy(grant, update, id.Ref, false)
	if e != nil || replacement.Ref == id.Ref || len(rows) != 1 || rows[replacement.Ref].State.Status != "running" {
		t.Fatal(replacement, e)
	}
	if string(rows[replacement.Ref].Runtime["Env"]) != `["VAR=retained"]` || string(rows[replacement.Ref].HostConfig["RestartPolicy"]) != `{"Name":"always"}` {
		t.Fatal("lost existing runtime configuration")
	}
	image := "docker.container.update_image"
	grant = WithGrant(ctx, image, []string{replacement.Ref})
	changed, e := deploy(grant, image, replacement.Ref, false)
	if e != nil || pulled != 1 || len(rows) != 1 || rows[changed.Ref].Image != nextImage {
		t.Fatal(changed, e)
	}
	oldImage := nextImage
	nextImage = "sha256:" + strings.Repeat("c", 64)
	cache := d.localPath("/var/lib/docker/unraid-update-status.json")
	if e = os.MkdirAll(filepath.Dir(cache), 0700); e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(map[string]any{ref: map[string]string{"status": "false", "local": oldImage, "remote": nextImage}})
	if e = os.WriteFile(cache, b, 0600); e != nil {
		t.Fatal(e)
	}
	candidates, e := d.LifecycleCollection(ctx, "update")
	if e != nil || len(candidates) != 1 || candidates[0].ID != changed.Ref {
		t.Fatal(candidates, e)
	}
	bulk := WithGrant(ctx, "docker.containers.update_all", []string{"*"})
	if _, e = d.UpdateMember(bulk, changed.Ref, "stale"); !errors.Is(e, ErrNotApplied) || pulled != 1 {
		t.Fatal("stale batch member dispatched")
	}
	result, e := d.UpdateMember(bulk, changed.Ref, candidates[0].Version)
	if e != nil || pulled != 2 || len(rows) != 1 || rows[result.Ref].Image != nextImage {
		t.Fatal(result, e)
	}
	candidates, e = d.LifecycleCollection(ctx, "update")
	if e != nil || len(candidates) != 0 {
		t.Fatal("fresh image remained eligible", e)
	}
}
