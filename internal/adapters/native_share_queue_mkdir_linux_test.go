//go:build linux && amd64

package adapters

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestQueuedMkdirWritableCloneKernel(t *testing.T) {
	base := t.TempDir()
	if err := syscall.Mount("tmpfs", base, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=0700,size=4m"); err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			t.Skip("kernel mount fixture requires CAP_SYS_ADMIN")
		}
		t.Fatal(err)
	}
	defer func() {
		if err := syscall.Unmount(base, 0); err != nil {
			t.Errorf("fixture backing mount: %v", err)
		}
	}()
	if err := syscall.Mount("", base, "", syscall.MS_PRIVATE, ""); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(base, "stage")
	work := filepath.Join(base, "work")
	foreign := filepath.Join(base, "different")
	nested := filepath.Join(stage, "existing")
	later := filepath.Join(stage, "later")
	for _, p := range []string{stage, work, foreign, nested, later} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	preserve := filepath.Join(foreign, "private")
	if err := os.WriteFile(preserve, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mount(foreign, nested, "", syscall.MS_BIND, ""); err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			t.Skip("kernel mount fixture requires CAP_SYS_ADMIN")
		}
		t.Fatal(err)
	}
	defer syscall.Unmount(nested, 0)
	fd, err := os.Open(stage)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	id, err := mountQueuedMkdir(fd, work)
	if err != nil {
		t.Fatal(err)
	}
	detached := false
	defer func() {
		if !detached {
			if err := unmountQueuedMkdir(work, id); err != nil {
				t.Error("fixture unmount", err)
			}
		}
	}()
	if err = syscall.Mount(foreign, later, "", syscall.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	defer syscall.Unmount(later, 0)
	for _, name := range []string{"existing", "later"} {
		if _, err = os.Stat(filepath.Join(work, name, "private")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("foreign mount exposed", err)
		}
	}
	if err = os.Symlink(preserve, filepath.Join(stage, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err = os.ReadFile(filepath.Join(work, "link")); !errors.Is(err, syscall.ELOOP) {
		t.Fatal("clone followed a symlink", err)
	}
	if err = os.Mkdir(filepath.Join(work, queuedMkdirLeaf), 0700); err != nil {
		t.Fatal("worker view is not writable", err)
	}
	held, err := os.Open(filepath.Join(work, queuedMkdirLeaf))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err = unmountQueuedMkdir(work, id); !errors.Is(err, syscall.EBUSY) {
		t.Fatal("busy view detached", err)
	}
	if err = held.Close(); err != nil {
		t.Fatal(err)
	}
	if err = unmountQueuedMkdir(work, "stale"); err == nil {
		t.Fatal("wrong mount detached")
	}
	if err = unmountQueuedMkdir(work, id); err != nil {
		t.Fatal(err)
	}
	detached = true
	if _, err = os.Stat(filepath.Join(work, queuedMkdirLeaf)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("mountpoint not empty", err)
	}
	st, err := os.Lstat(filepath.Join(stage, queuedMkdirLeaf))
	if err != nil || !st.IsDir() {
		t.Fatal("directory not in authoritative stage", err)
	}
	if b, err := os.ReadFile(preserve); err != nil || string(b) != "original" {
		t.Fatal("foreign data changed", err)
	}
}
