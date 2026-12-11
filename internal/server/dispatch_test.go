package server

import (
	"context"
	"errors"
	"github.com/lrvy/unraid-cli/internal/adapters"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestA3PlanBindings(t *testing.T) {
	f := setup(t)
	in := M{"target": first}
	p := f.plan("stop", in)
	now := time.Now()
	f.s.Now = func() time.Time { return now.Add(time.Hour) }
	check(t, f.call("stop", p, "k", in), 410)
	if f.docker.Inspections != 1 {
		t.Fatal("expired plan reached backend")
	}
	f.s.Now = time.Now
	f.save()
	check(t, f.call("stop", p, "k", in), 409)
	if f.docker.Inspections != 1 {
		t.Fatal("policy conflict reached backend")
	}
	p = f.plan("stop", in)
	c := f.docker.States[first]
	c.Version = "changed"
	f.docker.States[first] = c
	check(t, f.call("stop", p, "k", in), 409)
	if len(f.docker.Calls) != 0 {
		t.Fatal("stale plans mutated state")
	}
}
func TestA3ConcurrentRetry(t *testing.T) {
	f := setup(t)
	in := M{"target": first}
	p := f.plan("stop", in)
	start := make(chan struct{})
	done := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { <-start; done <- f.call("stop", p, "same-key", in) }()
	}
	close(start)
	a, b := check(t, <-done, 200), check(t, <-done, 200)
	if !reflect.DeepEqual(a, b) || a["status"] != "succeeded" || len(f.docker.Calls) != 1 || f.docker.States[second].State != "running" {
		t.Fatal("idempotency violated")
	}
	check(t, f.call("stop", p, "same-key", M{"target": second}), 409)
	if len(f.docker.Calls) != 1 {
		t.Fatal("conflicting retry dispatched")
	}
}
func TestA4DisconnectRestartAndPartial(t *testing.T) {
	f := setup(t)
	in := M{"target": first}
	f.docker.Errors[first] = errors.New("connection dropped")
	r := check(t, f.call("stop", f.plan("stop", in), "lost", in), 200)
	if r["status"] != "unknown" {
		t.Fatal("ambiguous outcome claimed")
	}
	f.restart()
	for _, path := range []string{"/runs/" + r["id"].(string), "/runs/by-request/lost"} {
		if got := check(t, f.req("GET", path, f.admin, "", nil), 200); !reflect.DeepEqual(got, r) {
			t.Fatal("lost run on restart")
		}
	}
	check(t, f.call("stop", "", "lost", in), 200)
	if len(f.docker.Calls) != 1 {
		t.Fatal("replayed on restart")
	}
	in = M{"targets": []string{second, first}}
	r = check(t, f.call("stop", f.plan("stop", in), "batch", in), 200)
	results := r["results"].([]any)
	if r["status"] != "partial" || len(results) != 2 || results[0].(M)["status"] != "succeeded" || results[1].(M)["status"] != "unknown" {
		t.Fatal("missing per-target outcomes")
	}
	in = M{"target": second}
	for _, op := range []string{"start", "restart"} {
		r = check(t, f.call(op, f.plan(op, in), op, in), 200)
		if r["status"] != "succeeded" {
			t.Fatal("missing lifecycle evidence")
		}
	}
}
func TestA5ExecAuthorization(t *testing.T) {
	f := setup(t)
	argv := []string{"/usr/bin/printf", "ok"}
	in := M{"input": M{"argv": argv, "timeout": 2}}
	path := "/workflows/system.exec/actions/host"
	check(t, f.req("POST", path, f.admin, "k", in), 403)
	if len(f.exec.Calls) != 0 {
		t.Fatal("denied argv executed")
	}
	f.state.Allowlist = [][]string{argv}
	f.save()
	zero, one := 0, 1
	for _, tc := range []struct {
		key, status string
		x           adapters.ExecResult
	}{{"normal", "succeeded", adapters.ExecResult{ExitCode: &zero, Stdout: "ok"}}, {"nonzero", "failed", adapters.ExecResult{ExitCode: &one, Stderr: "test error"}}, {"timeout", "failed", adapters.ExecResult{Timeout: true}}, {"cap", "succeeded", adapters.ExecResult{ExitCode: &zero, Truncated: true}}} {
		f.exec.Result = tc.x
		r := check(t, f.req("POST", path, f.admin, tc.key, in), 200)
		e := r["results"].([]any)[0].(M)["evidence"].(M)
		if r["status"] != tc.status || e["timeout"] != tc.x.Timeout || e["truncated"] != tc.x.Truncated || e["stdout"] != tc.x.Stdout || e["stderr"] != tc.x.Stderr {
			t.Fatal("exec result mismatch")
		}
		if tc.x.ExitCode == nil && e["exit_code"] != nil || tc.x.ExitCode != nil && e["exit_code"] != float64(*tc.x.ExitCode) {
			t.Fatal("wrong exit code")
		}
	}
	if len(f.exec.Calls) != 4 {
		t.Fatal("unexpected exec count")
	}
}

type waitingInspect struct {
	adapters.DockerAPI
	entered, resume chan struct{}
}

func (b waitingInspect) Inspect(ctx context.Context, id string) (adapters.Container, error) {
	close(b.entered)
	select {
	case <-b.resume:
		return b.DockerAPI.Inspect(ctx, id)
	case <-ctx.Done():
		return adapters.Container{}, ctx.Err()
	}
}

func TestA3RevocationDuringExecutionPreflight(t *testing.T) {
	f := setup(t)
	in := M{"target": first}
	plan := f.plan("stop", in)
	gate := waitingInspect{f.docker, make(chan struct{}), make(chan struct{})}
	f.s.Docker = gate
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.call("stop", plan, "revoked-while-inspecting", in) }()
	<-gate.entered
	now := time.Now()
	f.state.Tokens[0].Revoked = &now
	f.save()
	close(gate.resume)
	check(t, <-done, 401)
	if len(f.docker.Calls) != 0 {
		t.Fatal("revoked subject dispatched after preflight")
	}
}
