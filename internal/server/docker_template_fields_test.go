package server

import (
	"bytes"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func TestDockerGatewayTypedTemplate(t *testing.T) {
	const action, name, target = "docker.template.save", "demo", "template:demo"
	// Synthetic marker to detect accidental disclosure in plans or run records.
	const marker = "template-test-marker-a65"
	d, root := newGatewayDocker(t, func(w http.ResponseWriter, r *http.Request) { t.Error("template save unexpectedly used the Engine") })
	h := newDockerGatewayHarness(t, d, target)
	base := filepath.Join(root, "boot/config/plugins")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	plan, save, verb := gatewayDockerPaths(action)
	credential := func() string {
		return check(t, h.req("POST", "/credentials", h.admin, "", M{"action": action, "target": target, "secret": marker}), 200)["ref"].(string)
	}
	ref := credential()
	field := M{"type": "variable", "target": "APP_KEY", "credential_ref": ref}
	in := M{"target": name, "repository": "image:tag", "network": "bridge", "cpuset": "0", "memory": "32m", "webui": "http://[IP]:[PORT:80]/", "config": []any{field, M{"type": "port", "target": "80", "value": "8080"}, M{"type": "label", "target": "example.role", "value": "test"}}}
	h.deny(action, M{"target": "sibling", "config": []any{field}})
	check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": M{"target": name, "memory": "16m"}}), 502)
	check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": M{"target": name, "repository": "image:tag", "network": "none", "config": []any{M{"type": "label", "target": "role", "credential_ref": ref}}}}), 422)
	field["credential_ref"] = check(t, h.req("POST", "/credentials", h.admin, "", M{"action": action, "target": target, "kind": "license_key", "value": marker}), 200)["ref"]
	check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": in}), 502)
	field["credential_ref"] = ref
	p := h.req("POST", plan, h.admin, "", M{"action": verb, "input": in})
	check(t, p, 200)
	if bytes.Contains(p.Body.Bytes(), []byte(marker)) || bytes.Contains(p.Body.Bytes(), []byte(ref)) {
		t.Fatal("credential data appeared in plan")
	}
	if _, err := os.Stat(filepath.Join(base, "dockerMan")); !os.IsNotExist(err) {
		t.Fatal("preflight wrote native directories")
	}
	out := h.apply(action, in, "typed-create", target, "")
	path := filepath.Join(base, "dockerMan/templates-user/my-demo.xml")
	data, err := os.ReadFile(path)
	if err != nil || disk.Hash(data) != out["results"].([]any)[0].(M)["evidence"].(M)["ref"] || !bytes.Contains(data, []byte(`Mask="true">template-test-marker-a65</Config>`)) {
		t.Fatal("native credential or file digest mismatch")
	}
	check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": in}), 502)

	in = M{"target": name, "cpuset": "", "webui": ""}
	p1 := check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": in}), 200)
	changed := append(bytes.Clone(data), []byte("<!-- edited by another client -->")...)
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	check(t, h.req("POST", save, h.admin, "typed-stale", M{"plan": p1["id"], "input": in}), 409)
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(changed, got) {
		t.Fatal("stale template save changed the file")
	}
	h.apply(action, in, "typed-clear", target, "")
	if err := filepath.WalkDir(h.dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if bytes.Contains(b, []byte(marker)) || bytes.Contains(b, []byte(ref)) {
			t.Fatal("credential data entered durable gateway state")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Another user's native visibility setting is preserved. Sending a new
	// credential to an existing unmasked variable must fail before dispatch.
	clear, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	unmasked := bytes.Replace(clear, []byte(`Mask="true"`), []byte(`Mask="false"`), 1)
	if err := os.WriteFile(path, unmasked, 0600); err != nil {
		t.Fatal(err)
	}
	field["credential_ref"] = credential()
	check(t, h.req("POST", plan, h.admin, "", M{"action": verb, "input": M{"target": name, "config": []any{field}}}), 502)
}
