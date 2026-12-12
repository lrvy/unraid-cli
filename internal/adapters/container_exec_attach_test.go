package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Non-TTY exec without Upgrade uses HTTP 200, multiplexed frames, then EOF.
// https://github.com/moby/moby/blob/docker-v29.8.2/daemon/server/router/container/exec.go#L98-L127
// https://github.com/moby/moby/blob/docker-v29.8.2/daemon/server/httputils/httputils.go#L19-L40
func TestContainerExecHijackedAttach(t *testing.T) {
	const stdout, stderr = "fixture stdout\n", "fixture stderr\n"
	container, instance := strings.Repeat("c", 64), strings.Repeat("e", 64)
	argv := []string{"/bin/echo", "fixture"}
	const timeout = 20 * time.Second
	command := append([]string{"/usr/bin/timeout", "-s", "KILL", "20"}, argv...)

	for _, scenario := range []string{"complete", "partial payload", "partial header", "different exec", "cancel at start", "cancel at first exit inspection"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var creates, starts, polls atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("GET /containers/"+container+"/json", func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"Id": container, "State": map[string]string{"Status": "running"}})
			})
			mux.HandleFunc("POST /containers/"+container+"/exec", func(w http.ResponseWriter, r *http.Request) {
				creates.Add(1)
				w.WriteHeader(http.StatusCreated)
				json.NewEncoder(w).Encode(map[string]string{"Id": instance})
			})
			mux.HandleFunc("GET /exec/"+instance+"/json", func(w http.ResponseWriter, r *http.Request) {
				id := instance
				running := false
				var code any
				if starts.Load() > 0 {
					n := polls.Add(1)
					if scenario == "cancel at first exit inspection" && n == 1 {
						cancel()
						<-r.Context().Done()
						return
					}
					if (scenario == "complete" || scenario == "different exec") && n == 1 {
						running = true
					} else {
						code = 7
						if scenario == "different exec" {
							id = strings.Repeat("a", 64)
						}
					}
				}
				json.NewEncoder(w).Encode(map[string]any{
					"ID": id, "ContainerID": container, "Running": running, "ExitCode": code,
					"ProcessConfig": map[string]any{"entrypoint": command[0], "arguments": command[1:], "user": execContainerUser, "privileged": false, "tty": false},
				})
			})
			mux.HandleFunc("POST /exec/"+instance+"/start", func(w http.ResponseWriter, r *http.Request) {
				starts.Add(1)
				var body struct{ Detach, Tty *bool }
				if r.Proto != "HTTP/1.1" || len(r.Header.Values("Upgrade")) != 0 || json.NewDecoder(r.Body).Decode(&body) != nil ||
					body.Detach == nil || *body.Detach || body.Tty == nil || *body.Tty {
					t.Error("unexpected exec attach request")
					http.Error(w, "invalid attach", http.StatusBadRequest)
					return
				}
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				if scenario == "cancel at start" {
					cancel()
					return
				}
				// Deliberately omit Content-Length, Transfer-Encoding and Upgrade.
				if _, err = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/vnd.docker.raw-stream\r\n\r\n"); err != nil {
					t.Error(err)
					return
				}
				out := execFrame(1, stdout)
				switch scenario {
				case "partial payload":
					out = out[:len(out)-3]
				case "partial header":
					out = out[:4]
				}
				if _, err = conn.Write(append(execFrame(2, stderr), out...)); err != nil {
					t.Error(err)
					return
				}
				if err = conn.(*net.UnixConn).CloseWrite(); err != nil {
					t.Error(err)
				}
			})

			d := execUnixEngine(t, mux)
			got, err := d.RunContainer(WithGrant(ctx, "docker.container.exec", []string{container}), container, argv, timeout, [][]string{argv})
			if creates.Load() != 1 || starts.Load() != 1 {
				t.Fatalf("create=%d start=%d", creates.Load(), starts.Load())
			}
			if scenario == "complete" {
				if err != nil || got.ExitCode == nil || *got.ExitCode != 7 || got.Stdout != stdout || got.Stderr != stderr || got.Truncated || got.Timeout || polls.Load() < 2 {
					t.Fatalf("completed attach: result=%+v polls=%d err=%v", got, polls.Load(), err)
				}
				return
			}
			if err == nil || errors.Is(err, ErrNotApplied) || got.ExitCode != nil || got.Timeout {
				t.Fatalf("unexpected evidence after dispatch: result=%+v err=%v", got, err)
			}
			switch scenario {
			case "partial payload", "partial header":
				want := stdout[:len(stdout)-3]
				if scenario == "partial header" {
					want = ""
				}
				if got.Stdout != want || got.Stderr != stderr {
					t.Fatalf("unexpected partial output: %+v", got)
				}
				// The real process exit can be known while output remains incomplete.
				state, probeErr := d.execState(t.Context(), container, instance, command)
				if probeErr != nil || state.Running == nil || *state.Running || state.ExitCode == nil || *state.ExitCode != 7 {
					t.Fatalf("unexpected independent terminal inspection: %+v, %v", state, probeErr)
				}
			case "different exec":
				if polls.Load() < 2 || got.Stdout != stdout || got.Stderr != stderr {
					t.Fatalf("unexpected readback for mismatched exec: %+v, polls=%d", got, polls.Load())
				}
			case "cancel at start", "cancel at first exit inspection":
				// Transport cancellation and stream EOF can race after dispatch;
				// both leave the outcome unknown with no exit evidence.
				if !errors.Is(ctx.Err(), context.Canceled) {
					t.Fatalf("expected caller cancellation: context=%v err=%v", ctx.Err(), err)
				}
			}
		})
	}
}
