package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

type dockerTransport func(*http.Request) (*http.Response, error)

func (f dockerTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func dockerResponse(code int, body any) *http.Response {
	b, _ := json.Marshal(body)
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(string(b)))}
}
func fixtureDocker(t *testing.T, fn dockerTransport) *Docker {
	t.Helper()
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	return &Docker{client: &http.Client{Transport: fn}, root: root}
}
func pullCompleted(digest, ref string) *http.Response {
	rows := []string{}
	for _, msg := range []string{"Digest: " + digest, "Status: Downloaded newer image for " + ref} {
		b, _ := json.Marshal(map[string]string{"status": msg})
		rows = append(rows, string(b))
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(strings.Join(rows, "\n")))}
}
func TestDockerStartErrorObservation(t *testing.T) {
	id := strings.Repeat("a", 64)
	failure := ""
	code := http.StatusInternalServerError
	disconnect := false
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/containers/"+id+"/json" {
			return dockerResponse(200, map[string]any{"Id": id, "State": map[string]any{"Status": "created", "Running": false, "Pid": 0, "Error": failure}}), nil
		}
		if r.Method != "POST" || r.URL.Path != "/containers/"+id+"/start" {
			t.Fatal(r.Method, r.URL.Path)
		}
		if disconnect {
			return nil, io.ErrUnexpectedEOF
		}
		failure = "fixture executable unavailable"
		return dockerResponse(code, map[string]string{"message": failure}), nil
	})
	ctx := t.Context()
	old, err := d.Inspect(ctx, id)
	if err != nil || old.StartErrorDigest != "" {
		t.Fatal(old, err)
	}
	var native *EngineStatusError
	if err = d.Change(ctx, id, "start"); !errors.As(err, &native) || native.StatusCode != 500 {
		t.Fatal(err)
	}
	after, err := d.Inspect(ctx, id)
	if err != nil || len(after.StartErrorDigest) != 64 || after.Version == old.Version {
		t.Fatal(after, err)
	}
	wire, _ := json.Marshal(after)
	if strings.Contains(string(wire), failure) || strings.Contains(string(wire), after.StartErrorDigest) {
		t.Fatal("internal start error appeared in compact container JSON")
	}
	disconnect = true
	if err = d.Change(ctx, id, "start"); !errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &native) {
		t.Fatal("transport failure classified as Engine response", err)
	}
}

