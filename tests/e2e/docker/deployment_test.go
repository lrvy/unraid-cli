//go:build linux && amd64 && integration

package docker_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type imageRevision struct{ manifest, config *registryBlob }
type deploymentRegistry struct {
	ref       string
	revisions []imageRevision
	current   atomic.Int32
}

// Each revision has the same real fixture executable but a distinct immutable
// config and manifest. Only the guest-local registry's v1 tag changes.
func newDeploymentRegistry(t *testing.T) *deploymentRegistry {
	return deploymentRegistryFixture(t, false)
}

// The optional final image lacks /fixture. OCI rejects its start after staging,
// which lets the test inspect the original container and its live attachments.
func deploymentRegistryFixture(t *testing.T, missingFinalExecutable bool) *deploymentRegistry {
	t.Helper()
	const repo = "fixture/deploy"
	const prefix = "/v2/" + repo + "/"
	const media = "application/vnd.oci.image.manifest.v1+json"
	raw, e := os.ReadFile("/fixture-root.tar")
	mustLive(t, e)
	makeLayer := func(data []byte) *registryBlob {
		var compressed bytes.Buffer
		gz := gzip.NewWriter(&compressed)
		_, err := gz.Write(data)
		mustLive(t, err)
		mustLive(t, gz.Close())
		return newRegistryBlob("application/vnd.oci.image.layer.v1.tar+gzip", compressed.Bytes())
	}
	layer := makeLayer(raw)
	objects := map[string]*registryBlob{}
	registry := &deploymentRegistry{}
	marshal := func(v any) []byte { b, e := json.Marshal(v); mustLive(t, e); return b }
	for revision := 1; revision <= 3; revision++ {
		if missingFinalExecutable && revision == 3 {
			var empty bytes.Buffer
			files := tar.NewWriter(&empty)
			mustLive(t, files.WriteHeader(&tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0755}))
			mustLive(t, files.Close())
			raw = empty.Bytes()
			layer = makeLayer(raw)
		}
		objects[prefix+"blobs/"+layer.digest] = layer
		config := newRegistryBlob("application/vnd.oci.image.config.v1+json", marshal(map[string]any{
			"architecture": "amd64", "os": "linux",
			"config":  map[string]any{"Cmd": []string{"/fixture"}, "Labels": map[string]string{acceptanceLabel: "deployment"}},
			"rootfs":  map[string]any{"type": "layers", "diff_ids": []string{imageDigest(raw)}},
			"history": []map[string]string{{"created_by": fmt.Sprintf("local fixture revision %d", revision)}},
		}))
		manifest := newRegistryBlob(media, marshal(map[string]any{"schemaVersion": 2, "mediaType": media, "config": config.descriptor(), "layers": []map[string]any{layer.descriptor()}}))
		registry.revisions = append(registry.revisions, imageRevision{manifest, config})
		objects[prefix+"manifests/"+manifest.digest] = manifest
		objects[prefix+"blobs/"+config.digest] = config
	}
	httpd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Method != "HEAD" {
			w.WriteHeader(405)
			return
		}
		w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
		if r.URL.Path == "/v2/" {
			w.WriteHeader(200)
			return
		}
		blob := objects[r.URL.Path]
		if r.URL.Path == prefix+"manifests/v1" {
			blob = registry.revisions[registry.current.Load()].manifest
		}
		if blob == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", blob.mediaType)
		w.Header().Set("Docker-Content-Digest", blob.digest)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(blob.body))
	}))
	t.Cleanup(httpd.Close)
	if !strings.HasPrefix(httpd.URL, "http://127.0.0.1:") {
		t.Fatal("registry must be guest loopback")
	}
	registry.ref = strings.TrimPrefix(httpd.URL, "http://") + "/" + repo + ":v1"
	return registry
}

