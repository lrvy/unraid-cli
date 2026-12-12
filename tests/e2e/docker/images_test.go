//go:build linux && amd64 && integration

package docker_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Each object is served verbatim. For an OCI image the config digest is its
// Engine image ID, while the registry digest hashes the manifest.
type registryBlob struct {
	body              []byte
	mediaType, digest string
	gets              atomic.Int32
}

func imageDigest(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }

func newRegistryBlob(mediaType string, body []byte) *registryBlob {
	return &registryBlob{body: body, mediaType: mediaType, digest: imageDigest(body)}
}

func (b *registryBlob) descriptor() map[string]any {
	return map[string]any{"mediaType": b.mediaType, "size": len(b.body), "digest": b.digest}
}

func testImages(t *testing.T, s managementSession) {
	const repo = "fixture/acceptance"
	const tag = "v1"
	const prefix = "/v2/" + repo + "/"
	const manifestType = "application/vnd.oci.image.manifest.v1+json"
	marshal := func(v any) []byte {
		t.Helper()
		b, err := json.Marshal(v)
		mustLive(t, err)
		return b
	}
	content := []byte("Unraid CLI local registry fixture\n")
	var layerTar, compressed bytes.Buffer
	tw := tar.NewWriter(&layerTar)
	mustLive(t, tw.WriteHeader(&tar.Header{Name: "fixture.txt", Typeflag: tar.TypeReg, Mode: 0644, Size: int64(len(content))}))
	_, err := tw.Write(content)
	mustLive(t, err)
	mustLive(t, tw.Close())
	gz := gzip.NewWriter(&compressed)
	_, err = gz.Write(layerTar.Bytes())
	mustLive(t, err)
	mustLive(t, gz.Close())
	layer := newRegistryBlob("application/vnd.oci.image.layer.v1.tar+gzip", compressed.Bytes())
	config := newRegistryBlob("application/vnd.oci.image.config.v1+json", marshal(map[string]any{
		"architecture": "amd64", "os": "linux",
		"config":  map[string]any{"Labels": map[string]string{acceptanceLabel: "image"}},
		"rootfs":  map[string]any{"type": "layers", "diff_ids": []string{imageDigest(layerTar.Bytes())}},
		"history": []map[string]string{{"created_by": "local acceptance fixture"}},
	}))
	manifest := newRegistryBlob(manifestType, marshal(map[string]any{"schemaVersion": 2, "mediaType": manifestType, "config": config.descriptor(), "layers": []map[string]any{layer.descriptor()}}))
	objects := map[string]*registryBlob{
		prefix + "manifests/" + tag:             manifest,
		prefix + "manifests/" + manifest.digest: manifest,
		prefix + "blobs/" + layer.digest:        layer,
		prefix + "blobs/" + config.digest:       config,
	}
	var registryRequests atomic.Int32
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registryRequests.Add(1)
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
		if r.URL.Path == "/v2/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		blob := objects[r.URL.Path]
		if blob == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Docker-Content-Digest", blob.digest)
		w.Header().Set("Content-Type", blob.mediaType)
		if r.Method == http.MethodGet {
			blob.gets.Add(1)
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(blob.body))
	}))
	t.Cleanup(registry.Close)
	if !strings.HasPrefix(registry.URL, "http://127.0.0.1:") {
		t.Fatal("registry must use the guest IPv4 loopback")
	}
	host := strings.TrimPrefix(registry.URL, "http://")
	repository := host + "/" + repo
	ref := repository + ":" + tag
	id := config.digest
	fixtureID := s.docker(t, "container", "inspect", "--format", "{{.Image}}", s.sibling)
	if fixtureID == id || !strings.HasPrefix(fixtureID, "sha256:") {
		t.Fatalf("unexpected protected fixture image ID %q", fixtureID)
	}
	imageIDs := func() []string { return strings.Fields(s.docker(t, "image", "ls", "-aq", "--no-trunc")) }
	if slices.Contains(imageIDs(), id) {
		t.Fatal("registry fixture image already exists before pull")
	}
	call := s.issue(t, []string{"docker.image.pull", "docker.image.list", "docker.image.remove"}, []string{"image:" + ref, "image:" + id})
	denied := func(action string, input map[string]any, apply bool) {
		t.Helper()
		stderr := call(t, 2, "docker.image", action, input, apply)
		if !bytes.Contains(stderr, []byte("HTTP 403")) {
			t.Fatalf("expected HTTP 403 for out-of-scope %s, got %s", action, stderr)
		}
	}
	denied("pull", map[string]any{"target": repository + ":ungranted"}, true)
	denied("list", map[string]any{}, false)
	denied("list", map[string]any{"target": fixtureID}, false)
	denied("remove", map[string]any{"target": fixtureID}, true)
	if registryRequests.Load() != 0 {
		t.Fatal("denied requests contacted the registry")
	}

	write := func(action, target, expectedRef string) {
		t.Helper()
		b := call(t, 0, "docker.image", action, map[string]any{"target": target}, true)
		var receipt struct {
			Action, Status string
			Targets        []string
			Results        []struct {
				Target, Status string
				Evidence       struct{ Ref string }
			}
		}
		mustLive(t, json.Unmarshal(b, &receipt))
		key := "image:" + target
		if receipt.Action != "docker.image."+action || receipt.Status != "succeeded" || !slices.Equal(receipt.Targets, []string{key}) || len(receipt.Results) != 1 {
			t.Fatalf("%s receipt did not confirm the scoped action: %s", action, b)
		}
		r := receipt.Results[0]
		if r.Target != key || r.Status != "succeeded" || r.Evidence.Ref != expectedRef {
			t.Fatalf("%s evidence mismatch: %s", action, b)
		}
	}
	write("pull", ref, id)
	if manifest.gets.Load() == 0 || config.gets.Load() == 0 || layer.gets.Load() == 0 {
		t.Fatalf("incomplete registry read: manifest=%d config=%d layer=%d", manifest.gets.Load(), config.gets.Load(), layer.gets.Load())
	}
	if got := s.docker(t, "image", "inspect", "--format", "{{.Id}}", ref); got != id {
		t.Fatalf("Engine resolved %s to %s, want %s", ref, got, id)
	}
	var result struct {
		Items []struct {
			ID            string
			Tags, Digests []string
		}
	}
	b := call(t, 0, "docker.image", "list", map[string]any{"target": id}, false)
	mustLive(t, json.Unmarshal(b, &result))
	if len(result.Items) != 1 || result.Items[0].ID != id || !slices.Contains(result.Items[0].Tags, ref) || !slices.Contains(result.Items[0].Digests, repository+"@"+manifest.digest) {
		t.Fatalf("scoped list lost canonical image identity: %s", b)
	}
	write("remove", id, "absent:"+id)
	if slices.Contains(imageIDs(), id) {
		t.Fatalf("removed ID %s remains in Engine inventory", id)
	}
	if got := s.docker(t, "image", "inspect", "--format", "{{.Id}}", fixtureID); got != fixtureID {
		t.Fatal("protected fixture image changed")
	}
}
