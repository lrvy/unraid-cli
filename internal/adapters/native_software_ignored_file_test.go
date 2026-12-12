package adapters

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestIgnoredFileLifecycle(t *testing.T) {
	n := softwareFixture(t)
	ctx := func() softwareCacheSnapshot {
		t.Helper()
		v, err := n.readIgnoredFile()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	dir := n.path("/tmp/unraidcheck")
	absent := ctx()
	if absent.present || absent.generation == "" {
		t.Fatal(absent)
	}
	if err := n.commitIgnoredFile(absent, nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("absent delete created parent", err)
	}
	if err := n.commitIgnoredFile(absent, []byte("first"), false); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{dir: 0755, filepath.Join(dir, ignoredName): 0644} {
		st, err := os.Stat(path)
		if err != nil || st.Mode().Perm() != mode {
			t.Fatalf("stock-compatible initial mode for %s: got %v, %v", path, st, err)
		}
	}
	if err := os.Chmod(filepath.Join(dir, ignoredName), 0640); err != nil {
		t.Fatal(err)
	}
	osFixtureWrite(t, filepath.Join(dir, "result.json"), "sibling")
	first := ctx()
	if string(first.raw) != "first" || !first.present {
		t.Fatal(first)
	}
	if err := n.commitIgnoredFile(first, []byte("second"), false); err != nil {
		t.Fatal(err)
	}
	second := ctx()
	if string(second.raw) != "second" || first.generation == second.generation {
		t.Fatal(second)
	}
	st, err := os.Stat(filepath.Join(dir, ignoredName))
	if err != nil || st.Mode().Perm() != 0640 {
		t.Fatal("lost native mode", err)
	}
	if err = n.commitIgnoredFile(first, nil, true); err == nil {
		t.Fatal("stale clear accepted")
	}
	if err = n.commitIgnoredFile(second, nil, true); err != nil {
		t.Fatal(err)
	}
	if v := ctx(); v.present {
		t.Fatal(v)
	}
	b, err := os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil || string(b) != "sibling" {
		t.Fatal("changed result.json", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "result.json" {
		t.Fatal("unexpected leftovers", entries, err)
	}
}

func TestIgnoredFileRejectsAliasOrReplacedParent(t *testing.T) {
	n := softwareFixture(t)
	dir := n.path("/tmp/unraidcheck")
	sibling := n.path("/tmp/sibling")
	path := filepath.Join(dir, ignoredName)
	osFixtureWrite(t, filepath.Join(sibling, ignoredName), "other")
	if err := os.Symlink(sibling, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := n.readIgnoredFile(); err == nil {
		t.Fatal("followed parent symlink")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(sibling, ignoredName), path); err != nil {
		t.Fatal(err)
	}
	if _, err := n.readIgnoredFile(); err == nil {
		t.Fatal("followed final symlink")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(sibling, ignoredName), path); err != nil {
		t.Fatal(err)
	}
	if _, err := n.readIgnoredFile(); err == nil {
		t.Fatal("accepted hardlinked file")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	osFixtureWrite(t, path, "original")
	before, err := n.readIgnoredFile()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, dir+"-original"); err != nil {
		t.Fatal(err)
	}
	osFixtureWrite(t, path, "replacement")
	if err := n.commitIgnoredFile(before, nil, true); err == nil {
		t.Fatal("deleted replacement parent data")
	}
	for name, want := range map[string]string{path: "replacement", filepath.Join(sibling, ignoredName): "other", filepath.Join(dir+"-original", ignoredName): "original"} {
		b, err := os.ReadFile(name)
		if err != nil || string(b) != want {
			t.Fatal(name, err)
		}
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := n.readIgnoredFile(); err == nil {
		t.Fatal("accepted writable parent")
	}
}

func TestIgnoredFileConcurrentPlans(t *testing.T) {
	n := softwareFixture(t)
	file := n.path("/tmp/unraidcheck/ignored.json")
	osFixtureWrite(t, file, "base")
	before, err := n.readIgnoredFile()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan string, 2)
	start := make(chan struct{})
	for _, val := range []string{"one", "two"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := n.commitIgnoredFile(before, []byte(val), false); err == nil {
				results <- val
			}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	winner, ok := <-results
	if !ok {
		t.Fatal("neither plan published")
	}
	if _, ok := <-results; ok {
		t.Fatal("both plans published")
	}
	after, err := n.readIgnoredFile()
	if err != nil || string(after.raw) != winner {
		t.Fatal(after, err)
	}
}
