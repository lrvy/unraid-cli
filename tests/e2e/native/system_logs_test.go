//go:build linux && amd64 && integration

package native_test

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func testSystemLogFiles(t *testing.T, call func(*testing.T, string, map[string]any, any, ...string)) {
	data := bytes.Repeat([]byte("Unraid CLI guest log fixture\n"), 7500)
	for _, suffix := range []string{".log", ".log.gz"} {
		f, err := os.CreateTemp("/var/log", "unraid-cli-e2e-*"+suffix)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if e := os.Remove(f.Name()); e != nil && !errors.Is(e, os.ErrNotExist) {
				t.Error("fixture log cleanup failed")
			}
		})
		if suffix == ".log.gz" {
			g := gzip.NewWriter(f)
			_, err = g.Write(data)
			if e := g.Close(); err == nil {
				err = e
			}
		} else {
			_, err = f.Write(data)
		}
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		id := "runtime/" + filepath.Base(f.Name())
		var list struct {
			Items []struct {
				File string
				Size int64
			}
		}
		call(t, "system.logs.list", map[string]any{}, &list)
		seen := false
		for _, r := range list.Items {
			if r.File == id && r.Size == st.Size() {
				seen = true
			}
		}
		if !seen {
			t.Fatal("native log size missing from list")
		}
		var log struct {
			File, Text string
			Truncated  bool
		}
		call(t, "system.logs.get", map[string]any{"file": id}, &log)
		if log.File != id || !log.Truncated || !bytes.Equal([]byte(log.Text), data[len(data)-(128<<10):]) {
			t.Fatal("CLI tail differs from fixture log")
		}
	}
	f, e := os.CreateTemp("/usr/local/emhttp", "acceptance-*-syslog-20000101-1200.zip")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if e := os.Remove(f.Name()); e != nil && !errors.Is(e, os.ErrNotExist) {
			t.Error("download fixture cleanup failed")
		}
	})
	z := zip.NewWriter(f)
	w, e := z.Create("syslog")
	if e == nil {
		_, e = w.Write([]byte("Unraid CLI guest fixture"))
	}
	if zerr := z.Close(); e == nil {
		e = zerr
	}
	if ferr := f.Close(); e == nil {
		e = ferr
	}
	if e != nil {
		t.Fatal(e)
	}
	call(t, "system.logs.delete", map[string]any{"file": filepath.Base(f.Name())}, nil, "host")
	if _, e = os.Lstat(f.Name()); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("test-owned WebGUI download still exists")
	}
}
