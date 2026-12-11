//go:build linux && amd64

package adapters

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestQueueDispatchKernelSearchAnchor(t *testing.T) {
	scratch := t.TempDir()
	source := filepath.Join(scratch, "source")
	sibling := filepath.Join(scratch, "sibling")
	target := filepath.Join(scratch, "clone")
	for _, d := range []string{source, sibling, target, filepath.Join(source, "mounted"), filepath.Join(source, "later")} {
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	fixtureFile(t, filepath.Join(source, "inside"), "original")
	fixtureFile(t, filepath.Join(sibling, "outside"), "sibling")
	nested := filepath.Join(source, "mounted")
	if err := syscall.Mount(sibling, nested, "", syscall.MS_BIND, ""); err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			t.Skip("kernel mount fixture requires CAP_SYS_ADMIN")
		}
		t.Fatal(err)
	}
	defer syscall.Unmount(nested, syscall.MNT_DETACH)
	src, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if err = mountSearchRoot(src, target); err != nil {
		t.Fatal(err)
	}
	defer unmountSearchRoot(target)
	if data, err := os.ReadFile(filepath.Join(target, "inside")); err != nil || string(data) != "original" {
		t.Fatal("original scope missing", err)
	}
	if _, err = os.Stat(filepath.Join(target, "mounted", "outside")); !os.IsNotExist(err) {
		t.Fatal("inherited preexisting nested mount")
	}
	later := filepath.Join(source, "later")
	if err = syscall.Mount(sibling, later, "", syscall.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	defer syscall.Unmount(later, syscall.MNT_DETACH)
	if _, err = os.Stat(filepath.Join(target, "later", "outside")); !os.IsNotExist(err) {
		t.Fatal("later mount propagated")
	}
	if err = os.WriteFile(filepath.Join(target, "unexpected"), nil, 0600); !errors.Is(err, syscall.EROFS) {
		t.Fatal("search view is writable", err)
	}
	moved := filepath.Join(scratch, "renamed")
	if err = os.Rename(source, moved); err != nil {
		t.Fatal(err)
	}
	// Remove only the newly created synthetic mountpoints before TempDir cleanup.
	defer syscall.Unmount(filepath.Join(moved, "mounted"), syscall.MNT_DETACH)
	defer syscall.Unmount(filepath.Join(moved, "later"), syscall.MNT_DETACH)
	if err = os.Symlink(sibling, source); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(target, "outside")); !os.IsNotExist(err) {
		t.Fatal("retargeted source escaped")
	}
}
