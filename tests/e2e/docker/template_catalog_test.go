//go:build linux && amd64 && integration

package docker_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func testTemplateCatalog(t *testing.T, s managementSession) {
	requireAcceptanceGuest(t)
	const action = "docker.template.catalog.list"
	const root = "/boot/config/plugins/dockerMan/templates"
	list := func(call managementCall, input map[string]any) []string {
		t.Helper()
		var out struct{ Items []string }
		mustLive(t, json.Unmarshal(call(t, 0, "docker.template.catalog", "list", input, false), &out))
		if out.Items == nil {
			t.Fatal("catalog omitted its items array")
		}
		return out.Items
	}
	all := s.issue(t, []string{action}, nil)
	before := list(all, nil)
	mustLive(t, os.MkdirAll(root, 0755))
	dir, err := os.MkdirTemp(root, "acceptance-catalog-")
	mustLive(t, err)
	t.Cleanup(func() { mustLive(t, os.RemoveAll(dir)) })
	for _, name := range []string{"first.xml", "second.xml", "notes.txt"} {
		mustLive(t, os.WriteFile(filepath.Join(dir, name), []byte("<Container version=\"2\"><Name>fixture</Name></Container>"), 0644))
	}
	allowed := filepath.Join(filepath.Base(dir), "first.xml")
	sibling := filepath.Join(filepath.Base(dir), "second.xml")
	expected := append(slices.Clone(before), allowed, sibling)
	slices.Sort(expected)
	if got := list(all, nil); !slices.Equal(got, expected) {
		t.Fatal("DockerMan catalog disagrees with XML files placed in the private repository")
	}
	scoped := s.issue(t, []string{action}, []string{"template-source:" + allowed})
	if got := list(scoped, map[string]any{"target": allowed}); !slices.Equal(got, []string{allowed}) {
		t.Fatal("scoped catalog read did not return the selected repository path")
	}
	denied := scoped(t, 2, "docker.template.catalog", "list", map[string]any{"target": sibling}, false)
	if !strings.Contains(string(denied), "HTTP 403") {
		t.Fatal("expected a scope denial for the sibling repository path")
	}
	mustLive(t, os.RemoveAll(dir))
	if got := list(all, nil); !slices.Equal(got, before) {
		t.Fatal("catalog failed to return to the original on-disk inventory")
	}
}
