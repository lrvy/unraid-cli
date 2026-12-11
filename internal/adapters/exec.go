package adapters

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"time"
)

type ExecResult struct {
	ExitCode      *int   `json:"exit_code,omitempty"`
	Stdout        string `json:"stdout"`
	Stderr        string `json:"stderr"`
	Truncated     bool   `json:"truncated"`
	Timeout       bool   `json:"timeout"`
	TimeoutReason string `json:"timeout_reason,omitempty"`
}
type Execer interface {
	Run(context.Context, []string, time.Duration, [][]string) (ExecResult, error)
}
type HostExecer struct{ OutputCap int }
type capped struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if n > c.limit-c.buf.Len() {
		p = p[:c.limit-c.buf.Len()]
		c.truncated = true
	}
	c.buf.Write(p)
	return n, nil
}
func (h HostExecer) Run(parent context.Context, argv []string, timeout time.Duration, allow [][]string) (ExecResult, error) {
	approved := false
	for _, a := range allow {
		if slices.Equal(a, argv) {
			approved = true
			break
		}
	}
	if len(argv) == 0 || !approved || argv[0] == "" || argv[0][0] != '/' || timeout <= 0 || timeout > 300*time.Second {
		return ExecResult{}, errors.New("command not approved")
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A privileged agent never passes its root identity or groups to host commands.
	if os.Geteuid() == 0 {
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: 65534, Gid: 65534}
	}
	cmd.Dir = "/"
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	limit := h.OutputCap
	if limit <= 0 {
		limit = 65536
	}
	out, errout := &capped{limit: limit}, &capped{limit: limit}
	cmd.Stdout = out
	cmd.Stderr = errout
	e := cmd.Run()
	r := ExecResult{Stdout: out.buf.String(), Stderr: errout.buf.String(), Truncated: out.truncated || errout.truncated, Timeout: errors.Is(ctx.Err(), context.DeadlineExceeded)}
	if r.Timeout {
		r.TimeoutReason = "host command exceeded its execution deadline"
	}
	if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
		code := cmd.ProcessState.ExitCode()
		r.ExitCode = &code
	}
	var exit *exec.ExitError
	if errors.As(e, &exit) || r.Timeout {
		e = nil
	}
	return r, e
}
