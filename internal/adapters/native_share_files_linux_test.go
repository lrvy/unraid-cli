//go:build linux

package adapters

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestNativeShareFilePreserveExtendedAttributes(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "media"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "media", "item")
	if err := os.WriteFile(file, []byte("old"), 0640); err != nil {
		t.Fatal(err)
	}
	attr := "user.synthetic_label"
	value := []byte("original")
	if err := syscall.Setxattr(file, attr, value, 0); err != nil {
		if errors.Is(err, syscall.ENOTSUP) {
			t.Skip("test filesystem lacks extended attributes")
		}
		t.Fatal(err)
	}
	req := ShareFileChange{Share: "media", Path: "item", Data: []byte("new")}
	const action = "shares.file.write"
	if _, err := changeShareFile(WithGrant(t.Context(), action, req.keys(action)), base, action, req); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 128)
	n, err := syscall.Getxattr(file, attr, got)
	if err != nil || !bytes.Equal(got[:n], value) {
		t.Fatalf("extended attribute lost: %v", err)
	}
}
