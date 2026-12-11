package adapters

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlashBackupFixedNativeProcess(t *testing.T) {
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	boot := filepath.Join(root, "boot")
	if e = os.MkdirAll(filepath.Join(boot, "config"), 0700); e != nil {
		t.Fatal(e)
	}
	write := func(p, data string, mode os.FileMode) {
		if e := os.WriteFile(p, []byte(data), mode); e != nil {
			t.Fatal(e)
		}
	}
	write(filepath.Join(boot, "bzimage"), "generated", 0600)
	mount := filepath.Join(root, "mountinfo")
	write(mount, "28 15 8:1 / "+boot+" rw - vfat /dev/test rw\n", 0600)
	var data bytes.Buffer
	if e = syntheticFlash(&data); e != nil {
		t.Fatal(e)
	}
	source := filepath.Join(root, "saved.zip")
	write(source, data.String(), 0600)
	tool := filepath.Join(root, "script")
	write(tool, "#!/bin/sh\n[ \"$#\" = 1 ] && [ \"$1\" = 8 ] || exit 7\nexec /bin/cat '"+source+"'\n", 0700)
	n := NativeStorage{flash: flashSource{boot: boot, mountInfo: mount, tool: tool, mountRoot: filepath.Join(root, "mnt")}}
	ctx := WithGrant(t.Context(), FlashBackupCreate, []string{"host"})
	v, e := n.FlashVersion(ctx)
	if e != nil {
		t.Fatal(e)
	}
	calls := 0
	started := func() error { calls++; return nil }
	var out bytes.Buffer
	if e = n.FlashBackup(t.Context(), v, 8, io.Discard, started); e == nil || calls != 0 {
		t.Fatal("grant missing")
	}
	if e = n.FlashBackup(ctx, "stale", 8, io.Discard, started); e == nil || calls != 0 {
		t.Fatal("stale mount launched writer")
	}
	if e = n.FlashBackup(ctx, v, 8, &out, started); e != nil || calls != 1 || !bytes.Equal(out.Bytes(), data.Bytes()) {
		t.Fatal("incorrect streamed native output", e)
	}
	linked := filepath.Join(boot, "config", "unrelated")
	if e = os.Symlink(root, linked); e != nil {
		t.Fatal(e)
	}
	if e = n.FlashBackup(ctx, v, 8, io.Discard, started); e == nil || calls != 1 {
		t.Fatal("followed a link outside the boot tree")
	}
	if e = os.Remove(linked); e != nil {
		t.Fatal(e)
	}
	const name = "test-v7.4.1-boot-backup-20260101-0100.zip"
	saved := filepath.Join(boot, name)
	write(saved, data.String(), 0600)
	ctx = WithGrant(context.Background(), FlashBackupDownload, []string{"host"})
	out.Reset()
	if e = n.SavedFlash(ctx, name, &out); e != nil || !bytes.Equal(out.Bytes(), data.Bytes()) {
		t.Fatal("saved backup stream mismatch", e)
	}
	for _, name := range []string{"../" + name, strings.Repeat("x", 400), "state.json"} {
		if e = n.SavedFlash(ctx, name, io.Discard); e == nil {
			t.Fatal("invalid saved selector")
		}
	}
	if e = os.Remove(saved); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(source, saved); e != nil {
		t.Fatal(e)
	}
	if e = n.SavedFlash(ctx, name, io.Discard); e == nil {
		t.Fatal("linked file accepted")
	}
}
