package graphql

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifiedDocuments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	const key = "synthetic-api-key"
	if err := os.WriteFile(path, []byte(key+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UNRAID_GRAPHQL_API_KEY_FILE", path)
	t.Setenv("UNRAID_GRAPHQL_API_KEY", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query string `json:"query"`
		}
		if r.Method != "POST" || r.Header.Get("X-API-Key") != key || json.UnmarshalRead(r.Body, &req) != nil {
			t.Error("invalid GraphQL request")
			return
		}
		var fixture string
		switch req.Query {
		case versionQuery:
			fixture = "version"
		case infoQuery:
			fixture = "system.info.get"
		default:
			t.Error("unexpected document")
			return
		}
		b, e := os.ReadFile("testdata/7.4/" + fixture + ".json")
		if e != nil {
			t.Error(e)
			return
		}
		w.Write(b)
	}))
	defer server.Close()
	t.Setenv("UNRAID_GRAPHQL_URL", server.URL)
	g := NewFromEnv()
	if f := g.Probe(t.Context()); !f.Reachable || !f.Available || !SupportedVersion(f.Version) {
		t.Fatal("invalid probe")
	}
	i, e := g.Info(t.Context())
	if e != nil || i.Hostname != "fixture-host" || i.Uptime != 123 || i.UnraidVersion != "7.4.1" {
		t.Fatal("invalid host translation")
	}
}
func TestSupportedVersion(t *testing.T) {
	for _, tc := range []struct {
		version string
		want    bool
	}{
		{"4.37.12", true},
		{"4.37.12+023a3ca0", true},
		{"4.37.13", true},
		{"4.38.0", true},
		{"4.37.11", false},
		{"4.25.3", false},
		{"5.0.0", false},
		{"4.37", false},
		{"4.37.12-rc1", false},
		{"", false},
	} {
		if got := SupportedVersion(tc.version); got != tc.want {
			t.Errorf("SupportedVersion(%q) = %v, want %v", tc.version, got, tc.want)
		}
	}
}

func TestProbeReportsOldAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":{"info":{"versions":{"core":{"api":"4.25.3"}}}}}`)
	}))
	defer srv.Close()
	t.Setenv("UNRAID_GRAPHQL_URL", srv.URL)
	t.Setenv("UNRAID_GRAPHQL_API_KEY", "")
	g := NewFromEnv()
	f := g.Probe(t.Context())
	if !f.Reachable || !f.Available || f.Version != "4.25.3" || SupportedVersion(f.Version) {
		t.Fatalf("old API should be reachable, reported, and unsupported: %+v", f)
	}
}

func TestRejectUntrustedReplies(t *testing.T) {
	const key = "synthetic-private-value"
	t.Setenv("UNRAID_GRAPHQL_API_KEY", key)
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	for _, body := range []string{`{"errors":[{"message":"` + key + `"}],"data":{"info":{"versions":{"core":{"api":"4.25.3"}}}}}`, `{"data":null}`, `{"data":{"info":{"versions":{"core":{"api":"` + key + `"}}}}}`, strings.Repeat("x", 65537)} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
		t.Setenv("UNRAID_GRAPHQL_URL", srv.URL)
		g := NewFromEnv()
		f := g.Probe(t.Context())
		_, e := g.Info(t.Context())
		srv.Close()
		if !f.Reachable || f.Available || e == nil || strings.Contains(fmt.Sprint(f, e, logs.String()), key) {
			t.Fatal("unsafe GraphQL error handling")
		}
	}
}
