package adapters

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const parityControl = "/usr/local/emhttp/webGui/scripts/parity_control"

// The WebGUI saves up to seven pipe-delimited fields. Older records can
// omit the tail and can store a speed with a unit instead of bytes/second.
type ParityRecord struct {
	Date     string `json:"date"`
	Duration string `json:"duration"`
	Speed    string `json:"speed"`
	Status   string `json:"status"`
	Errors   string `json:"errors"`
	Action   string `json:"action"`
	Size     string `json:"size"`
}

func (n NativeStorage) ParityHistory(ctx context.Context) (List[ParityRecord], error) {
	path := n.historyLog
	if path == "" {
		path = "/boot/config/parity-checks.log"
	}
	out := List[ParityRecord]{Items: []ParityRecord{}}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		// An installed host with no prior checks has no history file yet.
		parent, e := os.Stat(filepath.Dir(path))
		if e == nil && parent.IsDir() {
			return out, nil
		}
	}
	if err != nil {
		return out, err
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		if err := ctx.Err(); err != nil {
			return List[ParityRecord]{}, err
		}
		line := strings.TrimSpace(lines.Text())
		if line == "" {
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) < 4 || len(cols) > 7 || cols[0] == "" {
			return List[ParityRecord]{}, errors.New("invalid parity history row")
		}
		var fields [7]string
		copy(fields[:], cols)
		out.Items = append(out.Items, ParityRecord{fields[0], fields[1], fields[2], fields[3], fields[4], fields[5], fields[6]})
	}
	if err := lines.Err(); err != nil {
		return List[ParityRecord]{}, err
	}
	slices.Reverse(out.Items)
	return out, nil
}

type parityCheck struct {
	storageCheck
	config string
	pos    uint64
}

func (n NativeStorage) inspectParity(ctx context.Context, op string) (parityCheck, error) {
	var check parityCheck
	state, err := n.mdStatus(ctx)
	if err != nil {
		return check, err
	}
	active, err := strconv.ParseUint(state["mdResync"], 10, 64)
	if err != nil {
		return check, errTarget
	}
	check.pos, err = strconv.ParseUint(state["mdResyncPos"], 10, 64)
	kind := strings.Fields(state["mdResyncAction"])
	if err != nil || state["mdState"] != "STARTED" || len(kind) == 0 || kind[0] != "check" {
		// Reconstructions and disk clears share the md control channel.
		return check, errTarget
	}
	switch {
	case active > 0:
		check.state = "running"
	case check.pos > 0:
		check.state = "paused"
	default:
		check.state = "idle"
	}
	switch op {
	case "pause", "resume":
		// The native scheduler helper accepts only active check P* operations.
		if check.pos == 0 || !strings.HasPrefix(state["mdResyncAction"], "check P") {
			return check, errTarget
		}
		check.done = op == "pause" && check.state == "paused" || op == "resume" && check.state == "running"
	case "start":
		if check.state == "paused" || check.state == "running" && state["mdResyncCorr"] != "0" {
			return check, errTarget
		}
		check.done = check.state == "running"
	case "stop":
		check.done = check.state == "idle"
	default:
		return check, errTarget
	}
	config := selected(state, "mdState", "mdResyncAction", "mdResyncSize").Values
	for key, value := range state {
		if strings.HasPrefix(key, "diskId.") {
			config[key] = value
		}
	}
	check.config = storageDigest(config)
	// Counters advance while a plan waits. Bind the check generation and
	// phase, while allowing progress within the same running check.
	check.version = storageDigest([]string{check.config, state["sbSynced"], state["mdResyncCorr"], check.state})
	return check, nil
}

func (n NativeStorage) ChangeParity(ctx context.Context, op string) (Reference, error) {
	if err := authorize(ctx, "storage.parity."+op, "host"); err != nil {
		return Reference{}, err
	}
	before, err := n.inspectParity(ctx, op)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if before.done {
		return Reference{Ref: before.version}, nil
	}
	var cmd string
	var args []string
	switch op {
	case "start":
		cmd, args = mdcmd, []string{"check", "NOCORRECT"}
	case "stop":
		cmd, args = mdcmd, []string{"nocheck"}
	case "pause", "resume":
		cmd, args = parityControl, []string{op}
	}
	if _, err := n.tool.run(ctx, cmd, args...); err != nil {
		return Reference{}, err
	}
	return waitStorage(ctx, func(ctx context.Context) (Reference, bool) {
		after, err := n.inspectParity(ctx, op)
		ok := err == nil && after.done && after.config == before.config
		if op == "pause" || op == "resume" {
			ok = ok && after.pos >= before.pos
		}
		return Reference{Ref: after.version}, ok
	})
}
