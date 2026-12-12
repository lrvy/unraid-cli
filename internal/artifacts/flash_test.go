package artifacts

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func testArchive(w io.Writer, large bool) error {
	z := zip.NewWriter(w)
	h := &zip.FileHeader{Name: "bzimage", Method: zip.Store}
	f, e := z.CreateHeader(h)
	if e != nil {
		return e
	}
	n := 1
	if large {
		n = 273
	}
	chunk := bytes.Repeat([]byte("x"), 64<<10)
	for range n {
		if _, e = f.Write(chunk); e != nil {
			return e
		}
	}
	f, e = z.Create("config/go")
	if e == nil {
		_, e = io.WriteString(f, "generated\n")
	}
	if e != nil {
		return e
	}
	return z.Close()
}
func TestFlashStorePublishesOnlyValidatedArchives(t *testing.T) {
	store := Store{Dir: t.TempDir()}
	now := time.Now
	m := FlashArchive{Meta: Meta{ID: disk.ID(), Owner: "operator", Target: "host", Action: "storage.flash.backup.download", Filename: "backup.zip"}, SourceAction: "storage.flash.backup.create"}
	m, e := store.PublishFlash(t.Context(), m, now, time.Hour, func(ctx context.Context, w io.Writer) error { return testArchive(w, true) })
	if e != nil || m.Size < 16<<20 || len(m.SHA256) != 64 {
		t.Fatal("large ZIP was not published", e)
	}
	f, e := store.OpenFlash(m)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || st.Mode().Perm() != 0600 {
		t.Fatal("backup is not private")
	}
	m2, e := store.GetFlash(m.ID)
	if e != nil || m2.SHA256 != m.SHA256 {
		t.Fatal("missing durable digest")
	}
	store.RemoveExpiredFlash(m.ID, m.Expires)
	if _, e = store.GetFlash(m.ID); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("expired archive still present")
	}
	var z bytes.Buffer
	if e = testArchive(&z, false); e != nil {
		t.Fatal(e)
	}
	b := z.Bytes()
	pos := bytes.Index(b, []byte("xxxx"))
	if pos < 0 {
		t.Fatal("no payload")
	}
	b[pos] ^= 0x10
	for _, bad := range [][]byte{b, b[:20], []byte("unrelated")} {
		m.ID = disk.ID()
		_, e := store.PublishFlash(t.Context(), m, now, time.Hour, func(ctx context.Context, w io.Writer) error { _, e := w.Write(bad); return e })
		if e == nil {
			t.Fatal("corrupt ZIP published")
		}
		entries, _ := os.ReadDir(filepath.Join(store.Dir, "flash-archives"))
		if len(entries) != 1 || entries[0].Name() != "writer.lock" {
			t.Fatal("failed write left sensitive files")
		}
	}
	b[pos] ^= 0x10
	end := bytes.LastIndex(b, []byte("PK\x05\x06"))
	binary.LittleEndian.PutUint16(b[end+10:end+12], 1)
	if boundedZIPDirectory(bytes.NewReader(b), int64(len(b))) {
		t.Fatal("forged directory count accepted")
	}
}
func TestFlashWriterEnforcesBound(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	w := flashWriter{io.Discard, 6, cancel, ctx}
	if n, e := w.Write([]byte("123456")); e != nil || n != 6 {
		t.Fatal("valid chunk refused")
	}
	if n, e := w.Write([]byte("x")); !errors.Is(e, ErrFlashLimit) || n != 0 || ctx.Err() == nil {
		t.Fatal("overrun not stopped")
	}
}

func TestFlashNativeZIPStreamLayout(t *testing.T) {
	zipPath, err := exec.LookPath("zip")
	if err != nil {
		t.Skip("native zip executable unavailable")
	}
	tree := t.TempDir()
	if e := os.Mkdir(filepath.Join(tree, "config"), 0700); e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{"bzimage", "config/go"} {
		if e := os.WriteFile(filepath.Join(tree, p), []byte("generated fixture"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	store := Store{Dir: t.TempDir()}
	m := FlashArchive{Meta: Meta{ID: disk.ID(), Owner: "operator", Target: "host", Action: "storage.flash.backup.download", Filename: "backup.zip"}, SourceAction: "storage.flash.backup.create"}
	got, err := store.PublishFlash(t.Context(), m, time.Now, time.Hour, func(ctx context.Context, w io.Writer) error {
		cmd := exec.CommandContext(ctx, zipPath, "-6", "-qr", "-", "bzimage", "config")
		cmd.Dir = tree
		cmd.Stdout = w
		return cmd.Run()
	})
	if err != nil || got.Size == 0 {
		t.Fatal("cannot verify native streamable ZIP", err)
	}
}

func TestFlashConcurrentPublicationAndRestartCleanup(t *testing.T) {
	store := Store{Dir: t.TempDir()}
	newMeta := func() FlashArchive {
		return FlashArchive{Meta: Meta{ID: disk.ID(), Owner: "operator", Target: "host", Action: "storage.flash.backup.download", Filename: "fixture.zip"}, SourceAction: "storage.flash.backup.create"}
	}
	first := newMeta()
	entered, release := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		_, err := store.PublishFlash(t.Context(), first, time.Now, time.Hour, func(ctx context.Context, w io.Writer) error {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return testArchive(w, false)
		})
		finished <- err
	}()
	select {
	case <-entered:
	case err := <-finished:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("writer did not start")
	}
	other := Store{Dir: store.Dir}
	called := false
	_, err := other.PublishFlash(t.Context(), newMeta(), time.Now, time.Hour, func(ctx context.Context, w io.Writer) error { called = true; return nil })
	close(release)
	if e := <-finished; e != nil {
		t.Fatal(e)
	}
	if !errors.Is(err, ErrFlashBusy) || called {
		t.Fatal("two producers entered the same private store")
	}
	dir := filepath.Join(store.Dir, "flash-archives")
	orphans := []string{filepath.Join(dir, ".pending-fixture"), filepath.Join(dir, disk.ID()+".zip")}
	for _, path := range orphans {
		if err := os.WriteFile(path, []byte("generated staging bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	other.RestoreFlash(time.Now)
	for _, path := range orphans {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("restart retained unpublished data")
		}
	}
	m, err := store.GetFlash(first.ID)
	if err != nil {
		t.Fatal("restart removed a current archive")
	}
	other.RestoreFlash(func() time.Time { return m.Expires })
	for _, ext := range []string{".json", ".zip"} {
		if _, err := os.Stat(filepath.Join(dir, m.ID+ext)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("restart retained expired archive")
		}
	}
}
