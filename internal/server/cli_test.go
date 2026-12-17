package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// robustTempDir is t.TempDir with a retrying cleanup: the server can still be
// flushing a durable receipt when the test returns, and RemoveAll then races
// with the just-created entry ("directory not empty").
func robustTempDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "unraid-cli-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 20; i++ {
			if err := os.RemoveAll(d); err == nil {
				return
			} else if i == 19 {
				t.Logf("temp dir cleanup: %v", err)
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	return d
}

func validateDoc(t *testing.T, m M) {
	t.Helper()
	if m["openapi"] != "3.0.3" {
		t.Fatal("OpenAPI version")
	}
	info := m["info"].(M)
	if info["title"] == "" || info["version"] != "v0.1.0" {
		t.Fatal("missing info")
	}
	if len(m["components"].(M)["schemas"].(M)) == 0 {
		t.Fatal("missing schemas")
	}
	paths := m["paths"].(M)
	if len(paths) == 0 {
		t.Fatal("empty paths")
	}
	for path, ops := range paths {
		for method, op := range ops.(M) {
			if !strings.HasPrefix(path, "/") || len(op.(M)["responses"].(M)) == 0 {
				t.Fatalf("invalid %s %s", method, path)
			}
		}
	}
}
func TestA8TLSCommandLine(t *testing.T) {
	f := setup(t)
	var posts atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posts.Add(1)
		}
		f.s.ServeHTTP(w, r)
	}))
	defer ts.Close()
	bin := filepath.Join(robustTempDir(t), "unraid-cli")
	cmd := exec.Command("go", "build", "-trimpath", "-o", bin, "../../cmd/unraid-cli")
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("CLI build: %s", b)
	}
	file := filepath.Join(robustTempDir(t), "token")
	if e := os.WriteFile(file, []byte(f.admin+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	run := func(want int, args ...string) (M, string) {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"--server", ts.URL, "--token-file", file, "--json", "--insecure"}, args...)...)
		var out, stderr bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &stderr
		e := cmd.Run()
		code := 0
		if e != nil {
			var x *exec.ExitError
			if !errors.As(e, &x) {
				t.Fatal(e)
			}
			code = x.ExitCode()
		}
		if code != want {
			t.Fatalf("exit %d; expected %d, stderr %q", code, want, stderr.String())
		}
		var m M
		if code == 0 && out.Len() > 0 && json.Unmarshal(out.Bytes(), &m) != nil {
			t.Fatal("invalid stdout")
		}
		return m, strings.TrimSpace(stderr.String())
	}
	validateDoc(t, check(t, f.req("GET", "/openapi.json", f.admin, "", nil), 200))
	run(0, "info")
	run(0, "domains")
	run(0, "workflows")
	run(0, "workflow", "describe", "docker.lifecycle")
	info, _ := run(0, "call", "system.info", "--action", "get")
	if info["hostname"] == "" || info["uptime_seconds"].(float64) < 0 {
		t.Fatal("missing host evidence")
	}
	in := `{"target":"` + first + `"}`
	read, _ := run(0, "call", "docker.inspect", "--action", "get", "--input", in)
	if read["id"] != first || read["state"] != "running" {
		t.Fatal("wrong inspection")
	}
	n := posts.Load()
	args := []string{"call", "docker.lifecycle", "--action", "stop", "--input", in}
	run(2, args...)
	if posts.Load() != n {
		t.Fatal("CLI sent POST without --apply")
	}
	r, key := run(0, append(args, "--apply")...)
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(key) || r["request_id"] != key || r["status"] != "succeeded" {
		t.Fatal("missing request ID or completion evidence")
	}
	for _, id := range []string{key, r["id"].(string)} {
		got, _ := run(0, "run", "lookup", id)
		if got["id"] != r["id"] {
			t.Fatal("run lookup mismatch")
		}
	}
	inputFile := filepath.Join(t.TempDir(), "input.json")
	if e := os.WriteFile(inputFile, []byte(in), 0600); e != nil {
		t.Fatal(e)
	}
	plan, _ := run(0, "plan", "docker.lifecycle", "--action", "start", "--input", "@"+inputFile)
	n = posts.Load()
	run(0, "call", "docker.lifecycle", "--action", "start", "--input", "@"+inputFile, "--apply", "--plan", plan["id"].(string))
	if posts.Load() != n+1 {
		t.Fatal("explicit plan not used")
	}
	path := filepath.Join(t.TempDir(), "download")
	upload := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(upload, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	meta, _ := run(0, "artifact", "put", "--file", upload, "--action", "system.info.get", "--target", "host")
	if meta["owner"] != "operator" || meta["filename"] != "report.txt" || meta["target"] != "host" {
		t.Fatal("incorrect artifact binding")
	}
	ref, stderr := run(0, "credential", "put", "--file", upload, "--action", "identity.credential.set", "--target", "user:alice", "--kind", "password")
	if len(ref) != 1 || ref["ref"] == nil || strings.Contains(stderr, "sample") {
		t.Fatal("invalid write-only credential response")
	}
	run(0, "call", "docker.inspect.get", "--input-file", inputFile)
	run(0, "artifact", "get", meta["id"].(string), "--out", path)
	b, e := os.ReadFile(path)
	if e != nil || string(b) != "sample" {
		t.Fatal("download mismatch")
	}
}
