package adapters

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ContainerExecer starts a single non-interactive command in one full Engine ID.
type ContainerExecer interface {
	RunContainer(context.Context, string, []string, time.Duration, [][]string) (ExecResult, error)
}

const execContainerUser = "65534:65534"

type containerExecState struct {
	ID, ContainerID string
	Running         *bool
	ExitCode        *int
	ProcessConfig   struct {
		Entrypoint, User string
		Arguments        []string
		Privileged, Tty  *bool
	}
}

func (d *Docker) execState(ctx context.Context, container, execID string, command []string) (containerExecState, error) {
	var state containerExecState
	r, err := d.engine(ctx, http.MethodGet, "/exec/"+execID+"/json", nil)
	if err != nil {
		return state, err
	}
	defer r.Body.Close()
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&state); err != nil {
		return state, err
	}
	p := state.ProcessConfig
	if state.ID != execID || state.ContainerID != container || state.Running == nil ||
		p.Privileged == nil || *p.Privileged || p.Tty == nil || *p.Tty || p.User != execContainerUser || p.Entrypoint != command[0] || !slices.Equal(p.Arguments, command[1:]) {
		return state, errors.New("Engine exec identity or process configuration mismatch")
	}
	return state, nil
}

func (d *Docker) RunContainer(ctx context.Context, id string, argv []string, timeout time.Duration, allow [][]string) (ExecResult, error) {
	var result ExecResult
	if authorize(ctx, "docker.container.exec", id) != nil || !fullContainerID.MatchString(id) ||
		len(argv) == 0 || len(argv) > 128 || !path.IsAbs(argv[0]) || timeout < time.Second || timeout > 300*time.Second || timeout%time.Second != 0 ||
		slices.ContainsFunc(argv, func(arg string) bool { return strings.ContainsRune(arg, 0) }) ||
		!slices.ContainsFunc(allow, func(rule []string) bool { return slices.Equal(rule, argv) }) {
		return result, ErrNotApplied
	}
	c, err := d.Inspect(ctx, id)
	if err != nil || c.State != "running" {
		return result, ErrNotApplied
	}

	// Disconnecting the HTTP stream does not kill a Docker exec. The supervisor
	// enforces the limit in the container even when the agent or connection dies.
	// If the image lacks /usr/bin/timeout, the approved command cannot start.
	command := append([]string{"/usr/bin/timeout", "-s", "KILL", strconv.FormatInt(int64(timeout/time.Second), 10)}, argv...)
	b, err := json.Marshal(struct {
		Cmd                        []string
		User                       string
		AttachStdout, AttachStderr bool
	}{command, execContainerUser, true, true})
	if err != nil {
		return result, ErrNotApplied
	}
	r, err := d.engine(ctx, http.MethodPost, "/containers/"+id+"/exec", bytes.NewReader(b))
	if err != nil {
		return result, ErrNotApplied
	}
	var created struct{ ID string }
	err = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&created)
	r.Body.Close()
	if err != nil || !fullContainerID.MatchString(created.ID) {
		return result, ErrNotApplied
	}
	state, err := d.execState(ctx, id, created.ID, command)
	if err != nil || *state.Running || state.ExitCode != nil {
		return result, ErrNotApplied
	}

	// The ordinary Engine client's 30-second HTTP limit is for management
	// requests. A streaming exec uses the approved per-command time limit.
	stream := &Docker{client: &http.Client{Transport: d.client.Transport, CheckRedirect: d.client.CheckRedirect}}
	work, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	r, err = stream.engine(work, http.MethodPost, "/exec/"+created.ID+"/start", strings.NewReader(`{"Detach":false,"Tty":false}`))
	if errors.Is(err, errEngineAbsent) {
		return result, ErrNotApplied
	}
	if err != nil {
		if errors.Is(work.Err(), context.DeadlineExceeded) {
			result.Timeout = true
			result.TimeoutReason = "deadline waiting for Engine to accept exec start"
		}
		return result, err
	}
	result, err = readExecStreams(r.Body)
	r.Body.Close()
	if errors.Is(work.Err(), context.DeadlineExceeded) {
		result.Timeout = true
		result.TimeoutReason = "deadline waiting for container exec output"
		return result, nil
	}
	if err != nil {
		return result, err
	}
	// Closing the stream alone is not process exit evidence.
	for {
		state, err = d.execState(work, id, created.ID, command)
		if errors.Is(work.Err(), context.DeadlineExceeded) {
			result.Timeout = true
			result.TimeoutReason = "deadline waiting for container exec exit"
			return result, nil
		}
		if err != nil {
			return result, err
		}
		if !*state.Running && state.ExitCode != nil {
			result.ExitCode = state.ExitCode
			return result, nil
		}
		select {
		case <-work.Done():
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// Drain complete multiplexed stdout/stderr frames after reaching the limit so
// large output does not prematurely disconnect a still-running exec.
func readExecStreams(r io.Reader) (ExecResult, error) {
	const limit = 64 << 10
	out, stderr := &capped{limit: limit}, &capped{limit: limit}
	var header [8]byte
	var err error
	for {
		_, err = io.ReadFull(r, header[:])
		if errors.Is(err, io.EOF) {
			err = nil
			break
		}
		if err != nil {
			break
		}
		if header[0] != 1 && header[0] != 2 || header[1] != 0 || header[2] != 0 || header[3] != 0 {
			err = errors.New("invalid Engine exec stream header")
			break
		}
		dst, other := out, stderr
		if header[0] == 2 {
			dst, other = stderr, out
		}
		dst.limit = limit - other.buf.Len()
		if _, err = io.CopyN(dst, r, int64(binary.BigEndian.Uint32(header[4:]))); err != nil {
			break
		}
	}
	return ExecResult{Stdout: out.buf.String(), Stderr: stderr.buf.String(), Truncated: out.truncated || stderr.truncated}, err
}
