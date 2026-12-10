package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/lrvy/unraid-cli/internal/disk"
	"net"
	"net/http"
	"time"
)

type Container struct {
	ID      string `json:"id"`
	State   string `json:"state"`
	Version string `json:"version"`
	Started string `json:"started_at,omitempty"`
}
type DockerAPI interface {
	Inspect(context.Context, string) (Container, error)
	Change(context.Context, string, string) error
}
type Docker struct{ client *http.Client }

func NewDocker(socket string) *Docker {
	dial := net.Dialer{Timeout: 5 * time.Second}
	return &Docker{&http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial.DialContext(ctx, "unix", socket) }}, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
func (d *Docker) request(ctx context.Context, method, id, op string) (*http.Response, error) {
	req, e := http.NewRequestWithContext(ctx, method, "http://docker/containers/"+id+"/"+op, nil)
	if e != nil {
		return nil, e
	}
	resp, e := d.client.Do(req)
	if e == nil && (resp.StatusCode < 200 || resp.StatusCode >= 300) && !(method == "POST" && resp.StatusCode == 304) {
		resp.Body.Close()
		return nil, fmt.Errorf("engine returned %d", resp.StatusCode)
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
			Status, StartedAt, FinishedAt string
			Pid                           int
		}
		RestartCount int
		Config       json.RawMessage
	}
	if e = json.NewDecoder(r.Body).Decode(&v); e != nil {
		return Container{}, e
	}
	if v.ID != id || v.State.Status == "" {
		return Container{}, errors.New("engine identity/state mismatch")
	}
	b, _ := json.Marshal(v)
	return Container{id, v.State.Status, disk.Hash(b), v.State.StartedAt}, nil
}
func (d *Docker) Change(ctx context.Context, id, op string) error {
	switch op {
	case "start", "stop", "restart":
	default:
		return errors.New("unsupported engine operation")
	}
	r, e := d.request(ctx, "POST", id, op)
	if e == nil {
		r.Body.Close()
	}
	return e
}
