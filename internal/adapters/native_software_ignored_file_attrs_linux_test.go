package adapters

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestIgnoredFileLinuxMetadata(t *testing.T) {
	newFile := func(t *testing.T, dir, name string) *os.File {
		t.Helper()
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	set := func(t *testing.T, path, name string, value []byte) {
		t.Helper()
		err := syscall.Setxattr(path, name, value, 0)
		if errors.Is(err, syscall.ENOTSUP) {
			t.Skipf("test file system lacks %s support", name)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	get := func(t *testing.T, path, name string) []byte {
		t.Helper()
		b := make([]byte, 65536)
		n, err := syscall.Getxattr(path, name, b)
		if err != nil {
			t.Fatal(err)
		}
		return b[:n]
	}

	t.Run("pinned source and exact destination set", func(t *testing.T) {
		dir := t.TempDir()
		src, dst := newFile(t, dir, "source"), newFile(t, dir, "stage")
		want := []byte{0, 0x7f, 0, 0xff}
		set(t, src.Name(), "user.release", want)
		set(t, src.Name(), "user.empty", nil)
		set(t, dst.Name(), "user.release", []byte("older"))
		set(t, dst.Name(), "user.extra", []byte("stale"))
		if err := os.Rename(src.Name(), filepath.Join(dir, "renamed")); err != nil {
			t.Fatal(err)
		}
		decoy := newFile(t, dir, "source")
		set(t, decoy.Name(), "user.release", []byte("different inode"))
		if err := copyIgnoredAttrs(src, dst); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(get(t, dst.Name(), "user.release"), want) || len(get(t, dst.Name(), "user.empty")) != 0 {
			t.Fatal("staged inode differs from the pinned source")
		}
		if _, err := syscall.Getxattr(dst.Name(), "user.extra", nil); !errors.Is(err, syscall.ENODATA) {
			t.Fatalf("unexpected destination-only attribute state: %v", err)
		}
	})

	t.Run("POSIX access ACL copied and inherited entry removed", func(t *testing.T) {
		dir := t.TempDir()
		src, dst, plain := newFile(t, dir, "source"), newFile(t, dir, "stage"), newFile(t, dir, "plain")
		// linux/posix_acl_xattr.h v2 layout with a named user and an ACL mask.
		acl := binary.LittleEndian.AppendUint32(nil, 2)
		const undefined = ^uint32(0)
		for _, entry := range []struct {
			tag, perm uint16
			id        uint32
		}{{1, 6, undefined}, {2, 4, 65534}, {4, 0, undefined}, {16, 4, undefined}, {32, 0, undefined}} {
			acl = binary.LittleEndian.AppendUint16(acl, entry.tag)
			acl = binary.LittleEndian.AppendUint16(acl, entry.perm)
			acl = binary.LittleEndian.AppendUint32(acl, entry.id)
		}
		const name = "system.posix_acl_access"
		set(t, src.Name(), name, acl)
		if err := copyIgnoredAttrs(src, dst); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(get(t, dst.Name(), name), get(t, src.Name(), name)) {
			t.Fatal("staged inode has different ACL entries")
		}
		if err := copyIgnoredAttrs(plain, dst); err != nil {
			t.Fatal(err)
		}
		if _, err := syscall.Getxattr(dst.Name(), name, nil); !errors.Is(err, syscall.ENODATA) {
			t.Fatalf("unexpected ACL after copying the plain file: %v", err)
		}
	})
}