func TestDockerHostTailscaleStartPrecondition(t *testing.T) {
	id := strings.Repeat("a", 64)
	inspects := 0
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.Path != "/containers/"+id+"/json" {
			t.Fatal("unsafe start reached Engine")
		}
		inspects++
		return dockerResponse(200, map[string]any{"Id": id, "Path": "/opt/unraid/tailscale", "HostConfig": map[string]string{"NetworkMode": "host"}, "State": map[string]string{"Status": "exited"}}), nil
	})
	if e := d.Change(context.Background(), id, "start"); !errors.Is(e, ErrNotApplied) || inspects != 1 {
		t.Fatal(e)
	}
}
func TestDockerImagesNative(t *testing.T) {
	ctx := context.Background()
	id := "sha256:" + strings.Repeat("a", 64)
	ref := "registry.test:5000/team/sample:latest"
	digest := "registry.test:5000/team/sample@" + id
	present := false
	calls := 0
	streamError := false
	progressOnly := false
	row := map[string]any{"Id": id, "RepoTags": []string{ref}, "RepoDigests": []string{digest}}
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		calls++
		switch {
		case r.Method == "POST" && r.URL.Path == "/images/create":
			if r.URL.Query().Get("tag") != "latest" || r.URL.Query().Get("fromImage") != "registry.test:5000/team/sample" {
				t.Fatal("wrong pull reference")
			}
			if streamError {
				return dockerResponse(200, map[string]string{"error": "registry error"}), nil
			}
			present = true
			if progressOnly {
				return dockerResponse(200, map[string]string{"status": "Downloading"}), nil
			}
			return pullCompleted(id, ref), nil
		case r.Method == "GET" && r.URL.Path == "/images/json":
			return dockerResponse(200, []any{row}), nil
		case r.Method == "GET" && (r.URL.Path == "/images/"+ref+"/json" || r.URL.Path == "/images/"+id+"/json"):
			if !present {
				return dockerResponse(404, nil), nil
			}
			return dockerResponse(200, row), nil
		case r.Method == "DELETE" && r.URL.Path == "/images/"+id:
			if r.URL.Query().Get("force") != "false" || r.URL.Query().Get("noprune") != "true" {
				t.Fatal("unbounded image removal")
			}
			present = false
			return dockerResponse(200, nil), nil
		}
		t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		return nil, nil
	})
	if _, e := d.PullImage(ctx, ref); !errors.Is(e, ErrNotApplied) || calls != 0 {
		t.Fatal("unauthorized pull")
	}
	before, e := d.ImageVersion(ctx, ref, true)
	if e != nil {
		t.Fatal(e)
	}
	grant := WithGrant(ctx, "docker.image.pull", []string{"image:" + ref})
	out, e := d.PullImage(grant, ref)
	if e != nil || out.Ref != id {
		t.Fatal(out, e)
	}
	after, e := d.ImageVersion(ctx, ref, true)
	if e != nil || before == after {
		t.Fatal("unchanged generation")
	}
	for _, selector := range []string{"", id} {
		out, e := d.Images(ctx, selector)
		if e != nil || len(out.Items) != 1 || out.Items[0].Digests[0] != digest {
			t.Fatal(out, e)
		}
	}
	progressOnly = true
	if _, e = d.PullImage(grant, ref); e == nil {
		t.Fatal("progress-only pull accepted existing tag")
	}
	progressOnly = false
	streamError = true
	if _, e = d.PullImage(grant, ref); e == nil {
		t.Fatal("stream error accepted because image exists")
	}
	out, e = d.RemoveImage(WithGrant(ctx, "docker.image.remove", []string{"image:" + id}), id)
	if e != nil || out.Ref != "absent:"+id || present {
		t.Fatal(out, e)
	}
}
func TestDockerAutostartTemplatesNative(t *testing.T) {
	ctx := context.Background()
	id := strings.Repeat("a", 64)
	calls := 0
	exists := false
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		calls++
		switch r.URL.Path {
		case "/containers/" + id + "/json":
			return dockerResponse(200, map[string]string{"Id": id, "Name": "/apps"}), nil
		case "/containers/apps/json":
			if !exists {
				return dockerResponse(404, nil), nil
			}
			return dockerResponse(200, true), nil
		}
		t.Fatal(r.URL.Path)
		return nil, nil
	})
	catalogDir := d.localPath("/boot/config/plugins/dockerMan/templates")
	if e := os.MkdirAll(filepath.Join(catalogDir, "repo"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(catalogDir, "repo", "app.xml"), []byte("<Container/>"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(filepath.Join(catalogDir, "repo", "app.xml"), filepath.Join(catalogDir, "alias.xml")); e != nil {
		t.Fatal(e)
	}
	for _, selector := range []string{"", "repo/app.xml"} {
		items, e := d.CatalogTemplates(ctx, selector)
		if e != nil || len(items.Items) != 1 || items.Items[0] != "repo/app.xml" {
			t.Fatal(items, e)
		}
	}
	if _, e := d.CatalogTemplates(ctx, "alias.xml"); e == nil {
		t.Fatal("listed symlinked template")
	}
	path := d.localPath(dockerAutostart)
	for _, p := range []string{filepath.Dir(path), d.localPath(dockerTemplates)} {
		if e := os.MkdirAll(p, 0700); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.WriteFile(path, []byte("other 15\napps 3\nlast\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := d.SetAutostart(ctx, id, true, 1); !errors.Is(e, ErrNotApplied) || calls != 0 {
		t.Fatal("unauthorized autostart")
	}
	v, e := d.AutostartVersion(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	grant := WithGrant(ctx, "docker.autostart.update", []string{id})
	if _, e = d.SetAutostart(grant, id, true, 8); e != nil {
		t.Fatal(e)
	}
	actual, _ := os.ReadFile(path)
	if string(actual) != "other 15\napps 8\nlast\n" {
		t.Fatal(string(actual))
	}
	next, e := d.AutostartVersion(ctx, id)
	if e != nil || v == next {
		t.Fatal("autostart generation unchanged")
	}
	if _, e = d.SetAutostart(grant, id, false, 0); e != nil {
		t.Fatal(e)
	}
	actual, _ = os.ReadFile(path)
	if string(actual) != "other 15\nlast\n" {
		t.Fatal(string(actual))
	}
	key := []string{"template:apps"}
	save := WithGrant(ctx, "docker.template.save", key)
	del := WithGrant(ctx, "docker.template.delete", key)
	if _, e = d.SaveTemplate(ctx, "apps", "busybox:latest", "bridge"); !errors.Is(e, ErrNotApplied) {
		t.Fatal(e)
	}
	if _, e = d.SaveTemplate(save, "apps", "busybox:latest", "bridge"); e != nil {
		t.Fatal(e)
	}
	for _, selector := range []string{"", "apps"} {
		rows, e := d.Templates(ctx, selector)
		if e != nil || len(rows.Items) != 1 || rows.Items[0] != "apps" {
			t.Fatal(rows, e)
		}
	}
	if _, e = d.SaveTemplate(save, "apps", "busybox:1.2", "none"); e != nil {
		t.Fatal(e)
	}
	exists = true
	if _, e = d.DeleteTemplate(del, "apps"); !errors.Is(e, ErrNotApplied) {
		t.Fatal("deleted template still in use")
	}
	exists = false
	if _, e = d.DeleteTemplate(del, "apps"); e != nil {
		t.Fatal(e)
	}
	out, e := d.Templates(ctx, "")
	if e != nil || len(out.Items) != 0 {
		t.Fatal(out, e)
	}
}
func TestDockerFirstTemplateAndDirectoryLinks(t *testing.T) {
	d := fixtureDocker(t, nil)
	base := d.localPath("/boot/config/plugins")
	if e := os.MkdirAll(base, 0700); e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	before, e := d.TemplateVersion(ctx, "first")
	if e != nil || before == "" {
		t.Fatal(before, e)
	}
	if rows, e := d.Templates(ctx, ""); e != nil || len(rows.Items) != 0 {
		t.Fatal(rows, e)
	}
	manager := filepath.Join(base, "dockerMan")
	if _, e := os.Lstat(manager); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("discovery created DockerMan files")
	}
	outside := t.TempDir()
	if e := os.Symlink(outside, manager); e != nil {
		t.Fatal(e)
	}
	grant := WithGrant(ctx, "docker.template.save", []string{"template:first"})
	if _, e := d.SaveTemplate(grant, "first", "busybox:latest", "none"); !errors.Is(e, ErrNotApplied) {
		t.Fatal("accepted symlinked directory", e)
	}
	if files, e := os.ReadDir(outside); e != nil || len(files) != 0 {
		t.Fatal("wrote through symlink", e)
	}
	if e := os.Remove(manager); e != nil {
		t.Fatal(e)
	}
	if _, e := d.SaveTemplate(grant, "first", "busybox:latest", "none"); e != nil {
		t.Fatal(e)
	}
	v, e := d.TemplateVersion(ctx, "first")
	if e != nil || v == before {
		t.Fatal(v, e)
	}
}

func TestDockerNetworksNative(t *testing.T) {
	ctx := context.Background()
	key := []string{"network:demo"}
	id := strings.Repeat("b", 64)
	var active *engineNetwork
	calls := 0
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		calls++
		switch r.Method + " " + r.URL.Path {
		case "POST /networks/create":
			var n engineNetwork
			if e := json.NewDecoder(r.Body).Decode(&n); e != nil {
				t.Fatal(e)
			}
			n.ID = id
			n.Scope = "local"
			active = &n
			return dockerResponse(201, map[string]string{"Id": id}), nil
		case "GET /networks/demo":
			if active == nil {
				return dockerResponse(404, nil), nil
			}
			return dockerResponse(200, active), nil
		case "DELETE /networks/" + id:
			active = nil
			return dockerResponse(204, nil), nil
		}
		t.Fatal(r.Method, r.URL.Path)
		return nil, nil
	})
	change := func(verb, sub, gw string) (Reference, error) {
		action := "docker.network." + verb
		version, e := d.NetworkVersion(ctx, "demo", action)
		if e != nil {
			return Reference{}, ErrNotApplied
		}
		return d.ChangeNetwork(WithGrant(ctx, action, key), action, "demo", catalog.DockerBridgeConfig{Subnet: sub, Gateway: gw}, version)
	}
	if _, e := d.ChangeNetwork(ctx, "docker.network.create", "demo", catalog.DockerBridgeConfig{Subnet: "10.0.0.0/24", Gateway: "10.0.0.1"}, "unused"); !errors.Is(e, ErrNotApplied) || calls != 0 {
		t.Fatal("ungated network creation")
	}
	if _, e := d.ChangeNetwork(WithGrant(ctx, "docker.network.create", key), "docker.network.create", "demo", catalog.DockerBridgeConfig{Subnet: "10.0.0.0/24", Gateway: "10.1.0.1"}, "unused"); !errors.Is(e, ErrNotApplied) || calls != 0 {
		t.Fatal("invalid gateway")
	}
	if _, e := d.NetworkVersion(ctx, "demo", "docker.network.create"); e != nil {
		t.Fatal(e)
	}
	if _, e := change("create", "10.0.0.0/24", "10.0.0.1"); e != nil {
		t.Fatal(e)
	}
	approved, e := d.NetworkVersion(ctx, "demo", "docker.network.delete")
	if e != nil {
		t.Fatal(e)
	}
	original := active.ID
	active.ID = strings.Repeat("f", 64)
	if _, e = d.ChangeNetwork(WithGrant(ctx, "docker.network.delete", key), "docker.network.delete", "demo", catalog.DockerBridgeConfig{}, approved); !errors.Is(e, ErrNotApplied) || active == nil {
		t.Fatal("deleted same-name replacement")
	}
	active.ID = original
	active.Containers = map[string]json.RawMessage{"attached": []byte("{}")}
	if _, e := change("delete", "", ""); !errors.Is(e, ErrNotApplied) {
		t.Fatal("deleted attached network")
	}
	active.Containers = nil
	if _, e := change("update", "10.1.0.0/24", "10.1.0.1"); e != nil || active.IPAM.Config[0].Subnet != "10.1.0.0/24" {
		t.Fatal(e)
	}
	if _, e := change("delete", "", ""); e != nil || active != nil {
		t.Fatal(e)
	}
}
