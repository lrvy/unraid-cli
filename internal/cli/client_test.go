package cli

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Main clones http.DefaultTransport. Route every dial to the test agent without
// changing the URL hostname used for policy checks and TLS verification.
func routeToTLSAgent(t *testing.T, handler http.HandlerFunc) *atomic.Bool {
	t.Helper()
	srv := httptest.NewTestServer(t, handler)
	srv.StartTLS()
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	var dialed atomic.Bool
	http.DefaultTransport = &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			dialed.Store(true)
			var d net.Dialer
			return d.DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}
	return &dialed
}

func unexpectedRequest(t *testing.T) http.HandlerFunc {
	return func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected HTTP request to %s (Authorization present: %t)", r.Host, r.Header.Get("Authorization") != "")
	}
}

func TestClientInsecureLoopback(t *testing.T) {
	routeToTLSAgent(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("missing bearer on loopback request")
		}
		io.WriteString(w, `{}`)
	})
	for _, host := range []string{"127.0.0.1", "[::1]", "localhost", "LoCaLhOsT"} {
		var out, stderr bytes.Buffer
		code := Main([]string{"--server", "https://" + host + ":19443", "--insecure", "--token", "fixture", "info"}, &out, &stderr, "test")
		if code != 0 || out.String() != "{}\n" {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", host, code, out.String(), stderr.String())
		}
	}
}

func TestClientRefusesRemoteInsecureBeforeDial(t *testing.T) {
	dialed := routeToTLSAgent(t, unexpectedRequest(t))
	for _, host := range []string{"nas.example", "localhost.example", "192.0.2.1", "[2001:db8::1]"} {
		var stderr bytes.Buffer
		code := Main([]string{"--server", "https://" + host + ":19443", "--insecure", "--token", "fixture", "info"}, io.Discard, &stderr, "test")
		if code != 2 || !strings.Contains(stderr.String(), "--insecure") || !strings.Contains(stderr.String(), "loopback") {
			t.Errorf("%s: exit %d, stderr %q", host, code, stderr.String())
		}
	}
	if dialed.Load() {
		t.Error("attempted a connection with --insecure outside loopback")
	}
}

func TestClientVerifiesTLSByDefault(t *testing.T) {
	// The self-signed httptest certificate covers 127.0.0.1 but not nas.example.
	for _, host := range []string{"127.0.0.1", "nas.example"} {
		t.Run(host, func(t *testing.T) {
			dialed := routeToTLSAgent(t, unexpectedRequest(t))
			var stderr bytes.Buffer
			code := Main([]string{"--server", "https://" + host + ":19443", "--token", "fixture", "info"}, io.Discard, &stderr, "test")
			if !dialed.Load() || code != 3 || !strings.Contains(stderr.String(), "agent connection failed") {
				t.Fatalf("expected TLS handshake failure, exit %d, stderr %q", code, stderr.String())
			}
		})
	}
}

func TestClientRefusesRedirect(t *testing.T) {
	target := httptest.NewTestServer(t, unexpectedRequest(t))
	target.StartTLS()
	origin := httptest.NewTestServer(t, http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	origin.StartTLS()
	var stderr bytes.Buffer
	code := Main([]string{"--server", origin.URL, "--insecure", "--token", "fixture", "info"}, io.Discard, &stderr, "test")
	if code != 3 || !strings.Contains(stderr.String(), "HTTP 307") {
		t.Fatalf("expected redirect refusal, exit %d, stderr %q", code, stderr.String())
	}
}
