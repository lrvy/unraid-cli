package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func TestDryRunHonorsPreflight(t *testing.T) {
	host, _ := catalog.Find("system.exec", "host")
	stop, _ := catalog.Find("docker.lifecycle", "stop")
	var plans, other atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v2/openapi.json":
			_ = json.NewEncoder(w).Encode(catalog.OpenAPI([]catalog.Action{host, stop}, "test"))
		case r.Method == "POST" && r.URL.Path == "/api/v2/workflows/docker.lifecycle/plans":
			plans.Add(1)
			_, _ = w.Write([]byte(`{"id":"preview"}`))
		default:
			other.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	for _, args := range [][]string{
		{"call", host.ID, "--dry-run"},
		{"call", host.ID, "--dry-run", "--apply", "--plan", "unused"},
		{"plan", host.ID},
	} {
		var out, stderr bytes.Buffer
		code := Main(slices.Concat([]string{"--server", srv.URL}, args, []string{"--input", `{"argv":["hostname"]}`}), &out, &stderr, "test")
		if code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "unsupported") || plans.Load() != 0 || other.Load() != 0 {
			t.Fatalf("unsupported preview: exit=%d, plans=%d, unexpected requests=%d", code, plans.Load(), other.Load())
		}
	}
	var out, stderr bytes.Buffer
	code := Main([]string{"--server", srv.URL, "call", stop.ID, "--apply", "--dry-run", "--input", `{"target":"` + strings.Repeat("a", 64) + `"}`}, &out, &stderr, "test")
	if code != 0 || plans.Load() != 1 || other.Load() != 0 || out.String() != "{\"id\":\"preview\"}\n" || stderr.Len() != 0 {
		t.Fatalf("supported preview: exit=%d, plans=%d, unexpected requests=%d", code, plans.Load(), other.Load())
	}
}
