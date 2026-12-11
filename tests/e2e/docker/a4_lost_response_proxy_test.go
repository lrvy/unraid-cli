//go:build linux || darwin

package docker_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/sim"
)

type lostResponseProxy struct {
	mu                  sync.Mutex
	attempts, committed int
	dropped             int
	readbackAvailable   bool
}

// Setting false before planning still permits inspection until the Engine
// has acknowledged the stop. Setting true restores inspection after restart.
func (p *lostResponseProxy) setReadbackAvailable(available bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.readbackAvailable = available
}

func (p *lostResponseProxy) counts() (attempts, committed, dropped int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempts, p.committed, p.dropped
}

func startLostResponseProxy(t *testing.T, upstreamSocket, listenPath, target string) *lostResponseProxy {
	t.Helper()
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(target) || !filepath.IsAbs(upstreamSocket) || !filepath.IsAbs(listenPath) || listenPath == upstreamSocket {
		t.Fatal("lost-response fixture requires two distinct Unix sockets and a full container ID")
	}
	st, err := os.Stat(upstreamSocket)
	if err != nil || st.Mode()&os.ModeSocket == 0 {
		t.Fatal("upstream Docker fixture is not a Unix socket")
	}
	listener, err := net.Listen("unix", listenPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(listenPath, 0600); err != nil {
		listener.Close()
		t.Fatal(err)
	}
	dial := net.Dialer{Timeout: 3 * time.Second}
	upstream := &http.Transport{
		ResponseHeaderTimeout: 30 * time.Second,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial.DialContext(ctx, "unix", upstreamSocket)
		},
	}
	t.Cleanup(upstream.CloseIdleConnections)
	p := &lostResponseProxy{readbackAvailable: true}
	inspect := "/containers/" + target + "/json"
	stop := "/containers/" + target + "/stop"
	handle := func(w http.ResponseWriter, r *http.Request) {
		// Match the literal on-the-wire route, including the absence of a query.
		// Build a new request, excluding client-supplied headers and forwarding data.
		isInspect := r.Method == http.MethodGet && r.RequestURI == inspect
		isStop := r.Method == http.MethodPost && r.RequestURI == stop
		if (!isInspect && !isStop) || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			http.Error(w, "outside fixture scope", http.StatusForbidden)
			return
		}
		p.mu.Lock()
		if isStop {
			p.attempts++
			if p.attempts > 1 {
				p.mu.Unlock()
				http.Error(w, "stop already attempted", http.StatusConflict)
				return
			}
		}
		unavailable := isInspect && p.committed != 0 && !p.readbackAvailable
		p.mu.Unlock()
		if unavailable {
			http.Error(w, "fixture readback unavailable", http.StatusServiceUnavailable)
			return
		}
		request, err := http.NewRequestWithContext(r.Context(), r.Method, "http://docker"+r.RequestURI, nil)
		if err != nil {
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		resp, err := upstream.RoundTrip(request)
		if err != nil {
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		if !isStop || resp.StatusCode != http.StatusNoContent {
			w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
			w.WriteHeader(resp.StatusCode)
			_, _ = io.Copy(w, resp.Body)
			return
		}
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			http.Error(w, "incomplete upstream acknowledgement", http.StatusBadGateway)
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.committed++
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			http.Error(w, "cannot detach downstream connection", http.StatusInternalServerError)
			return
		}
		// No headers or body have been written to the downstream connection.
		if err := conn.Close(); err == nil {
			p.dropped++
		}
	}
	server := &http.Server{Handler: http.HandlerFunc(handle), ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	return p
}

func TestLostResponseProxyStopsOneTarget(t *testing.T) {
	target, sibling := strings.Repeat("a", 64), strings.Repeat("b", 64)
	engine := sim.StartEngine(t)
	engine.Seed(target, "running")
	engine.Seed(sibling, "running")
	socket := filepath.Join(filepath.Dir(engine.SocketPath()), "loss.sock")
	p := startLostResponseProxy(t, engine.SocketPath(), socket, target)
	p.setReadbackAvailable(false)
	adapter := adapters.NewDocker(socket)
	before, err := adapter.Inspect(t.Context(), target)
	if err != nil || before.ID != target || before.State != "running" {
		t.Fatalf("pre-stop inspection failed: %v", err)
	}
	if _, err := adapter.Inspect(t.Context(), sibling); err == nil {
		t.Fatal("sibling inspect was accepted")
	}
	if err := adapter.Change(t.Context(), sibling, "stop"); err == nil {
		t.Fatal("sibling stop was accepted")
	}
	if err := adapter.Change(t.Context(), target, "restart"); err == nil {
		t.Fatal("restart was accepted")
	}
	c, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(c, "POST /containers/"+target+"/stop?t=0 HTTP/1.1\r\nHost: docker\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	rejected, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	rejected.Body.Close()
	if rejected.StatusCode != http.StatusForbidden || engine.Calls("inspect") != 1 || engine.Calls("stop") != 0 || engine.Calls("restart") != 0 {
		t.Fatal("unexpected route crossed the fixture boundary")
	}
	if err := adapter.Change(t.Context(), target, "stop"); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF before downstream HTTP response, got %v", err)
	}
	if engine.State(target) != "exited" || engine.State(sibling) != "running" || engine.Calls("stop") != 1 {
		t.Fatal("upstream did not independently confirm the one authorized stop")
	}
	if _, err := adapter.Inspect(t.Context(), target); err == nil {
		t.Fatal("post-commit readback unexpectedly succeeded")
	} else if status, ok := errors.AsType[*adapters.EngineStatusError](err); !ok || status.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected readback HTTP 503, got %v", err)
	}
	if engine.Calls("inspect") != 1 {
		t.Fatal("unavailable readback reached upstream")
	}
	err = adapter.Change(t.Context(), target, "stop")
	if status, ok := errors.AsType[*adapters.EngineStatusError](err); !ok || status.StatusCode != http.StatusConflict {
		t.Fatalf("expected HTTP 409 for a repeated stop, got %v", err)
	}
	p.setReadbackAvailable(true)
	after, err := adapter.Inspect(t.Context(), target)
	if err != nil || after.ID != target || after.State != "exited" {
		t.Fatalf("could not restore inspect: %v", err)
	}
	if a, n, d := p.counts(); a != 2 || n != 1 || d != 1 || engine.Calls("stop") != 1 {
		t.Fatalf("incorrect upstream or proxy counts: %d/%d/%d", a, n, d)
	}
}

func TestLostResponseProxyRetainsUpstreamRefusal(t *testing.T) {
	engine := sim.StartEngine(t)
	socket := filepath.Join(filepath.Dir(engine.SocketPath()), "refusal.sock")
	target := strings.Repeat("c", 64)
	p := startLostResponseProxy(t, engine.SocketPath(), socket, target)
	adapter := adapters.NewDocker(socket)
	if err := adapter.Change(t.Context(), target, "stop"); !errors.Is(err, adapters.ErrContainerNotFound) {
		t.Fatalf("expected native 404, got %v", err)
	}
	if a, n, d := p.counts(); a != 1 || n != 0 || d != 0 || engine.Calls("stop") != 1 {
		t.Fatalf("fixture dropped an uncommitted operation: %d/%d/%d", a, n, d)
	}
}
