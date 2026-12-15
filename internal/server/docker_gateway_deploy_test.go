package server

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/disk"
)

// Exercise DockerMan's file reads and Engine create/start readbacks through the
// production adapter. The private socket serves only this fixture's resources.
func TestDockerGatewayCreateAndAutostart(t *testing.T) {
	const name, repo = "gateway-demo", "fixture:stable"
	image := "sha256:" + second
	var mu sync.Mutex
	var requests, created, started int
	var config M
	var host M
	state := ""
	d, root := newGatewayDocker(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests++
		out := json.NewEncoder(w)
		switch {
		case r.Method == "GET" && r.URL.Path == "/images/"+repo+"/json":
			_ = out.Encode(M{"Id": image, "RepoTags": []string{repo}, "RepoDigests": []string{"fixture@" + image}})
		case r.Method == "POST" && r.URL.Path == "/containers/create" && r.URL.Query().Get("name") == name:
			if state != "" || json.NewDecoder(r.Body).Decode(&config) != nil {
				http.Error(w, "unexpected create", http.StatusConflict)
				return
			}
			host, _ = config["HostConfig"].(M)
			delete(config, "HostConfig")
			state = "created"
			created++
			w.WriteHeader(http.StatusCreated)
			_ = out.Encode(M{"Id": first})
		case r.Method == "GET" && (r.URL.Path == "/containers/"+name+"/json" || r.URL.Path == "/containers/"+first+"/json"):
			if state == "" {
				http.NotFound(w, r)
				return
			}
			_ = out.Encode(M{"Id": first, "Name": "/" + name, "Image": config["Image"], "HostConfig": host,
				"Config": config, "State": M{"Status": state}})
		case r.Method == "POST" && r.URL.Path == "/containers/"+first+"/start" && state == "created":
			state = "running"
			started++
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected Engine request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	templateDir := filepath.Join(root, "boot/config/plugins/dockerMan/templates-user")
	autostart := filepath.Join(root, "var/lib/docker/unraid-autostart")
	for _, dir := range []string{templateDir, filepath.Dir(autostart)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	data := []byte("<Container version=\"2\"><Name>" + name + "</Name><Repository>" + repo + "</Repository><Network>none</Network></Container>")
	if err := os.WriteFile(filepath.Join(templateDir, "my-"+name+".xml"), data, 0600); err != nil {
		t.Fatal(err)
	}
	const sibling = "keep-running 7\n"
	if err := os.WriteFile(autostart, []byte(sibling), 0600); err != nil {
		t.Fatal(err)
	}
	h := newDockerGatewayHarness(t, d, "template:"+name, first)
	h.deny("docker.container.create", M{"target": "other", "start": true})
	h.deny("docker.autostart.update", M{"target": second, "enabled": true})
	mu.Lock()
	count := requests
	mu.Unlock()
	if count != 0 {
		t.Fatal("denied target reached the Engine")
	}
	h.apply("docker.container.create", M{"target": name, "start": true}, "create-one", "template:"+name, first)
	for _, step := range []struct {
		key     string
		input   M
		entries string
	}{
		{"enable", M{"target": first, "enabled": true, "wait_seconds": 13}, sibling + name + " 13\n"},
		{"disable", M{"target": first, "enabled": false}, sibling},
	} {
		ref := disk.Hash([]byte(first + ":" + name + ":" + step.entries))
		h.apply("docker.autostart.update", step.input, step.key, first, ref)
		got, err := os.ReadFile(autostart)
		if err != nil || string(got) != step.entries {
			t.Fatalf("%s did not preserve the expected DockerMan entries: %q, %v", step.key, got, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	labels, _ := config["Labels"].(M)
	if created != 1 || started != 1 || state != "running" || config["Image"] != image ||
		labels["net.unraid.docker.managed"] != "dockerman" || labels["io.github.lrvy.unraid-cli.template"] != name || host["NetworkMode"] != "none" {
		t.Fatalf("unexpected native create/start, labels, network or image: creates=%d starts=%d state=%s", created, started, state)
	}
}

// The deployment adapter's transaction and rollback have independent native
// tests. Bind the gateway dispatch here to the exact preflighted version.
type recordedDockerManagement struct {
	*adapters.Docker
	action, target, version string
	writes, reads           int
	settings                map[string]string
}

func (d *recordedDockerManagement) DeploymentVersion(_ context.Context, action, target string) (string, error) {
	d.reads++
	if action != d.action || target != d.target {
		return "", adapters.ErrNotApplied
	}
	return d.version, nil
}

func (d *recordedDockerManagement) Deploy(_ context.Context, action, target string, start bool, version string) (adapters.Reference, error) {
	d.writes++
	if action != d.action || target != d.target || start || version != d.version {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	return adapters.Reference{Ref: second}, nil
}

func (d *recordedDockerManagement) SettingsVersion(context.Context) (string, error) {
	d.reads++
	return d.version, nil
}

func (d *recordedDockerManagement) UpdateSettings(_ context.Context, fields map[string]string) (adapters.Reference, error) {
	d.writes++
	d.settings = maps.Clone(fields)
	return adapters.Reference{Ref: "settings-readback"}, nil
}

// A legacy backend supplies deployment versions but has no endpoint scope
// reader. Restrict its method set even as native Docker grows new methods.
type legacyGatewayDocker struct {
	adapters.DockerAPI
	dockerManagement
}

func TestDockerGatewayReplacementDispatch(t *testing.T) {
	for _, verb := range []string{"update", "update_image"} {
		t.Run(verb, func(t *testing.T) {
			action := "docker.container." + verb
			d := &recordedDockerManagement{Docker: adapters.NewDocker(filepath.Join(t.TempDir(), "unused.sock")), action: action, target: first, version: "config-a"}
			h := newDockerGatewayHarness(t, legacyGatewayDocker{d, d}, first, "network:frontend")
			if verb == "update_image" {
				path, _, _ := gatewayDockerPaths(action)
				check(t, h.req("POST", path, h.admin, "", M{"action": verb, "input": M{"target": first, "networks": []string{"frontend"}}}), 403)
			}
			h.deny(action, M{"target": second})
			if d.reads != 0 || d.writes != 0 {
				t.Fatal("out-of-scope operation reached the adapter")
			}
			input := M{"target": first}
			const path = "/workflows/docker.container/"
			p := check(t, h.req("POST", path+"plans", h.admin, "", M{"action": verb, "input": input}), 200)
			d.version = "config-b"
			check(t, h.req("POST", path+"actions/"+verb, h.admin, "stale", M{"input": input, "plan": p["id"]}), 409)
			if d.writes != 0 {
				t.Fatal("obsolete container state reached replacement")
			}
			h.apply(action, input, "replace", first, second)
			if d.writes != 1 {
				t.Fatal("replacement dispatched more than once")
			}
		})
	}
}

type scopedImageUpdateDocker struct {
	*recordedDockerManagement
	targets []string
}

func (d *scopedImageUpdateDocker) ImageUpdateVersion(_ context.Context, id string, targets []string) (string, error) {
	d.reads++
	if id != d.target || !slices.Equal(targets, d.targets) {
		return "", adapters.ErrImageNetworkScope
	}
	return d.version, nil
}

func TestDockerGatewayImageUpdateNetworkScope(t *testing.T) {
	const action = "docker.container.update_image"
	targets := []string{first, "network:backend", "network:frontend"}
	d := &scopedImageUpdateDocker{
		recordedDockerManagement: &recordedDockerManagement{action: action, target: first, version: "network-generation-1"},
		targets:                  targets,
	}
	h := newDockerGatewayHarness(t, d, first, "network:backend")
	planPath, actionPath, verb := gatewayDockerPaths(action)
	discovered := check(t, h.req("GET", "/openapi.json", h.admin, "", nil), 200)["paths"].(M)
	if discovered[actionPath] == nil {
		t.Fatal("container grant omitted image update from OpenAPI")
	}
	input := M{"target": first, "networks": []string{"frontend", "backend"}}
	h.deny(action, input)
	if d.reads != 0 || d.writes != 0 {
		t.Fatal("request with an unauthorized network reached the adapter")
	}

	h.state.Tokens[0].Targets = append(slices.Clone(targets), "network:unused")
	h.state.Tokens[1].Actions = []string{action}
	h.state.Tokens[1].Targets = slices.Clone(targets)
	h.save()
	for _, declared := range []M{
		{"target": first},
		{"target": first, "networks": []string{"frontend"}},
		{"target": first, "networks": []string{"frontend", "backend", "unused"}},
	} {
		check(t, h.req("POST", planPath, h.admin, "", M{"action": verb, "input": declared}), 403)
	}
	plan := check(t, h.req("POST", planPath, h.admin, "", M{"action": verb, "input": input}), 200)
	wantTargets := []any{first, "network:backend", "network:frontend"}
	if !reflect.DeepEqual(plan["targets"], wantTargets) || plan["versions"].(M)[first] != d.version {
		t.Fatalf("plan did not bind container and network scopes: %v", plan)
	}
	body := M{"plan": plan["id"], "input": input}
	d.targets = append(slices.Clone(targets), "network:newly-attached")
	stale := check(t, h.req("POST", actionPath, h.admin, "drifted", body), 409)
	if stale["code"] != "stale" || d.writes != 0 {
		t.Fatalf("network attachment drift reached dispatch: %v (writes=%d)", stale, d.writes)
	}

	d.targets = targets
	receipt := check(t, h.req("POST", actionPath, h.admin, "approved", body), 200)
	if receipt["status"] != "succeeded" || !reflect.DeepEqual(receipt["targets"], wantTargets) || d.writes != 1 {
		t.Fatalf("unexpected network-scoped dispatch: %v (writes=%d)", receipt, d.writes)
	}
	// Replacement removed the original. Replays must resolve from the
	// receipt even when the caller supplies the network set in another order.
	d.targets = nil
	reads := d.reads
	body["input"] = M{"target": first, "networks": []string{"backend", "frontend"}}
	replay := check(t, h.req("POST", actionPath, h.admin, "approved", body), 200)
	if !reflect.DeepEqual(replay, receipt) || d.reads != reads || d.writes != 1 {
		t.Fatal("replay re-read the original or dispatched another replacement")
	}
	// Equal grants do not transfer ownership of the run or its plan.
	check(t, h.req("GET", "/runs/"+receipt["id"].(string), h.reader, "", nil), 403)
	check(t, h.req("POST", actionPath, h.reader, "approved", body), 403)
	h.state.Tokens[0].Targets = []string{first, "network:backend"}
	h.save()
	check(t, h.req("POST", actionPath, h.admin, "approved", body), 403)
	check(t, h.req("GET", "/runs/"+receipt["id"].(string), h.admin, "", nil), 403)
	h.state.Tokens[0].Targets = []string{"network:frontend"}
	h.save()
	discovered = check(t, h.req("GET", "/openapi.json", h.admin, "", nil), 200)["paths"].(M)
	if discovered[actionPath] != nil {
		t.Fatal("network-only grant advertised a container image update")
	}
}

func TestDockerGatewayServiceSettings(t *testing.T) {
	d := &recordedDockerManagement{Docker: adapters.NewDocker(filepath.Join(t.TempDir(), "unused.sock")), version: "settings-a"}
	h := newDockerGatewayHarness(t, d, first)
	const action = "docker.settings.update"
	h.deny(action, M{"target": "host", "enabled": true})
	if d.reads != 0 || d.writes != 0 {
		t.Fatal("container grant reached host settings")
	}
	h.state.Tokens[0].Targets = []string{"host"}
	h.save()
	h.apply(action, M{"target": "host", "enabled": false, "stop_timeout": 20, "pid_limit": 42, "log_rotation": true,
		"log_size": "50m", "log_files": 3, "preserve_networks": true, "data_root_mode": "btrfs",
		"custom_network_driver": "ipvlan", "host_access": false}, "settings", "host", "settings-readback")
	want := map[string]string{"DOCKER_ENABLED": "no", "DOCKER_TIMEOUT": "20", "DOCKER_PID_LIMIT": "42", "DOCKER_LOG_ROTATION": "yes",
		"DOCKER_LOG_SIZE": "50m", "DOCKER_LOG_FILES": "3", "DOCKER_USER_NETWORKS": "preserve", "DOCKER_IMAGE_TYPE": "",
		"DOCKER_NETWORK_TYPE": "1", "DOCKER_ALLOW_ACCESS": ""}
	if d.writes != 1 || !maps.Equal(d.settings, want) {
		t.Fatalf("unexpected native settings after request replay: %v (writes=%d)", d.settings, d.writes)
	}
}

// A create plan for a name a container already uses must be refused as a
// conflict, not a backend 502 carrying the adapter's generic target error.
func TestDockerGatewayCreateExistingNameConflict(t *testing.T) {
	const name, repo = "hindsight-eval", "fixture:stable"
	image := "sha256:" + second
	d, root := newGatewayDocker(t, func(w http.ResponseWriter, r *http.Request) {
		out := json.NewEncoder(w)
		switch {
		case r.Method == "GET" && r.URL.Path == "/images/"+repo+"/json":
			_ = out.Encode(M{"Id": image, "RepoTags": []string{repo}, "RepoDigests": []string{"fixture@" + image}})
		case r.Method == "GET" && r.URL.Path == "/containers/"+name+"/json":
			_ = out.Encode(M{"Id": first, "Name": "/" + name, "Image": image, "State": M{"Status": "running"}})
		default:
			t.Errorf("unexpected Engine request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	templateDir := filepath.Join(root, "boot/config/plugins/dockerMan/templates-user")
	if err := os.MkdirAll(templateDir, 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte("<Container version=\"2\"><Name>" + name + "</Name><Repository>" + repo + "</Repository><Network>none</Network></Container>")
	if err := os.WriteFile(filepath.Join(templateDir, "my-"+name+".xml"), data, 0600); err != nil {
		t.Fatal(err)
	}
	h := newDockerGatewayHarness(t, d, "template:"+name)
	planPath, _, _ := gatewayDockerPaths("docker.container.create")
	got := check(t, h.req("POST", planPath, h.admin, "", M{"action": "create", "input": M{"target": name, "start": true}}), 409)
	if got["code"] != "container_exists" || got["message"] != "container name already exists" {
		t.Fatalf("unexpected conflict body: %v", got)
	}
}
