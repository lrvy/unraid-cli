package adapters

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Synthetic manager files only. These tests do not run native tools or use
// the agent's production config paths.
func fixtureFile(t *testing.T, p, data string) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(data), 0600); e != nil {
		t.Fatal(e)
	}
}
func TestAccessGeneration(t *testing.T) {
	requireNativeFilesystem(t)
	// The project TMPDIR can be on FUSE without directory exchange support.
	parent, e := os.MkdirTemp("/tmp", "shares-generation-")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	dir := filepath.Join(parent, "shares")
	if e := os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	original := `shareReadList="alice,bob"` + "\n"
	for _, s := range []string{"one", "two", "other"} {
		fixtureFile(t, filepath.Join(dir, s+".cfg"), original)
	}
	if _, e := commitAccess(dir, "alice", []string{"one", "missing"}, "write"); e == nil {
		t.Fatal("accepted missing share")
	}
	for _, s := range []string{"one", "two", "other"} {
		b, e := os.ReadFile(filepath.Join(dir, s+".cfg"))
		if e != nil || string(b) != original {
			t.Fatal("failed transaction changed share")
		}
	}
	r, e := commitAccess(dir, "alice", []string{"one", "two"}, "write")
	if e != nil || r.Ref == "" {
		t.Fatalf("publish generation: %v", e)
	}
	for _, s := range []string{"one", "two", "other"} {
		b, e := os.ReadFile(filepath.Join(dir, s+".cfg"))
		if e != nil {
			t.Fatal(e)
		}
		if s == "other" {
			if string(b) != original {
				t.Fatal("changed unrelated config")
			}
			continue
		}
		m := parseINI(string(b))[""]
		if m["shareReadList"] != "bob" || m["shareWriteList"] != "alice" {
			t.Fatal("incorrect native access lists")
		}
	}
}
func TestShareRoot(t *testing.T) {
	parent := t.TempDir()
	for _, s := range []string{"one", "other"} {
		if e := os.Mkdir(filepath.Join(parent, s), 0700); e != nil {
			t.Fatal(e)
		}
	}
	fixtureFile(t, filepath.Join(parent, "one", "report"), "test")
	if e := os.Symlink("../other", filepath.Join(parent, "one", "escape")); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink("other", filepath.Join(parent, "alias")); e != nil {
		t.Fatal(e)
	}
	for _, pair := range [][2]string{{"one", "escape"}, {"one", "../other"}, {"one", parent}, {"alias", "."}} {
		if _, e := shareFiles(parent, pair[0], pair[1]); e == nil {
			t.Fatal("escaped synthetic share root")
		}
	}
	entries, e := shareFiles(parent, "one", ".")
	if e != nil || len(entries.Items) != 2 {
		t.Fatalf("expected two directory entries: %v", e)
	}
}
func TestLocalPluginApproval(t *testing.T) {
	requireNativeFilesystem(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "test.plg")
	data := `<PLUGIN name="test" version="1"></PLUGIN>`
	fixtureFile(t, p, data)
	approved, e := ApprovePlugins([]string{p})
	if e != nil {
		t.Fatal(e)
	}
	n := NativeSoftware{Approved: approved}
	path, b, e := n.manifest("test")
	if e != nil || path != p || !bytes.Equal(b, []byte(data)) {
		t.Fatal("approved manifest unavailable")
	}
	for _, id := range []string{"unlisted", "../test", p} {
		if _, _, e := n.manifest(id); e == nil {
			t.Fatal("unapproved manifest accepted")
		}
	}
	fixtureFile(t, p, data+"\n")
	if _, _, e := n.manifest("test"); e == nil {
		t.Fatal("changed manifest accepted")
	}
	link := filepath.Join(dir, "link.plg")
	if e = os.Symlink(p, link); e != nil {
		t.Fatal(e)
	}
	if _, e = ApprovePlugins([]string{link}); e == nil {
		t.Fatal("approved symlink")
	}
}
func TestSyntheticINI(t *testing.T) {
	m := parseINI("[\"disk1\"]\nid=\"disk-a\"\ndevice=\"sdb\"\n[\"disk2\"]\nid=\"disk-b\"\n")
	if m["disk1"]["id"] != "disk-a" || m["disk2"]["device"] != "" {
		t.Fatal("mixed disk sections")
	}
}

func TestSaveConfig(t *testing.T) {
	requireNativeFilesystem(t)
	p := filepath.Join(t.TempDir(), "media.cfg")
	fixtureFile(t, p, "# fixture\nshareComment=\"old\"\nshareReadList=\"reader\"\n")
	r, e := saveConfig(p, map[string]string{"shareComment": "new"})
	if e != nil || r.Ref == "" {
		t.Fatal("save config failed")
	}
	b, e := os.ReadFile(p)
	if e != nil || string(b) != "# fixture\nshareComment=\"new\"\nshareReadList=\"reader\"\n" {
		t.Fatal("did not preserve unrelated fields")
	}
}

func requireNativeFilesystem(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("requires the Linux amd64 native filesystem adapter")
	}
}