func deploymentReceipt(t *testing.T, b []byte, action, scope string) string {
	t.Helper()
	var run struct {
		Action, Status string
		Results        []struct {
			Target, Status string
			Evidence       struct{ Ref string }
		}
	}
	mustLive(t, json.Unmarshal(b, &run))
	if run.Action != action || run.Status != "succeeded" || len(run.Results) != 1 || run.Results[0].Target != scope || run.Results[0].Status != "succeeded" || run.Results[0].Evidence.Ref == "" {
		t.Fatalf("unexpected %s receipt: %s", action, b)
	}
	return run.Results[0].Evidence.Ref
}

// Check the Engine configuration and the kernel affinity of the new container process.
func checkDeploymentCPU(t *testing.T, s managementSession, id, configured, effective string) {
	t.Helper()
	result := s.docker(t, "inspect", "--format", "{{.Id}}|{{.HostConfig.CpusetCpus}}|{{.State.Pid}}", id)
	fields := strings.Split(result, "|")
	if len(fields) != 3 || fields[0] != id || fields[1] != configured {
		t.Fatalf("unexpected replacement ID or configured CPU mask: %q", result)
	}
	pid, err := strconv.Atoi(fields[2])
	if err != nil || pid < 2 {
		t.Fatal("expected a running fixture PID")
	}
	status, err := os.ReadFile("/proc/" + fields[2] + "/status")
	mustLive(t, err)
	for line := range strings.SplitSeq(string(status), "\n") {
		if mask, ok := strings.CutPrefix(line, "Cpus_allowed_list:"); ok {
			if strings.TrimSpace(mask) != effective {
				t.Fatalf("process has CPUs %q, expected %q", strings.TrimSpace(mask), effective)
			}
			return
		}
	}
	t.Fatal("kernel did not report CPU affinity")
}

