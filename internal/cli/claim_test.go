package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestClaimWritesPrivateFileOnlyOnce(t *testing.T) {
	const ref = "00000000-0000-4000-8000-000000000012"
	const target = "apikey_name:sample"
	const value = "fixture-issued-key"
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var in map[string]string
		if r.Method != "POST" || r.URL.Path != "/api/v2/issued-keys/"+ref+"/claim" || json.NewDecoder(r.Body).Decode(&in) != nil || len(in) != 1 || in["target"] != target {
			t.Error("wrong claim contract")
		}
		if calls.Load() > 1 {
			http.Error(w, "unavailable", http.StatusGone)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"key": value})
	}))
	defer srv.Close()
	var out, stderr bytes.Buffer
	call := func(p string) int {
		return Main([]string{"--server", srv.URL, "credential", "claim", ref, "--target", target, "--out", p}, &out, &stderr, "test")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "key")
	if call(file) != 0 {
		t.Fatalf("claim failed: %s", stderr.String())
	}
	b, err := os.ReadFile(file)
	if err != nil || string(b) != value {
		t.Fatal("missing private credential")
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("credential file mode")
	}
	if out.String() != "{\"saved\":true}\n" || strings.Contains(stderr.String(), value) {
		t.Fatal("credential leaked or incorrect status")
	}
	if call(file) == 0 || calls.Load() != 1 {
		t.Fatal("existing destination consumed claim")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if call(link) == 0 || calls.Load() != 1 {
		t.Fatal("symlink destination consumed claim")
	}
	failed := filepath.Join(dir, "second")
	if call(failed) == 0 {
		t.Fatal("claimed twice")
	}
	if _, err := os.Stat(failed); !os.IsNotExist(err) {
		t.Fatal("failed claim left output")
	}
}

func TestClientRequiresTLSOutsideLoopback(t *testing.T) {
	var out, stderr bytes.Buffer
	if Main([]string{"--server", "http://192.0.2.1:9443", "info"}, &out, &stderr, "test") != 2 || !strings.Contains(stderr.String(), "TLS required") {
		t.Fatal("remote HTTP reached the transport")
	}
}
