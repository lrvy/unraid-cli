package adapters

import (
	"context"
	"os/exec"
	"testing"
	"time"
)

func TestHostExecer(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	h := HostExecer{OutputCap: 3}
	for _, tc := range []struct {
		name               string
		argv               []string
		timeout            time.Duration
		code               int
		stdout             string
		truncated, expired bool
	}{{"normal", []string{"/usr/bin/printf", "ok"}, time.Second, 0, "ok", false, false}, {"nonzero", []string{"/usr/bin/false"}, time.Second, 1, "", false, false}, {"cap", []string{"/usr/bin/printf", "abcdef"}, time.Second, 0, "abc", true, false}, {"timeout", []string{sleep, "5"}, 50 * time.Millisecond, -1, "", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			r, e := h.Run(context.Background(), tc.argv, tc.timeout, [][]string{tc.argv})
			if e != nil || r.Timeout != tc.expired || r.Truncated != tc.truncated || r.Stdout != tc.stdout {
				t.Fatalf("unexpected exec result: %+v, %v", r, e)
			}
			if tc.code < 0 && r.ExitCode != nil || tc.code >= 0 && (r.ExitCode == nil || *r.ExitCode != tc.code) {
				t.Fatal("unexpected exit code")
			}
		})
	}
	if _, e := h.Run(context.Background(), []string{"/usr/bin/printf", "different"}, time.Second, [][]string{{"/usr/bin/printf", "ok"}}); e == nil {
		t.Fatal("allowed unapproved args")
	}
}
