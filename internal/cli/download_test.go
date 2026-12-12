package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestArtifactGetStreamsBeforeReplacingOutput(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "result")
	if err := os.WriteFile(dst, []byte("previous"), 0644); err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat([]byte{0, 0xff, 0xd8, 0xfe}, 8192)
	const blocks = 513 // Above the legacy 16 MiB server payload limit.
	started, finish := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/artifacts/id" || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("unexpected artifact request")
		}
		w.Header().Set("Content-Length", strconv.Itoa(blocks*len(chunk)))
		for i := 0; i < blocks; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			if i == 7 {
				w.(http.Flusher).Flush()
				close(started)
				select {
				case <-finish:
				case <-r.Context().Done():
					return
				}
			}
		}
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-finish:
		default:
			close(finish)
		}
	}()
	var out, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Main([]string{"--server", srv.URL, "--token", "fixture", "artifact", "get", "id", "--out", dst}, &out, &stderr, "test")
	}()
	select {
	case <-started:
	case code := <-done:
		t.Fatalf("CLI returned early with code %d", code)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for response")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		streaming := false
		for _, entry := range entries {
			if entry.Name() == "result" {
				continue
			}
			info, err := entry.Info()
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("download staging file must be private")
			}
			streaming = info.Size() > 0
		}
		if streaming {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("artifact bytes have not reached the staging file while the transfer is in progress")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "previous" {
		t.Fatal("partial download replaced existing destination")
	}
	close(finish)
	if code := <-done; code != 0 || out.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("artifact download returned %d or wrote unexpected output", code)
	}
	checkArtifactFiles(t, dir, "result")
	f, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("saved artifact must be private")
	}
	actual, expected := sha256.New(), sha256.New()
	if n, err := io.Copy(actual, f); err != nil || n != int64(blocks*len(chunk)) {
		t.Fatal("saved artifact size mismatch")
	}
	for i := 0; i < blocks; i++ {
		expected.Write(chunk)
	}
	if !bytes.Equal(actual.Sum(nil), expected.Sum(nil)) {
		t.Fatal("saved artifact content mismatch")
	}
}

func TestArtifactGetFailuresLeaveDestinationIntact(t *testing.T) {
	for _, tt := range []struct{ status, code int }{{401, 2}, {403, 2}, {422, 2}, {404, 3}, {410, 3}, {500, 3}, {206, 3}, {200, 3}} {
		t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
			const marker = "private-artifact-or-error-message"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.status == 200 {
					w.Header().Set("Content-Length", strconv.Itoa(2*len(marker)))
				}
				w.WriteHeader(tt.status)
				fmt.Fprint(w, marker)
			}))
			defer srv.Close()
			dir := t.TempDir()
			dest := filepath.Join(dir, "result")
			if err := os.WriteFile(dest, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			code := Main([]string{"--server", srv.URL, "artifact", "get", "id", "--out", dest}, &out, &stderr, "test")
			if code != tt.code || out.Len() != 0 || strings.Contains(stderr.String(), marker) || stderr.Len() == 0 {
				t.Fatalf("unexpected status or output on failure, exit %d", code)
			}
			if b, err := os.ReadFile(dest); err != nil || string(b) != "original" {
				t.Fatal("failed download modified destination file")
			}
			checkArtifactFiles(t, dir, "result")
		})
	}
}

func TestArtifactGetChecksPublishedDigest(t *testing.T) {
	const payload = "fixture"
	for _, content := range []string{payload, "changed"} {
		t.Run(content, func(t *testing.T) {
			hash := sha256.Sum256([]byte(payload))
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(hash[:])+":")
				io.WriteString(w, content)
			}))
			defer srv.Close()
			dir := t.TempDir()
			dst := filepath.Join(dir, "backup.zip")
			if e := os.WriteFile(dst, []byte("existing"), 0600); e != nil {
				t.Fatal(e)
			}
			code := Main([]string{"--server", srv.URL, "artifact", "get", "fixture", "--out", dst}, io.Discard, io.Discard, "test")
			got, e := os.ReadFile(dst)
			if e != nil || (content == payload && (code != 0 || string(got) != payload)) || (content != payload && (code == 0 || string(got) != "existing")) {
				t.Fatal("incorrect download result after digest comparison")
			}
			checkArtifactFiles(t, dir, "backup.zip")
		})
	}
}

func TestArtifactGetEmptyAndRenameFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	dir := t.TempDir()
	dest := filepath.Join(dir, "new", "empty")
	call := func(path string) int {
		return Main([]string{"--server", srv.URL, "artifact", "get", "id", "--out", path}, io.Discard, io.Discard, "test")
	}
	if code := call(dest); code != 0 {
		t.Fatalf("empty artifact returned %d", code)
	}
	if st, err := os.Stat(dest); err != nil || st.Size() != 0 || st.Mode().Perm() != 0600 {
		t.Fatal("empty artifact missing or not private")
	}
	if code := call(filepath.Dir(dest)); code != 3 {
		t.Fatalf("rename onto directory returned %d", code)
	}
	checkArtifactFiles(t, dir, "new")
	checkArtifactFiles(t, filepath.Dir(dest), "empty")
}

func checkArtifactFiles(t *testing.T, dir, want string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != want {
		t.Fatal("unexpected directory contents after download")
	}
}
