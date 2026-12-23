package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// state.json holds token hashes and grants. A file whose permissions were
// widened, or a symlink swapped in for it, must not load.
func TestLoadRefusesWidenedOrSymlinkState(t *testing.T) {
	dir := t.TempDir()
	s := Default()
	s.Tokens = []Token{{ID: "t", Hash: "6b86b273ff34fce19d6b804eff5a3f5747ada4eaa22f1d49c01e52ddb7875b4b", Actions: []string{"system.info.get"}, Targets: []string{"host"}}}
	if err := Save(dir, s); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("widened state loaded: %v", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err != nil {
		t.Fatalf("private state refused: %v", err)
	}
	other := filepath.Join(dir, "elsewhere.json")
	if err := os.Rename(path, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, path); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("symlinked state loaded")
	}
	_ = time.Now
}