func testDeployment(t *testing.T, s managementSession) {
	const name = "acceptance-template-deployment"
	const template = "template:" + name
	reg := newDeploymentRegistry(t)
	initial := reg.revisions[0]
	image := s.issue(t, []string{"docker.image.pull"}, []string{"image:" + reg.ref})
	initialID := deploymentReceipt(t, image(t, 0, "docker.image", "pull", map[string]any{"target": reg.ref}, true), "docker.image.pull", "image:"+reg.ref)
	if initialID != initial.config.digest {
		t.Fatal("initial image mismatch")
	}
	makeTemplate := s.issue(t, []string{"docker.template.save", "docker.template.delete", "docker.container.create"}, []string{template})
	saved := makeTemplate(t, 0, "docker.template", "save", map[string]any{"target": name, "repository": reg.ref, "network": "none"}, true)
	deploymentReceipt(t, saved, "docker.template.save", template)
	in := map[string]any{"target": name, "start": true}
	old := deploymentReceipt(t, makeTemplate(t, 0, "docker.container", "create", in, true), "docker.container.create", template)
	verify := func(id string, revision imageRevision) {
		t.Helper()
		if !containerID.MatchString(id) {
			t.Fatal("invalid created full ID")
		}
		got := s.docker(t, "inspect", "--format", "{{.Id}} {{.Image}} {{.Name}} {{.State.Status}} {{index .Config.Labels \"io.github.lrvy.unraid-cli.template\"}}", id)
		if got != id+" "+revision.config.digest+" /"+name+" running "+name {
			t.Fatalf("bad replacement identity or state: %s", got)
		}
		var digests []string
		mustLive(t, json.Unmarshal([]byte(s.docker(t, "image", "inspect", "--format", "{{json .RepoDigests}}", revision.config.digest)), &digests))
		if !slices.Contains(digests, strings.TrimSuffix(reg.ref, ":v1")+"@"+revision.manifest.digest) {
			t.Fatal("replacement did not use the expected manifest digest")
		}
	}
	verify(old, initial)
	full := s.issue(t, []string{"docker.container.inspect"}, []string{old})
	var inspected struct {
		ID, Name, Image    string
		Config, HostConfig map[string]any
	}
	mustLive(t, json.Unmarshal(full(t, 0, "docker.container", "inspect", map[string]any{"target": old}, false), &inspected))
	if inspected.ID != old || inspected.Name != "/"+name || inspected.Image != initialID || inspected.Config == nil || inspected.HostConfig == nil {
		t.Fatal("incomplete native inspect document")
	}
	// Preserve changes made by another legitimate local controller after creation.
	updateArgs := []string{"update", "--restart", "unless-stopped", "--memory", "80m", "--cpuset-cpus", "0"}
	swapLimit := s.docker(t, "info", "--format", "{{.SwapLimit}}")
	switch swapLimit {
	case "true":
		updateArgs = append(updateArgs, "--memory-swap", "80m")
	case "false":
		t.Log("guest kernel does not expose swap limits")
	default:
		t.Fatalf("unexpected Engine swap limit capability %q", swapLimit)
	}
	s.docker(t, append(updateArgs, old)...)
	swap := s.docker(t, "inspect", "--format", "{{.HostConfig.MemorySwap}}", old)
	if _, err := strconv.ParseInt(swap, 10, 64); err != nil || swapLimit == "true" && swap != "83886080" {
		t.Fatalf("unexpected initial memory swap limit %s for capability %s", swap, swapLimit)
	}
	assertPreserved := func(id string) {
		t.Helper()
		if got := s.docker(t, "inspect", "--format", "{{.HostConfig.RestartPolicy.Name}} {{.HostConfig.Memory}} {{.HostConfig.MemorySwap}}", id); got != "unless-stopped 83886080 "+swap {
			t.Fatal("replacement lost real Engine resource limits", got)
		}
	}
	assertPreserved(old)
	replace := func(verb, id string) string {
		t.Helper()
		call := s.issue(t, []string{"docker.container." + verb}, []string{id})
		b := call(t, 0, "docker.container", verb, map[string]any{"target": id}, true)
		next := deploymentReceipt(t, b, "docker.container."+verb, id)
		if next == id || !containerID.MatchString(next) {
			t.Fatal("replacement ID unchanged")
		}
		if slices.Contains(strings.Fields(s.docker(t, "ps", "-aq", "--no-trunc")), id) {
			t.Fatal("original container remained after verified replacement")
		}
		assertPreserved(next)
		return next
	}
	// With no CPUset in the template the rebuild must preserve the runtime pin.
	rebuilt := replace("update", old)
	verify(rebuilt, initial)
	checkDeploymentCPU(t, s, rebuilt, "0", "0")

	// Explicitly clearing CPUset in DockerMan applies when this ID is rebuilt.
	path := "/boot/config/plugins/dockerMan/templates-user/my-" + name + ".xml"
	body, err := os.ReadFile(path)
	mustLive(t, err)
	if bytes.Contains(body, []byte("<CPUset")) || bytes.Count(body, []byte("</Container>")) != 1 {
		t.Fatal("expected a fresh user template without a CPUset field")
	}
	edit := bytes.Replace(body, []byte("</Container>"), []byte("<CPUset/></Container>"), 1)
	mustLive(t, os.WriteFile(path, edit, 0600))
	rebuilt = replace("update", rebuilt)
	verify(rebuilt, initial)
	parentCPUs, err := os.ReadFile("/sys/fs/cgroup/cpuset.cpus.effective")
	mustLive(t, err)
	effective := strings.TrimSpace(string(parentCPUs))
	if effective == "" || effective == "0" {
		t.Fatal("unpin test requires multiple effective guest CPUs")
	}
	checkDeploymentCPU(t, s, rebuilt, "", effective)
	reg.current.Store(1)
	updated := replace("update_image", rebuilt)
	verify(updated, reg.revisions[1])
	const cache = "/var/lib/docker/unraid-update-status.json"
	prior, e := os.ReadFile(cache)
	if e != nil && !os.IsNotExist(e) {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if prior == nil {
			_ = os.Remove(cache)
		} else if e := os.WriteFile(cache, prior, 0600); e != nil {
			t.Error(e)
		}
	})
	reg.current.Store(2)
	record := map[string]any{reg.ref: map[string]string{"status": "false", "local": reg.revisions[1].manifest.digest, "remote": reg.revisions[2].manifest.digest}}
	b, e := json.Marshal(record)
	mustLive(t, e)
	mustLive(t, os.WriteFile(cache, b, 0600))
	batch := s.issue(t, []string{"docker.containers.update_all"}, nil)
	current := deploymentReceipt(t, batch(t, 0, "docker.containers", "update_all", nil, true), "docker.containers.update_all", updated)
	verify(current, reg.revisions[2])
	// A stale DockerMan cache still names this candidate. The current digest
	// must suppress a redundant replacement even for a new CLI request.
	var repeat struct {
		Action, Status string
		Results        []json.RawMessage
	}
	mustLive(t, json.Unmarshal(batch(t, 0, "docker.containers", "update_all", nil, true), &repeat))
	if repeat.Action != "docker.containers.update_all" || repeat.Status != "succeeded" || len(repeat.Results) != 0 {
		t.Fatal("already-updated container selected for a second replacement")
	}
	verify(current, reg.revisions[2])
	assertPreserved(current)
	del := s.issue(t, []string{"docker.lifecycle.stop", "docker.container.remove"}, []string{current})
	del(t, 0, "docker.lifecycle", "stop", map[string]any{"target": current}, true)
	if state := s.docker(t, "inspect", "--format", "{{.State.Status}}", current); state != "exited" {
		t.Fatal("deployment still running during cleanup", state)
	}
	del(t, 0, "docker.container", "remove", map[string]any{"target": current}, true)
	if slices.Contains(strings.Fields(s.docker(t, "ps", "-aq", "--no-trunc")), current) {
		t.Fatal("deployment container still present after cleanup")
	}
	deleted := makeTemplate(t, 0, "docker.template", "delete", map[string]any{"target": name}, true)
	if deploymentReceipt(t, deleted, "docker.template.delete", template) != "absent:"+name {
		t.Fatal("missing template absence evidence")
	}
}
func testVolumeManagement(t *testing.T, s managementSession) {
	const name = "acceptance-managed-volume"
	const key = "volume:" + name
	call := s.issue(t, []string{"docker.volume.list", "docker.volume.create", "docker.volume.remove"}, []string{key})
	in := map[string]any{"target": name}
	if out := call(t, 2, "docker.volume", "remove", map[string]any{"target": fixtureVolume}, true); !bytes.Contains(out, []byte("HTTP 403")) {
		t.Fatal("expected volume scope denial")
	}
	marker := deploymentReceipt(t, call(t, 0, "docker.volume", "create", in, true), "docker.volume.create", key)
	if got := s.docker(t, "volume", "inspect", "--format", "{{index .Labels \"io.github.lrvy.unraid-cli.volume\"}}", name); got != marker {
		t.Fatal("wrong creation marker")
	}
	var out struct {
		Items []struct{ Name, Driver, Scope string }
	}
	mustLive(t, json.Unmarshal(call(t, 0, "docker.volume", "list", in, false), &out))
	if len(out.Items) != 1 || out.Items[0].Name != name || out.Items[0].Driver != "local" || out.Items[0].Scope != "local" {
		t.Fatal("wrong scoped volume listing")
	}
	if got := deploymentReceipt(t, call(t, 0, "docker.volume", "remove", in, true), "docker.volume.remove", key); got != "absent:"+name {
		t.Fatal("missing volume absence evidence")
	}
	rows := strings.Fields(s.docker(t, "volume", "ls", "-q"))
	if slices.Contains(rows, name) || !slices.Contains(rows, fixtureVolume) {
		t.Fatal("unexpected volume set after removal")
	}
}
