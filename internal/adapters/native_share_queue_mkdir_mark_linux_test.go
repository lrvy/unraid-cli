//go:build linux

package adapters

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

const mkdirMarkTestNonce = "87244eef-6250-4476-af44-6a03041a7a64"

func TestQueuedMkdirMarkValidation(t *testing.T) {
	fd, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	for _, nonce := range []string{"", "../" + mkdirMarkTestNonce, mkdirMarkTestNonce + "\n", "87244eef62504476af446a03041a7a64", "87244eef-6250-4476-af44-6a03041a7a6g"} {
		if err := queuedMkdirMark(fd, nonce); !errors.Is(err, syscall.EINVAL) {
			t.Errorf("mark with invalid nonce %q: %v", nonce, err)
		}
		if match, err := queuedMkdirHasMark(fd, nonce); match || !errors.Is(err, syscall.EINVAL) {
			t.Errorf("read with invalid nonce %q: %v, %v", nonce, match, err)
		}
	}
	file, err := os.CreateTemp(t.TempDir(), "file")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := queuedMkdirMark(file, mkdirMarkTestNonce); !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("attempt to mark regular file: %v", err)
	}
}

func TestQueuedMkdirMarkKernel(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, "leaf")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	open := func(p string) *os.File {
		t.Helper()
		fd, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		return fd
	}
	fd := open(path)
	if match, err := queuedMkdirHasMark(fd, mkdirMarkTestNonce); err != nil || match {
		if errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			t.Skipf("filesystem or process cannot read trusted xattrs: %v", err)
		}
		t.Fatalf("unmarked directory: %v, %v", match, err)
	}
	if err := queuedMkdirMark(fd, mkdirMarkTestNonce); err != nil {
		if errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			t.Skipf("filesystem or process cannot create trusted xattrs: %v", err)
		}
		t.Fatal(err)
	}
	var stored [64]byte
	n, err := syscall.Getxattr(path, "trusted.unraid_cli.mkdir", stored[:])
	if err != nil || string(stored[:n]) != mkdirMarkTestNonce {
		t.Fatalf("stored trusted attribute: length %d, error %v", n, err)
	}
	renamed := filepath.Join(parent, "published")
	if err := os.Rename(path, renamed); err != nil {
		t.Fatal(err)
	}
	reopened := open(renamed)
	if err := queuedMkdirMark(reopened, mkdirMarkTestNonce); err != nil {
		t.Fatalf("repeat after rename and reopen: %v", err)
	}
	const otherNonce = "d43043c8-0658-411a-93dc-02023d027202"
	if match, err := queuedMkdirHasMark(reopened, otherNonce); match || !errors.Is(err, syscall.EEXIST) {
		t.Fatalf("conflicting nonce: %v, %v", match, err)
	}
	if err := queuedMkdirMark(reopened, otherNonce); !errors.Is(err, syscall.EEXIST) {
		t.Fatalf("attempt to replace mark: %v", err)
	}
	if match, err := queuedMkdirHasMark(reopened, mkdirMarkTestNonce); !match || err != nil {
		t.Fatalf("original mark after conflict: %v, %v", match, err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if match, err := queuedMkdirHasMark(open(path), mkdirMarkTestNonce); match || err != nil {
		t.Fatalf("different inode at original path: %v, %v", match, err)
	}
}
