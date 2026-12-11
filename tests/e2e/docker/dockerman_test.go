//go:build linux && amd64 && integration

package docker_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// DockerMan records start delays by container name. The gateway accepts only
// full Engine IDs and reports the native file generation it actually observed.
func testDockerman(t *testing.T, s managementSession) {
	t.Run("catalog", func(t *testing.T) { testTemplateCatalog(t, s) })
	t.Run("typed_template", func(t *testing.T) { testTypedTemplate(t, s) })
	t.Run("template", func(t *testing.T) {
		const name = "acceptance-unused-template"
		const repository = "cli-test-image:local"
		target := "template:" + name
		path := filepath.Join("/boot/config/plugins/dockerMan/templates-user", "my-"+name+".xml")
		read := s.issue(t, []string{"docker.template.list"}, nil)
		write := s.issue(t, []string{"docker.template.save", "docker.template.delete"}, []string{target})
		list := func(input map[string]any) []string {
			t.Helper()
			var out struct{ Items []string }
			mustLive(t, json.Unmarshal(read(t, 0, "docker.template", "list", input, false), &out))
			if out.Items == nil {
				t.Fatal("template.list omitted the items array")
			}
			return out.Items
		}
		before := list(nil)
		if slices.Contains(before, name) {
			t.Fatal("fixture template already exists")
		}
		for _, network := range []string{"none", "bridge"} {
			in := map[string]any{"target": name, "repository": repository, "network": network}
			out := write(t, 0, "docker.template", "save", in, true)
			data, err := os.ReadFile(path)
			mustLive(t, err)
			dockermanReceipt(t, out, "docker.template.save", target, fmt.Sprintf("%x", sha256.Sum256(data)))
			var template struct {
				XMLName                   xml.Name `xml:"Container"`
				Version                   string   `xml:"version,attr"`
				Name, Repository, Network string
			}
			mustLive(t, xml.Unmarshal(data, &template))
			if template.Version != "2" || template.Name != name || template.Repository != repository || template.Network != network {
				t.Fatalf("saved DockerMan template has unexpected fields: %+v", template)
			}
		}
		sel := map[string]any{"target": name}
		if got := list(sel); !slices.Equal(got, []string{name}) {
			t.Fatalf("template.list returned %v for %s", got, name)
		}
		out := write(t, 0, "docker.template", "delete", sel, true)
		dockermanReceipt(t, out, "docker.template.delete", target, "absent:"+name)
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected absent template file, got %v", err)
		}
		if got := list(nil); !slices.Equal(got, before) {
			t.Fatalf("template list after deletion = %v, want %v", got, before)
		}
	})
	t.Run("autostart", func(t *testing.T) {
		const path = "/var/lib/docker/unraid-autostart"
		const action = "docker.autostart.update"
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected a fresh guest autostart file, got %v", err)
		}
		nameOf := func(id string) string {
			t.Helper()
			return strings.TrimPrefix(s.docker(t, "inspect", "--type", "container", "--format", "{{.Name}}", id), "/")
		}
		target, sibling := nameOf(s.target), nameOf(s.sibling)
		if target != targetName || sibling != siblingName {
			t.Fatalf("unexpected Engine names for fixture IDs: %s, %s", target, sibling)
		}
		engineConfig := func() string {
			t.Helper()
			return s.docker(t, "inspect", "--type", "container", "--format", "{{.Id}} {{.State.Status}} {{.State.StartedAt}} {{json .HostConfig}} {{json .Config}}", s.sibling)
		}
		original := engineConfig()
		targetCall := s.issue(t, []string{action}, []string{s.target})
		siblingCall := s.issue(t, []string{action}, []string{s.sibling})
		set := func(call managementCall, id, name string, enabled bool, wait int, want string) {
			t.Helper()
			in := map[string]any{"target": id, "enabled": enabled}
			if enabled {
				in["wait_seconds"] = wait
			}
			out := call(t, 0, "docker.autostart", "update", in, true)
			data, err := os.ReadFile(path)
			if want == "" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected autostart file removal, got %v", err)
				}
			} else {
				mustLive(t, err)
				if !bytes.Equal(data, []byte(want)) {
					t.Fatalf("autostart entries = %q, want %q", data, want)
				}
			}
			ref := sha256.Sum256([]byte(id + ":" + name + ":" + string(data)))
			dockermanReceipt(t, out, action, id, fmt.Sprintf("%x", ref))
		}

		siblingRow := sibling + " 7\n"
		set(siblingCall, s.sibling, sibling, true, 7, siblingRow)
		for _, wait := range []int{0, 13, 5} {
			row := target
			if wait != 0 {
				row += " " + strconv.Itoa(wait)
			}
			set(targetCall, s.target, target, true, wait, siblingRow+row+"\n")
		}
		set(targetCall, s.target, target, false, 0, siblingRow)
		if got := engineConfig(); got != original {
			t.Fatal("sibling Engine configuration, start time or state changed during autostart edits")
		}
		set(siblingCall, s.sibling, sibling, false, 0, "")
	})
}

func dockermanReceipt(t *testing.T, raw []byte, action, target, ref string) {
	t.Helper()
	var receipt struct {
		Action, Status string
		Results        []struct {
			Target, Status string
			Evidence       struct{ Ref string }
		}
	}
	mustLive(t, json.Unmarshal(raw, &receipt))
	if receipt.Action != action || receipt.Status != "succeeded" || len(receipt.Results) != 1 {
		t.Fatalf("unexpected receipt for %s: %s", action, raw)
	}
	row := receipt.Results[0]
	if row.Target != target || row.Status != "succeeded" || row.Evidence.Ref != ref {
		t.Fatalf("unexpected result for %s: %+v", action, row)
	}
}
