//go:build linux && integration

package disk

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The guest runner supplies a fresh loop-backed FAT32 volume per mount policy.
func TestWriteOwnedFATPermissions(t *testing.T) {
	root := os.Getenv("UNRAID_TEST_FAT_MOUNT")
	if root == "" {
		t.Skip("requires the private FAT32 mount from the native guest runner")
	}
	var stat syscall.Statfs_t
	if err := syscall.Statfs(root, &stat); err != nil || stat.Type != 0x4d44 {
		t.Fatal("expected the test FAT volume")
	}
	dir, err := os.MkdirTemp(root, "private-write-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("clean private FAT test directory: %v", err)
		}
	})
	path := filepath.Join(dir, "config")
	before := "existing setting\n"
	after := "synthetic credential fixture\n"
	if err := os.WriteFile(path, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	initial, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	public := os.Getenv("UNRAID_TEST_FAT_UMASK") == "000"
	if public != (initial.Mode().Perm()&0077 != 0) {
		t.Fatal("mount permission mask did not take effect")
	}
	err = WriteOwned(path, []byte(after), 0600, os.Getuid(), os.Getgid())
	if public != (err != nil) {
		t.Fatalf("unexpected write result for mounted permissions %o: %v", initial.Mode().Perm(), err)
	}
	want := after
	if public {
		want = before
	}
	actual, err := os.ReadFile(path)
	if err != nil || string(actual) != want {
		t.Fatal("persisted bytes differ from the expected disposition")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "config" {
		t.Fatal("a temporary settings file remained")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != initial.Mode().Perm() {
		t.Fatal("unexpected FAT permissions after write")
	}
}
