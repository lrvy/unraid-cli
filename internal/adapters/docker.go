package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/lrvy/unraid-cli/internal/disk"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Container struct {
	ID               string `json:"id"`
	State            string `json:"state"`
	Version          string `json:"version"`
	Started          string `json:"started_at,omitempty"`
	NetworkProvider  string `json:"-"` // Full ID of a namespace provider bound by a rebuild plan.
	BlockedStart     bool   `json:"-"`
	StartErrorDigest string `json:"-"`
}

var ErrContainerNotFound = errors.New("engine returned 404")

// EngineStatusError records a received HTTP status. Transport errors keep
// their original type because the daemon's decision can be unknown.
type EngineStatusError struct{ StatusCode int }

func (e *EngineStatusError) Error() string { return fmt.Sprintf("engine returned %d", e.StatusCode) }

type DockerAPI interface {
	Containers(context.Context) (List[DockerContainer], error)
	Inspect(context.Context, string) (Container, error)
	Logs(context.Context, string, int) (ContainerLogs, error)
	Stats(context.Context, string) (ContainerStats, error)
	Size(context.Context, string) (ContainerSize, error)
	Change(context.Context, string, string) error
}

// Container-scoped calls always address one immutable, full Engine ID.
var fullContainerID = regexp.MustCompile("^[0-9a-f]{64}$")

type Docker struct {
	client *http.Client
	root   string
	run    nativeTool
}

func NewDocker(socket string) *Docker {
	dial := net.Dialer{Timeout: 5 * time.Second}
	// A test or alternate Engine socket lives in its own filesystem fixture.
	// Never mix a private socket's state with the host's DockerMan config.
	root := filepath.Dir(socket)
	if socket == "/var/run/docker.sock" {
		root = "/"
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial.DialContext(ctx, "unix", socket) }}
	client := &http.Client{
		Transport:     transport,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Docker{root: root, client: client}
}
func (d *Docker) request(ctx context.Context, method, id, op string) (*http.Response, error) {
	if !fullContainerID.MatchString(id) {
		return nil, errors.New("invalid full container ID")
	}
	path := "http://docker/containers/" + id
	if !strings.HasPrefix(op, "?") {
		path += "/"
	}
	req, e := http.NewRequestWithContext(ctx, method, path+op, nil)
	if e != nil {
		return nil, e
	}
	resp, e := d.client.Do(req)
	if e == nil && (resp.StatusCode < 200 || resp.StatusCode >= 300) && !(method == "POST" && resp.StatusCode == 304) {
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, ErrContainerNotFound
		}
		return nil, &EngineStatusError{StatusCode: resp.StatusCode}
	}
	return resp, e
}
func (d *Docker) Inspect(ctx context.Context, id string) (Container, error) {
	r, e := d.request(ctx, "GET", id, "json")
	if e != nil {
		return Container{}, e
	}
	defer r.Body.Close()
	var v struct {
		ID    string
		State struct {
			Status, StartedAt, FinishedAt, Error string
			Pid                                  *int
			Running                              *bool
		}
		RestartCount      int
		Name, Image, Path string
		Args              []string
		HostConfig        struct{ NetworkMode string }
		Config            json.RawMessage
	}
	if e = json.NewDecoder(r.Body).Decode(&v); e != nil {
		return Container{}, e
	}
	if v.ID != id || v.State.Status == "" {
		return Container{}, errors.New("engine identity/state mismatch")
	}
	b, _ := json.Marshal(v)
	var errorDigest string
	if v.State.Error != "" && v.State.Running != nil && !*v.State.Running && v.State.Pid != nil && *v.State.Pid == 0 && (v.State.Status == "exited" || v.State.Status == "created") {
		errorDigest = disk.Hash([]byte(v.State.Error))
	}
	return Container{ID: id, State: v.State.Status, Version: disk.Hash(b), Started: v.State.StartedAt, StartErrorDigest: errorDigest, BlockedStart: v.HostConfig.NetworkMode == "host" && v.Path == "/opt/unraid/tailscale" && len(v.Args) == 0}, nil
}
func (d *Docker) Change(ctx context.Context, id, op string) error {
	method := http.MethodPost
	switch op {
	case "remove":
		method, op = http.MethodDelete, "?force=false&v=false"
	case "start":
		current, e := d.Inspect(ctx, id)
		if e != nil {
			return errors.Join(ErrNotApplied, e)
		}
		if current.BlockedStart {
			return ErrNotApplied
		}
	case "stop", "restart", "pause", "unpause":
	default:
		return errors.New("unsupported engine operation")
	}
	r, e := d.request(ctx, method, id, op)
	if e == nil {
		r.Body.Close()
	}
	return e
}
