// Package disk provides atomic, durable replacement of private state files.
package disk

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func ID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
func Hash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func Save(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return Write(path, b)
}
func Load(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
func Write(path string, b []byte) error {
	return replace(path, b, nil, false)
}

// WriteOwned applies the native file's owner and permissions to the temporary
// inode before publishing it. Private state files use Write.
func WriteOwned(path string, b []byte, mode os.FileMode, uid, gid int) error {
	return replace(path, b, func(f *os.File) error {
		// vfat and some FUSE mounts cannot store ownership or permissions;
		// their chmod/chown answer EPERM/ENOTSUP even for root.
		if err := f.Chown(uid, gid); err != nil && !errors.Is(err, syscall.EPERM) && !errors.Is(err, syscall.ENOTSUP) && !errors.Is(err, syscall.EOPNOTSUPP) {
			return err
		}
		if err := f.Chmod(mode); err != nil && !errors.Is(err, syscall.EPERM) && !errors.Is(err, syscall.ENOTSUP) && !errors.Is(err, syscall.EOPNOTSUPP) {
			return err
		}
		return nil
	}, mode.Perm()&0077 == 0)
}

// fatPermissions is a test-only hook that emulates a mount which accepts
// chmod but does not enforce it (the FAT /boot flash). Nil in production.
var fatPermissions func(path string) error

// FatPermissionsHook installs the test emulation (tests only).
func FatPermissionsHook(f func(path string) error) { fatPermissions = f }

func fatHook(name string) error {
	if fatPermissions != nil {
		return fatPermissions(name)
	}
	return nil
}

func replace(path string, b []byte, configure func(*os.File) error, requirePrivate bool) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	// Some mounts synthesize permissions even when chmod succeeds. Check the
	// empty temporary file before writing bytes intended only for its owner.
	if requirePrivate {
		if err := configure(f); err != nil {
			return err
		}
		if err := fatHook(f.Name()); err != nil {
			return err
		}
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0077 != 0 {
			return fmt.Errorf("filesystem does not enforce owner-only file permissions")
		}
	}
	if _, err = f.Write(b); err != nil {
		return err
	}
	if configure != nil && !requirePrivate {
		if err = configure(f); err != nil {
			return err
		}
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
