package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func TestRequestIDReplaysWithoutReplanning(t *testing.T) {
	const key = "00000000-0000-4000-8000-000000000012"
	var plans, calls atomic.Int32
	a, ok := catalog.Find("docker.lifecycle", "stop")
	if !ok {
		t.Fatal("missing test action")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/openapi.json":
			_ = json.NewEncoder(w).Encode(catalog.OpenAPI([]catalog.Action{a}, "test"))
		case "/api/v2/runs/by-request/" + key:
			if calls.Load() == 0 {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(`{"id":"run"}`))
		case "/api/v2/workflows/docker.lifecycle/plans":
			if plans.Add(1) != 1 {
				t.Error("replanned dispatched target")
			}
			_, _ = w.Write([]byte(`{"id":"plan"}`))
		case "/api/v2/workflows/docker.lifecycle/actions/stop":
			var body struct{ Plan string }
			if json.NewDecoder(r.Body).Decode(&body) != nil || r.Header.Get("Idempotency-Key") != key {
				t.Error("missing original key")
			}
			n := calls.Add(1)
			if n == 1 && body.Plan != "plan" || n == 2 && body.Plan != "" {
				t.Error("unexpected plan")
			}
			_, _ = w.Write([]byte(`{"id":"run"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	for range 2 {
		var out, stderr bytes.Buffer
		if Main([]string{"--server", srv.URL, "call", "docker.lifecycle.stop", "--input", `{"target":"` + strings.Repeat("a", 64) + `"}`, "--apply", "--request-id", key}, &out, &stderr, "test") != 0 {
			t.Fatal(stderr.String())
		}
		if stderr.String() != key+"\n" || out.String() != "{\"id\":\"run\"}\n" {
			t.Fatal("incorrect CLI streams")
		}
	}
}
