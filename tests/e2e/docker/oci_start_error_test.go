//go:build linux && amd64 && integration

package docker_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/tests/e2e/docker/internal/startproof"
)

type ociStartFailure struct {
	id, detail string
	status     int
}

func watchFailedImageStart(t *testing.T, nonce, image string) func() ociStartFailure {
	t.Helper()
	cmdline, err := os.ReadFile("/proc/cmdline")
	mustLive(t, err)
	if slices.Contains(strings.Fields(string(cmdline)), "unraid_cli_docker_acceptance=1") {
		if _, err := startproof.Read(nonce); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected fresh Engine start observation: %v", err)
		}
		return func() ociStartFailure {
			t.Helper()
			r, err := startproof.Read(nonce)
			mustLive(t, err)
			if !containerID.MatchString(r.ID) || r.Image != image || r.Label != nonce ||
				r.Status < 400 || r.Status > 599 || !r.MissingFixture {
				t.Fatalf("unexpected native Engine start evidence: %+v", r)
			}
			return ociStartFailure{id: r.ID, status: r.Status}
		}
	}

	// The installed-private daemon owns its standard socket directly. Subscribe
	// before the update and observe State.Error while the candidate still exists.
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", dockerSocket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://engine"+path, nil)
		if err != nil {
			return nil, err
		}
		return client.Do(req)
	}
	filters, err := json.Marshal(map[string][]string{"type": {"container"}, "event": {"create"}, "label": {acceptanceLabel + "=" + nonce}})
	mustLive(t, err)
	// The daemon can flush the HTTP headers before it subscribes. Replay
	// from this instant to include a create event in that interval.
	query := url.Values{"filters": {string(filters)}, "since": {time.Now().UTC().Format(time.RFC3339Nano)}}
	events, err := get("/events?" + query.Encode())
	mustLive(t, err)
	if events.StatusCode != http.StatusOK {
		events.Body.Close()
		t.Fatalf("Engine events returned HTTP %d", events.StatusCode)
	}
	done := make(chan ociStartFailure, 1)
	go func() {
		defer events.Body.Close()
		result := ociStartFailure{}
		defer func() { done <- result }()
		var event struct {
			Action string
			Actor  struct{ ID string }
		}
		if err := json.NewDecoder(events.Body).Decode(&event); err != nil {
			result.detail = err.Error()
			return
		}
		result.id = event.Actor.ID
		if event.Action != "create" || !containerID.MatchString(result.id) {
			result.detail = "unexpected candidate create event"
			return
		}
		for {
			resp, err := get("/containers/" + result.id + "/json")
			if err != nil {
				result.detail = err.Error()
				return
			}
			var record struct {
				ID, Image string
				Config    struct{ Labels map[string]string }
				State     struct{ Error string }
			}
			err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&record)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || err != nil {
				result.detail = fmt.Sprintf("Engine inspect HTTP %d (decode %v)", resp.StatusCode, err)
				return
			}
			if record.ID != result.id || record.Config.Labels[acceptanceLabel] != nonce || record.Image != image {
				result.detail = "candidate did not match the fixture label and broken image digest"
				return
			}
			if record.State.Error != "" {
				result.detail = record.State.Error
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	return func() ociStartFailure {
		t.Helper()
		r := <-done
		if !strings.Contains(r.detail, "OCI runtime") || !strings.Contains(r.detail, "/fixture") ||
			!strings.Contains(r.detail, "no such file or directory") {
			t.Fatalf("candidate %s lacked the expected missing /fixture OCI error", r.id)
		}
		return r
	}
}
