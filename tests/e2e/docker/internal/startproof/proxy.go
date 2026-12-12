// Package startproof records failed Engine starts in the disposable Docker guest.
package startproof

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const EngineSocket = "/run/docker-e2e-engine.sock"
const CaptureSocket = "/run/docker-e2e-capture.sock"
const directory = "/run/docker-e2e-starts"

var startPath = regexp.MustCompile(`^(/v[0-9]+\.[0-9]+)?/containers/([a-f0-9]{64})/start$`)
var imageDigest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
var fixtureNonce = regexp.MustCompile(`^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)

type Record struct {
	ID, Image, Label string
	Status           int
	MissingFixture   bool
}

func Read(nonce string) (Record, error) {
	var r Record
	if !fixtureNonce.MatchString(nonce) {
		return r, fmt.Errorf("invalid Docker test nonce")
	}
	data, err := os.ReadFile(filepath.Join(directory, nonce))
	if err == nil {
		err = json.Unmarshal(data, &r)
	}
	return r, err
}

// Listen opens a separate Unix socket for the single test that observes start failures.
func Listen() (func(), error) {
	if err := os.Mkdir(directory, 0700); err != nil {
		return nil, err
	}
	listener, err := net.Listen("unix", CaptureSocket)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{DisableCompression: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", EngineSocket)
	}}
	proxy := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host = "http", "engine"
		},
		ModifyResponse: func(r *http.Response) error {
			if err := recordStart(r, transport, directory); err != nil {
				log.Printf("Docker start observation failed: %v", err)
			}
			return nil // An observation error must not change the Engine response.
		},
	}
	server := &http.Server{Handler: proxy}
	go server.Serve(listener)
	return func() {
		server.Close()
		transport.CloseIdleConnections()
	}, nil
}

func recordStart(resp *http.Response, backend http.RoundTripper, dir string) error {
	if resp.Request.Method != http.MethodPost || resp.StatusCode < 400 {
		return nil
	}
	m := startPath.FindStringSubmatch(resp.Request.URL.Path)
	if m == nil {
		return nil
	}

	// Peek at a bounded prefix. The proxy can still read the entire original
	// body, including errors that are too large or have an unexpected format.
	body := bufio.NewReaderSize(resp.Body, 16<<10)
	resp.Body = struct {
		io.Reader
		io.Closer
	}{body, resp.Body}
	prefix, _ := body.Peek(body.Size())
	var failure struct{ Message string }
	if json.NewDecoder(bytes.NewReader(prefix)).Decode(&failure) != nil ||
		!strings.Contains(failure.Message, "OCI runtime") || !strings.Contains(failure.Message, "/fixture") ||
		!strings.Contains(failure.Message, "no such file or directory") {
		return nil
	}

	// The Agent is still waiting for this start response. Inspect the candidate
	// through the real socket before the Agent can delete it during rollback.
	ctx, cancel := context.WithTimeout(resp.Request.Context(), 3*time.Second)
	defer cancel()
	id := m[2]
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://engine"+m[1]+"/containers/"+id+"/json", nil)
	if err != nil {
		return err
	}
	inspect, err := backend.RoundTrip(request)
	if err != nil {
		return err
	}
	defer inspect.Body.Close()
	if inspect.StatusCode != http.StatusOK {
		return fmt.Errorf("inspect returned HTTP %d", inspect.StatusCode)
	}
	var candidate struct {
		ID, Image string
		Config    struct{ Labels map[string]string }
	}
	if err := json.NewDecoder(io.LimitReader(inspect.Body, 8<<20)).Decode(&candidate); err != nil {
		return err
	}
	nonce := candidate.Config.Labels["com.unraid-cli.acceptance"]
	if candidate.ID != id || !imageDigest.MatchString(candidate.Image) || !fixtureNonce.MatchString(nonce) {
		return nil
	}
	record := Record{ID: id, Image: candidate.Image, Label: nonce, Status: resp.StatusCode, MissingFixture: true}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, nonce), data, 0600)
}
