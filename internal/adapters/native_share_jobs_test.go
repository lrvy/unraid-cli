package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type syntheticShareJobProcess struct {
	stop    func() error
	stopped bool
}

func (p *syntheticShareJobProcess) terminate() error      { p.stopped = true; return p.stop() }
func (p *syntheticShareJobProcess) exited() (bool, error) { return p.stopped, nil }
func (p *syntheticShareJobProcess) close()                {}

func TestNativeShareJobCancel(t *testing.T) {
	for _, scenario := range []string{"success", "unrelated_stream", "replaced_after_open", "share_only", "residual_writer", "next_stage"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			proc := filepath.Join(dir, "proc")
			work := filepath.Join(dir, "manager")
			fd := filepath.Join(proc, "123", "fd")
			if err := os.MkdirAll(fd, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(work, 0700); err != nil {
				t.Fatal(err)
			}
			set := func(path, data string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(filepath.Join(proc, "123", "fdinfo"), 0700); err != nil {
				t.Fatal(err)
			}
			set(filepath.Join(proc, "123", "fdinfo", "1"), "flags:\t0100001\n")
			set(filepath.Join(work, "file.manager.active"), `{"action":15,"source":"/mnt/user/example","target":"*.dat"}`)
			set(filepath.Join(work, "file.manager.pid"), "123\n")
			file := filepath.Join(work, "file.manager.status")
			set(file, "")
			if scenario == "unrelated_stream" {
				file = filepath.Join(work, "another.status")
				set(file, "")
			}
			if err := os.Symlink(file, filepath.Join(fd, "1")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/usr/bin/find", filepath.Join(proc, "123", "exe")); err != nil {
				t.Fatal(err)
			}
			set(filepath.Join(proc, "123", "stat"), "123 (name ) with parens) S "+strings.Repeat("1 ", 18)+"456 0\n")
			state := shareJobState{work, proc}
			job, err := state.observe()
			if err != nil || job.pid != 123 || job.op != "search" {
				t.Fatalf("bad observation: %#v %v", job, err)
			}
			sub := []string{"host"}
			if scenario == "share_only" {
				sub = []string{"share:example"}
			}
			process := &syntheticShareJobProcess{stop: func() error {
				if scenario == "next_stage" {
					set(filepath.Join(proc, "123", "stat"), "123 (find) S "+strings.Repeat("1 ", 18)+"789 0\n")
					return nil
				}
				if scenario != "residual_writer" {
					if err := os.Remove(filepath.Join(fd, "1")); err != nil {
						return err
					}
				}
				return os.Remove(filepath.Join(work, "file.manager.active"))
			}}
			open := func(pid int) (shareJobProcess, error) {
				if pid != 123 {
					t.Fatal("wrong PID")
				}
				if scenario == "replaced_after_open" {
					set(filepath.Join(proc, "123", "stat"), "123 (find) S "+strings.Repeat("1 ", 18)+"789 0\n")
				}
				return process, nil
			}
			ctx := context.Background()
			if scenario == "residual_writer" || scenario == "next_stage" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 200*time.Millisecond)
				defer cancel()
			}
			ev, err := state.cancel(WithGrant(ctx, cancelShareJob, sub), job.key, open)
			if scenario == "success" {
				if err != nil || !process.stopped || ev.Ref != job.key || ev.Values["state"] != "stopped" {
					t.Fatalf("missing stopped evidence: %#v %v", ev, err)
				}
			} else if scenario == "residual_writer" || scenario == "next_stage" {
				if !errors.Is(err, context.DeadlineExceeded) || !process.stopped || ev.Ref != "" {
					t.Fatalf("premature job completion: %#v %v", ev, err)
				}
			} else if !errors.Is(err, ErrNotApplied) || process.stopped {
				t.Fatal("unstable or unauthorized worker signaled")
			}
		})
	}
}
