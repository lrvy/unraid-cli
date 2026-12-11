package adapters

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func execUnixEngine(t *testing.T, h http.Handler) *Docker {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "engine-exec-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Listener: ln, Config: &http.Server{Handler: h}}
	server.Start()
	t.Cleanup(server.Close)
	return NewDocker(socket)
}

func execFrame(stream byte, payload string) []byte {
	h := [8]byte{stream}
	binary.BigEndian.PutUint32(h[4:], uint32(len(payload)))
	return append(h[:], payload...)
}

func TestContainerExecEngine(t *testing.T) {
	container := strings.Repeat("c", 64)
	instance := strings.Repeat("e", 64)
	argv := []string{"/usr/bin/printf", "one literal $argument"}
	for _, tc := range []struct {
		name                                                       string
		code                                                       int
		beforeMismatch, afterMismatch, stopped, timeout, oversized bool
	}{
		{name: "normal"}, {name: "nonzero", code: 23}, {name: "command returned 124", code: 124},
		{name: "large output", oversized: true}, {name: "deadline", timeout: true},
		{name: "different exec before launch", beforeMismatch: true}, {name: "different container after launch", afterMismatch: true},
		{name: "stopped container", stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var creates, starts atomic.Int32
			expected := append([]string{"/usr/bin/timeout", "-s", "KILL", "1"}, argv...)
			mux := http.NewServeMux()
			mux.HandleFunc("GET /containers/"+container+"/json", func(w http.ResponseWriter, r *http.Request) {
				status := "running"
				if tc.stopped {
					status = "exited"
				}
				json.NewEncoder(w).Encode(map[string]any{"Id": container, "State": map[string]string{"Status": status}})
			})
			mux.HandleFunc("POST /containers/"+container+"/exec", func(w http.ResponseWriter, r *http.Request) {
				creates.Add(1)
				var cmd struct {
					Cmd                                                      []string
					User                                                     string
					Tty, Privileged, AttachStdin, AttachStdout, AttachStderr bool
				}
				if json.NewDecoder(r.Body).Decode(&cmd) != nil || !slices.Equal(cmd.Cmd, expected) || cmd.User != "65534:65534" || cmd.Tty || cmd.Privileged || cmd.AttachStdin || !cmd.AttachStdout || !cmd.AttachStderr {
					t.Error("unexpected create request")
				}
				w.WriteHeader(201)
				json.NewEncoder(w).Encode(map[string]string{"Id": instance})
			})
			mux.HandleFunc("GET /exec/"+instance+"/json", func(w http.ResponseWriter, r *http.Request) {
				id, cid := instance, container
				var code *int
				if starts.Load() == 0 {
					if tc.beforeMismatch {
						id = strings.Repeat("a", 64)
					}
				} else {
					code = &tc.code
					if tc.afterMismatch {
						cid = strings.Repeat("b", 64)
					}
				}
				json.NewEncoder(w).Encode(map[string]any{"ID": id, "ContainerID": cid, "Running": false, "ExitCode": code,
					"ProcessConfig": map[string]any{"entrypoint": expected[0], "arguments": expected[1:], "user": "65534:65534", "privileged": false, "tty": false}})
			})
			mux.HandleFunc("POST /exec/"+instance+"/start", func(w http.ResponseWriter, r *http.Request) {
				if starts.Add(1) != 1 {
					t.Error("duplicate Engine start")
				}
				var body map[string]any
				if json.NewDecoder(r.Body).Decode(&body) != nil || body["Tty"] != false || body["Detach"] != false {
					t.Error("unexpected start request")
				}
				w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
				w.Write(execFrame(2, "error"))
				if tc.timeout {
					w.(http.Flusher).Flush()
					<-r.Context().Done()
					return
				}
				out := "output"
				if tc.oversized {
					out = strings.Repeat("X", 1<<17)
				}
				w.Write(execFrame(1, out))
			})
			d := execUnixEngine(t, mux)
			ctx := WithGrant(t.Context(), "docker.container.exec", []string{container})
			got, err := d.RunContainer(ctx, container, argv, time.Second, [][]string{argv})
			switch {
			case tc.beforeMismatch || tc.stopped:
				if !errors.Is(err, ErrNotApplied) || starts.Load() != 0 || tc.stopped && creates.Load() != 0 {
					t.Fatal("pre-launch rejection failed", err)
				}
			case tc.afterMismatch:
				if err == nil || errors.Is(err, ErrNotApplied) || got.ExitCode != nil || starts.Load() != 1 {
					t.Fatal("accepted evidence from another container")
				}
			case tc.timeout:
				if err != nil || !got.Timeout || got.TimeoutReason == "" || got.ExitCode != nil || got.Stderr != "error" || starts.Load() != 1 {
					t.Fatalf("expected timeout with captured partial output: %+v, err=%v", got, err)
				}
			default:
				if err != nil || got.ExitCode == nil || *got.ExitCode != tc.code || got.Timeout || got.Truncated != tc.oversized ||
					got.Stderr != "error" || starts.Load() != 1 || creates.Load() != 1 {
					t.Fatalf("wrong result, exit %v, truncated %v, err=%v", got.ExitCode, got.Truncated, err)
				}
				if !tc.oversized && got.Stdout != "output" || tc.oversized && len(got.Stdout)+len(got.Stderr) != 64<<10 {
					t.Error("output boundary mismatch")
				}
			}
		})
	}
}

func TestContainerExecRejectsBeforeEngine(t *testing.T) {
	id := strings.Repeat("a", 64)
	other := strings.Repeat("b", 64)
	command := []string{"/bin/echo", "one"}
	allowed := [][]string{command}
	engine := execUnixEngine(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("denied command reached Engine") }))
	for _, tc := range []struct {
		action, grant, target string
		cmd                   []string
		timeout               time.Duration
		allow                 [][]string
	}{
		{"system.exec.host", "host", id, command, time.Second, allowed},
		{"docker.container.exec", other, id, command, time.Second, allowed},
		{"docker.container.exec", id[:12], id[:12], command, time.Second, allowed},
		{"docker.container.exec", id, id, []string{"/bin/echo", "different"}, time.Second, allowed},
		{"docker.container.exec", id, id, command, time.Second, nil},
		{"docker.container.exec", id, id, command, 301 * time.Second, allowed},
		{"docker.container.exec", id, id, []string{"echo"}, time.Second, [][]string{{"echo"}}},
	} {
		ctx := WithGrant(context.Background(), tc.action, []string{tc.grant})
		if _, err := engine.RunContainer(ctx, tc.target, tc.cmd, tc.timeout, tc.allow); !errors.Is(err, ErrNotApplied) {
			t.Fatal("missing pre-launch denial")
		}
	}
}

func TestContainerExecMalformedFrame(t *testing.T) {
	wire := append(execFrame(2, "partial"), execFrame(1, "abc")[:10]...)
	out, err := readExecStreams(bytes.NewReader(wire))
	if err == nil || out.Stderr != "partial" || out.Stdout != "ab" || out.ExitCode != nil {
		t.Fatal("partial stream treated as complete")
	}
}
