package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/disk"
)

type dockerGatewayHarness struct{ *fixture }

func newDockerGatewayHarness(t *testing.T, docker adapters.DockerAPI, targets ...string) dockerGatewayHarness {
	t.Helper()
	f := setup(t)
	f.s.Docker = docker
	f.state.Tokens[0].Targets = targets
	f.save()
	return dockerGatewayHarness{f}
}

func gatewayDockerRoot(t *testing.T) string {
	t.Helper()
	// macOS has a short sockaddr_un path limit and /tmp is a symlink. The
	// native adapter requires canonical paths for its private DockerMan tree.
	dir, err := os.MkdirTemp("/tmp", "docker-gateway-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func newGatewayDocker(t *testing.T, handler http.HandlerFunc) (*adapters.Docker, string) {
	t.Helper()
	root := gatewayDockerRoot(t)
	socket := filepath.Join(root, "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	return adapters.NewDocker(socket), root
}

func gatewayDockerPaths(action string) (string, string, string) {
	i := strings.LastIndexByte(action, '.')
	group, verb := "/workflows/"+action[:i]+"/", action[i+1:]
	return group + "plans", group + "actions/" + verb, verb
}

func (h dockerGatewayHarness) read(action string, input M, code int) M {
	h.t.Helper()
	_, path, _ := gatewayDockerPaths(action)
	return check(h.t, h.req("POST", path, h.admin, "", M{"input": input}), code)
}

func (h dockerGatewayHarness) deny(action string, input M) {
	h.t.Helper()
	plan, path, verb := gatewayDockerPaths(action)
	check(h.t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": input}), 403)
	check(h.t, h.req("POST", path, h.admin, "denied", M{"plan": "not-a-plan", "input": input}), 403)
}

func (h dockerGatewayHarness) apply(action string, input M, key, target, ref string) M {
	h.t.Helper()
	plan, path, verb := gatewayDockerPaths(action)
	p := check(h.t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": input}), 200)
	version, _ := p["versions"].(M)[target].(string)
	if p["action"] != action || !reflect.DeepEqual(p["targets"], []any{target}) || version == "" {
		h.t.Fatalf("incorrect plan for %s", action)
	}
	body := M{"plan": p["id"], "input": input}
	out := check(h.t, h.req("POST", path, h.admin, key, body), 200)
	if out["action"] != action || out["status"] != "succeeded" || out["request_id"] != key ||
		!reflect.DeepEqual(out["targets"], []any{target}) || len(out["results"].([]any)) != 1 {
		h.t.Fatalf("incorrect receipt for %s: %v", action, out)
	}
	row := out["results"].([]any)[0].(M)
	got, _ := row["evidence"].(M)["ref"].(string)
	if row["status"] != "succeeded" || row["target"] != target || got == "" || ref != "" && got != ref {
		h.t.Fatalf("incorrect target evidence for %s: %v", action, row)
	}
	for _, lookup := range []string{"/runs/" + out["id"].(string), "/runs/by-request/" + key} {
		got := check(h.t, h.req("GET", lookup, h.admin, "", nil), 200)
		if !reflect.DeepEqual(got, out) {
			h.t.Fatalf("lookup changed %s receipt", action)
		}
	}
	replay := check(h.t, h.req("POST", path, h.admin, key, body), 200)
	if !reflect.DeepEqual(replay, out) {
		h.t.Fatalf("replay changed %s receipt", action)
	}
	return out
}

func TestDockerGatewayNetworkWorkflow(t *testing.T) {
	third := strings.Repeat("c", 64)
	var network M
	var writes, requests atomic.Int32
	d, _ := newGatewayDocker(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch {
		case r.Method == "GET" && r.URL.Path == "/networks/demo":
			if network == nil {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(network)
		case r.Method == "POST" && r.URL.Path == "/networks/create":
			var definition M
			if json.NewDecoder(r.Body).Decode(&definition) != nil || definition["Name"] != "demo" ||
				definition["Driver"] != "bridge" || definition["CheckDuplicate"] != true || network != nil {
				http.Error(w, "invalid network create", 400)
				return
			}
			expectedID := first
			switch writes.Add(1) {
			case 3:
				expectedID = second
			case 5:
				expectedID = third
			}
			network = definition
			network["Id"], network["Scope"] = expectedID, "local"
			if expectedID == first {
				// Older inspect responses omit EnableIPv4 on IPv4 bridges.
				delete(network, "EnableIPv4")
			}
			json.NewEncoder(w).Encode(M{"Id": expectedID})
		case network != nil && r.Method == "DELETE" && r.URL.Path == "/networks/"+network["Id"].(string):
			writes.Add(1)
			network = nil
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected network Engine request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	h := newDockerGatewayHarness(t, d, "network:demo")
	input := func(name, subnet, gateway string) M {
		return M{"target": name, "subnet": subnet, "gateway": gateway, "internal": true}
	}
	original := input("demo", "10.22.0.0/24", "10.22.0.1")
	other := input("sibling", "10.23.0.0/24", "10.23.0.1")
	other["ipv6_subnet"] = "fd42::/64"
	for _, action := range []string{"docker.network.create", "docker.network.update"} {
		h.deny(action, other)
	}
	h.deny("docker.network.delete", M{"target": "sibling"})
	if requests.Load() != 0 {
		t.Fatal("out-of-scope network reached Engine")
	}
	h.apply("docker.network.create", original, "network-create", "network:demo", first)
	h.apply("docker.network.update", original, "network-unchanged", "network:demo", first)
	if writes.Load() != 1 {
		t.Fatal("unchanged network or replay mutated Engine")
	}
	dual := input("demo", "10.24.0.0/24", "10.24.0.1")
	dual["ipv6_enabled"], dual["ipv6_subnet"], dual["ipv6_gateway"] = true, "fd42::/64", "fd42::7"
	plan, path, verb := gatewayDockerPaths("docker.network.update")
	approved := check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": dual}), 200)
	dual["ipv6_gateway"] = "fd42::8"
	check(t, h.req("POST", path, h.admin, "altered-v6", M{"plan": approved["id"], "input": dual}), 409)
	if writes.Load() != 1 {
		t.Fatal("changed IPv6 input was dispatched against the approved plan")
	}
	h.apply("docker.network.update", dual, "network-replace", "network:demo", second)
	h.apply("docker.network.update", input("demo", "10.24.0.0/24", "10.24.0.1"), "network-keep-ipv6", "network:demo", second)
	v4 := input("demo", "10.24.0.0/24", "10.24.0.1")
	v4["ipv6_enabled"] = false
	h.apply("docker.network.update", v4, "network-turn-off-ipv6", "network:demo", third)
	h.apply("docker.network.delete", M{"target": "demo"}, "network-delete", "network:demo", "absent:"+third)
	if writes.Load() != 6 {
		t.Fatalf("want one create, two replacements and one delete; got %d writes", writes.Load())
	}
}

func TestDockerGatewayVolumeWorkflow(t *testing.T) {
	var volume M
	var marker atomic.Value
	var writes, requests atomic.Int32
	d, _ := newGatewayDocker(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.Method + " " + r.URL.Path {
		case "GET /volumes/sample":
			if volume == nil {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(volume)
		case "POST /volumes/create":
			var definition M
			if json.NewDecoder(r.Body).Decode(&definition) != nil || definition["Name"] != "sample" || definition["Driver"] != "local" || volume != nil {
				http.Error(w, "invalid volume create", 400)
				return
			}
			marker.Store(definition["Labels"].(M)["io.github.lrvy.unraid-cli.volume"].(string))
			writes.Add(1)
			volume = definition
			volume["Scope"], volume["CreatedAt"] = "local", "2026-01-10T10:11:12Z"
			json.NewEncoder(w).Encode(volume)
		case "DELETE /volumes/sample":
			if r.URL.Query().Get("force") != "false" || volume == nil {
				http.Error(w, "invalid volume remove", 400)
				return
			}
			volume = nil
			writes.Add(1)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected volume Engine request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	h := newDockerGatewayHarness(t, d, "volume:sample")
	other, selected := M{"target": "sibling"}, M{"target": "sample"}
	h.deny("docker.volume.create", other)
	h.deny("docker.volume.remove", other)
	h.read("docker.volume.list", other, 403)
	h.read("docker.volume.list", M{}, 403)
	if requests.Load() != 0 {
		t.Fatal("out-of-scope volume reached Engine")
	}
	run := h.apply("docker.volume.create", selected, "volume-create", "volume:sample", "")
	ref := run["results"].([]any)[0].(M)["evidence"].(M)["ref"]
	if ref != marker.Load() {
		t.Fatal("receipt did not bind the Engine creation marker")
	}
	rows := h.read("docker.volume.list", selected, 200)["items"]
	want := []any{M{"name": "sample", "driver": "local", "scope": "local", "created_at": "2026-01-10T10:11:12Z"}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatal(rows)
	}
	h.apply("docker.volume.remove", selected, "volume-remove", "volume:sample", "absent:sample")
	if writes.Load() != 2 {
		t.Fatal("volume replay changed Engine")
	}
}

func TestDockerGatewayTemplateWorkflow(t *testing.T) {
	var probes atomic.Int32
	d, root := newGatewayDocker(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/containers/demo/json" {
			t.Errorf("unexpected template Engine request %s %s", r.Method, r.URL.Path)
		}
		probes.Add(1)
		http.NotFound(w, r)
	})
	const catalogPath = "source/demo.xml"
	h := newDockerGatewayHarness(t, d, "template:demo", "template-source:"+catalogPath)
	dir := filepath.Join(root, "boot/config/plugins/dockerMan")
	if err := os.MkdirAll(filepath.Join(dir, "templates/source"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"demo.xml", "other.xml", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, "templates/source", name), []byte("<Container/>"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	h.read("docker.template.catalog.list", M{}, 403)
	h.read("docker.template.catalog.list", M{"target": "source/other.xml"}, 403)
	if got := h.read("docker.template.catalog.list", M{"target": catalogPath}, 200)["items"]; !reflect.DeepEqual(got, []any{catalogPath}) {
		t.Fatal(got)
	}
	edit := func(name string) M { return M{"target": name, "repository": "local-image:stable", "network": "none"} }
	h.deny("docker.template.save", edit("other"))
	h.deny("docker.template.delete", M{"target": "other"})
	h.read("docker.template.list", M{"target": "other"}, 403)
	if probes.Load() != 0 {
		t.Fatal("rejected template reached Engine")
	}
	userDir := filepath.Join(dir, "templates-user")
	if _, err := os.Stat(userDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("rejected write created templates-user")
	}
	run := h.apply("docker.template.save", edit("demo"), "template-save", "template:demo", "")
	path := filepath.Join(userDir, "my-demo.xml")
	data, err := os.ReadFile(path)
	if err != nil || run["results"].([]any)[0].(M)["evidence"].(M)["ref"] != disk.Hash(data) || !strings.Contains(string(data), "<Repository>local-image:stable</Repository>") {
		t.Fatal("file and template receipt disagree")
	}
	// A later DockerMan edit must survive replay of the older save.
	later := string(data) + "\n<!-- edited by DockerMan -->\n"
	if err := os.WriteFile(path, []byte(later), 0600); err != nil {
		t.Fatal(err)
	}
	_, save, _ := gatewayDockerPaths("docker.template.save")
	replay := check(t, h.req("POST", save, h.admin, "template-save", M{"input": edit("demo")}), 200)
	current, err := os.ReadFile(path)
	if err != nil || string(current) != later || !reflect.DeepEqual(replay, run) {
		t.Fatal("replay overwrote a later template generation")
	}
	if got := h.read("docker.template.list", M{"target": "demo"}, 200)["items"]; !reflect.DeepEqual(got, []any{"demo"}) {
		t.Fatal(got)
	}
	h.apply("docker.template.delete", M{"target": "demo"}, "template-delete", "template:demo", "absent:demo")
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) || probes.Load() != 1 {
		t.Fatal("delete or replay changed wrong template state")
	}
	h.state.Tokens[0].Targets = nil
	h.save()
	if got := h.read("docker.template.catalog.list", M{}, 200)["items"]; !reflect.DeepEqual(got, []any{catalogPath, "source/other.xml"}) {
		t.Fatal("catalog inventory disagrees with the private XML directory", got)
	}
	if got := h.read("docker.template.list", M{}, 200)["items"]; !reflect.DeepEqual(got, []any{}) {
		t.Fatal("user-template inventory should be empty after deletion", got)
	}
}

// Keep the native filesystem and Unix-socket preflight. A stale-plan regression
// must remain observable without ever invoking the workstation's emcmd.
type gatewayStoppedDocker struct {
	*adapters.Docker
	dispatched bool
}

func (d *gatewayStoppedDocker) UpdateSettings(context.Context, map[string]string) (adapters.Reference, error) {
	d.dispatched = true
	return adapters.Reference{}, adapters.ErrNotApplied
}

func TestDockerGatewayStoppedSettingsPreflight(t *testing.T) {
	root := gatewayDockerRoot(t)
	settings := filepath.Join(root, "boot/config/docker.cfg")
	array := filepath.Join(root, "var/local/emhttp/var.ini")
	original := "DOCKER_ENABLED=\"no\"\nDOCKER_TIMEOUT=\"15\"\n"
	for path, data := range map[string]string{settings: original, array: "fsState=\"Stopped\"\n"} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	d := &gatewayStoppedDocker{Docker: adapters.NewDocker(filepath.Join(root, "absent.sock"))}
	h := newDockerGatewayHarness(t, d, "host")
	input := M{"target": "host", "stop_timeout": 35}
	plan, apply, verb := gatewayDockerPaths("docker.settings.update")
	p := check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": input}), 200)
	if p["versions"].(M)["host"] != disk.Hash([]byte(original+":no:Stopped")) {
		t.Fatal("preflight did not bind configuration, absent socket and stopped filesystem")
	}
	changed := original + "DOCKER_LOG_FILES=\"2\"\n"
	if err := os.WriteFile(settings, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	key := "stale-docker-settings"
	check(t, h.req("POST", apply, h.admin, key, M{"plan": p["id"], "input": input}), 409)
	check(t, h.req("GET", "/runs/by-request/"+key, h.admin, "", nil), 404)
	current, err := os.ReadFile(settings)
	if err != nil || string(current) != changed || d.dispatched {
		t.Fatal("stale settings action reached dispatch or changed the replacement configuration")
	}
}
