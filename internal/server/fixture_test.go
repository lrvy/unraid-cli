package server

import (
	"bytes"
	"encoding/json"
	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/disk"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var first = strings.Repeat("a", 64)
var second = strings.Repeat("b", 64)

const life = "/workflows/docker.lifecycle/"

type fixture struct {
	t             *testing.T
	dir           string
	s             *Server
	state         config.State
	docker        *adapters.FakeDocker
	exec          *adapters.FakeExecer
	admin, reader string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, dir: t.TempDir(), state: config.Default(), admin: disk.ID(), reader: disk.ID(), docker: &adapters.FakeDocker{States: map[string]adapters.Container{}, Errors: map[string]error{}}, exec: &adapters.FakeExecer{}}
	for _, id := range []string{first, second} {
		f.docker.States[id] = adapters.Container{ID: id, State: "running", Version: "1"}
	}
	f.state.Mode = config.RW
	f.state.Tokens = []config.Token{{ID: "operator", Hash: disk.Hash([]byte(f.admin)), Created: time.Now()}, {ID: "observer", Hash: disk.Hash([]byte(f.reader)), Created: time.Now(), Actions: []string{"system.info.get", "docker.inspect.get"}}}
	f.save()
	f.restart()
	return f
}
func (f *fixture) save() {
	f.t.Helper()
	f.state.PolicyVersion++
	if e := config.Save(f.dir, f.state); e != nil {
		f.t.Fatal(e)
	}
}
func (f *fixture) restart() {
	f.t.Helper()
	if f.s != nil {
		f.s.Close()
	}
	a, _ := adapters.NewFake()
	a.Docker = f.docker
	a.Exec = f.exec
	s, e := NewWithAdapters(f.dir, "v0.1.0", a)
	if e != nil {
		f.t.Fatal(e)
	}
	f.s = s
	f.t.Cleanup(s.Close)
}
func (f *fixture) req(method, path, token, key string, v any) *httptest.ResponseRecorder {
	var b []byte
	if v != nil {
		b, _ = json.Marshal(v)
	}
	r := httptest.NewRequest(method, base+path, bytes.NewReader(b))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, r)
	// Bind a ledger case to the action it actually invoked, not a neighboring
	// plan, a metadata probe or just a passing test name. Never log the input.
	if workflow, verb, ok := strings.Cut(strings.TrimPrefix(path, "/workflows/"), "/actions/"); ok && method == "POST" {
		f.t.Logf("ledger-request %s.%s %d", workflow, verb, w.Code)
	}
	return w
}
func (f *fixture) upload(token, action, target string, body io.Reader) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", base+"/artifacts", body)
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-Filename", "synthetic.bin")
	r.Header.Set("X-Action", action)
	r.Header.Set("X-Target", target)
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, r)
	return w
}
func check(t *testing.T, w *httptest.ResponseRecorder, n int) M {
	t.Helper()
	if w.Code != n {
		t.Fatalf("HTTP %d, expected %d", w.Code, n)
	}
	var m M
	if json.Unmarshal(w.Body.Bytes(), &m) != nil {
		t.Fatal("invalid JSON response")
	}
	return m
}
func (f *fixture) plan(op string, input M) string {
	f.t.Helper()
	return check(f.t, f.req("POST", life+"plans", f.admin, "", M{"action": op, "input": input}), 200)["id"].(string)
}
func (f *fixture) call(op, plan, key string, input M) *httptest.ResponseRecorder {
	return f.req("POST", life+"actions/"+op, f.admin, key, M{"plan": plan, "input": input})
}
