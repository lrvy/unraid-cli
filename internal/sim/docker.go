// Package sim provides local test doubles for native Unraid services and commands.
package sim

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type containerState struct {
	Status, StartedAt, FinishedAt string
}

type container struct {
	ID           string `json:"Id"`
	State        containerState
	RestartCount int
	Config       jsontext.Value
}

// Engine serves the lifecycle subset of the Docker API over a private Unix socket.
type Engine struct {
	dir    string
	server *httptest.Server

	mu         sync.Mutex
	containers map[string]container
	calls      map[string]int
}

func StartEngine(t testing.TB) *Engine {
	t.Helper()
	e := &Engine{dir: t.TempDir(), containers: make(map[string]container), calls: make(map[string]int)}
	ln, err := net.Listen("unix", e.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/{id}/json", e.inspect)
	mux.HandleFunc("POST /containers/{id}/{op}", e.change)
	e.server = &httptest.Server{Listener: ln, Config: &http.Server{Handler: mux}}
	e.server.Start()
	t.Cleanup(e.Close)
	return e
}

func (e *Engine) SocketPath() string { return filepath.Join(e.dir, "docker.sock") }
func (e *Engine) Close()             { e.server.Close() }

func (e *Engine) Seed(id, state string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	const zero = "0001-01-01T00:00:00Z"
	s := containerState{Status: state, StartedAt: zero, FinishedAt: zero}
	if state == "running" {
		s.StartedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	e.containers[id] = container{ID: id, State: s, Config: jsontext.Value(`{}`)}
}

func (e *Engine) State(id string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.containers[id].State.Status
}

// Calls counts requests for a supported operation, including missing targets.
func (e *Engine) Calls(op string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[op]
}

func (e *Engine) inspect(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	e.calls["inspect"]++
	c, ok := e.containers[r.PathValue("id")]
	e.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, c)
}

func (e *Engine) change(w http.ResponseWriter, r *http.Request) {
	op := r.PathValue("op")
	if op != "start" && op != "stop" && op != "restart" {
		http.NotFound(w, r)
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls[op]++
	c, ok := e.containers[r.PathValue("id")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if op == "stop" {
		c.State.Status, c.State.FinishedAt = "exited", now
	} else {
		c.State.Status, c.State.StartedAt = "running", now
		c.State.FinishedAt = "0001-01-01T00:00:00Z"
		if op == "restart" {
			c.RestartCount++
		}
	}
	e.containers[c.ID] = c
	w.WriteHeader(http.StatusNoContent)
}
