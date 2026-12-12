package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// WebGUI 7.4.1 ArrayOperation.page submits startState alongside cmdStart/cmdStop.
// The HTTP gateway serializes plans and writes. emhttp can still change outside
// that lock, so re-read native preconditions immediately before each dispatch.
func (n NativeStorage) HostStorageVersion(ctx context.Context, action string) (string, error) {
	switch action {
	case "storage.array.start", "storage.array.stop":
		check, err := n.inspectArray(action == "storage.array.start")
		return check.version, err
	case "storage.parity.start", "storage.parity.stop", "storage.parity.pause", "storage.parity.resume":
		check, err := n.inspectParity(ctx, strings.TrimPrefix(action, "storage.parity."))
		return check.version, err
	default:
		return "", errTarget
	}
}

type storageCheck struct {
	version string
	state   string
	done    bool
}

func storageDigest(v any) string {
	// The native selections contain only strings, booleans and maps of those.
	b, _ := json.Marshal(v)
	return hash(string(b))
}

func (n NativeStorage) inspectArray(start bool) (storageCheck, error) {
	var check storageCheck
	state, err := n.arrayStatus()
	if err != nil {
		return check, err
	}
	check.state = state["mdState"]
	started := check.state == "STARTED" && state["fsState"] == "Started"
	// cmdInit leaves NEW_ARRAY behind; that is a stopped array with a planned
	// reconstruction, not a running one.
	stopped := (check.state == "STOPPED" || check.state == "NEW_ARRAY") && state["fsState"] == "Stopped"
	if !started && !stopped {
		return check, errTarget
	}
	check.done = start == started
	if start && started && state["startMode"] != "Normal" {
		return check, errTarget
	}
	records, err := n.diskRecords()
	if err != nil {
		return check, err
	}
	slots := map[string]Fields{}
	for name, row := range records {
		switch row["type"] {
		case "Data", "Parity", "Cache":
			slots[name] = selected(row, "type", "id", "idSb", "device", "status", "fsType", "luksState")
			if start && !check.done && !slotReady(state, row) {
				return check, errTarget
			}
		}
	}
	if len(slots) == 0 {
		return check, errTarget
	}
	if !check.done {
		if start {
			// "recon P" with an idle resync counter is the plan for the coming
			// parity build, not an active reconstruction.
			planned := state["mdResync"] == "0" && state["mdResyncPos"] == "0"
			if state["configValid"] != "yes" || state["sbClean"] != "yes" ||
				state["mdNumMissing"] != "0" ||
				!planned && (strings.HasPrefix(state["mdResyncAction"], "recon") || strings.HasPrefix(state["mdResyncAction"], "clear")) {
				return check, errTarget
			}
		} else {
			if state["mdResync"] != "0" || state["mdResyncPos"] != "0" || state["shareMoverActive"] != "no" {
				return check, errTarget
			}
			active, err := n.moverRunning()
			if err != nil {
				return check, err
			}
			if active {
				return check, errors.New("mover active")
			}
		}
	}
	check.version = storageDigest([]any{selected(state, "mdState", "fsState", "startMode", "configValid", "sbEvents", "sbClean", "mdNumMissing", "mdNumInvalid", "mdNumDisabled", "mdResyncAction"), slots})
	return check, nil
}

// Upstream sbin/mover checks /proc/<pid>/cmdline because a PID file can
// survive a crash and its PID can be reused by an unrelated process.
func (n NativeStorage) moverRunning() (bool, error) {
	path := n.moverPID
	if path == "" {
		path = "/var/run/mover.pid"
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() > 32 {
		return false, errTarget
	}
	raw, err := file(path)
	if err != nil {
		return false, err
	}
	pid, err := strconv.ParseUint(raw, 10, 31)
	if err != nil || pid == 0 {
		return false, errTarget
	}
	proc := n.procRoot
	if proc == "" {
		proc = "/proc"
	}
	cmdline, err := os.ReadFile(filepath.Join(proc, strconv.FormatUint(pid, 10), "cmdline"))
	if errors.Is(err, os.ErrNotExist) {
		// Only interpret a missing PID as stale when procfs itself is present.
		st, probeErr := os.Stat(filepath.Join(proc, "self", "cmdline"))
		if probeErr != nil {
			return false, probeErr
		}
		if !st.Mode().IsRegular() {
			return false, errTarget
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for arg := range strings.SplitSeq(string(cmdline), "\x00") {
		if filepath.Base(arg) == "mover" {
			return true, nil
		}
	}
	return false, nil
}

func slotReady(state, row map[string]string) bool {
	// DISK_NP is an unused slot. Missing, disabled and replacement slots
	// appear separately in disks.ini and can require user confirmation.
	// An empty slot that emhttp marks disabled still carries no disk, so it
	// starts exactly like an unused slot.
	if (row["status"] == "DISK_NP" || row["status"] == "DISK_NP_DSBL") && row["id"] == "" && row["idSb"] == "" {
		return true
	}
	// DISK_NEW marks a never-used disk in a fresh configuration; emhttp clears
	// it during the first parity build, so it never blocks the start.
	if row["status"] != "DISK_OK" && row["status"] != "DISK_NEW" || row["id"] == "" || row["device"] == "" {
		return false
	}
	fs := row["fsType"]
	if row["type"] != "Parity" && (strings.HasPrefix(fs, "luks:") || fs == "auto" && strings.HasPrefix(state["defaultFsType"], "luks:")) {
		return row["luksState"] == "1"
	}
	return row["luksState"] != "2" && row["luksState"] != "3"
}

func (n NativeStorage) ChangeArray(ctx context.Context, start bool) (Reference, error) {
	if err := authorize(ctx, verb("storage.array", start), "host"); err != nil {
		return Reference{}, err
	}
	before, err := n.inspectArray(start)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if before.done {
		return Reference{Ref: before.state}, nil
	}
	arg, wantMD, wantFS := "cmdStop=Stop", "STOPPED", "Stopped"
	if start {
		arg, wantMD, wantFS = "cmdStart=Start", "STARTED", "Started"
	}
	if _, err := n.tool.run(ctx, emcmd, arg+"&startState="+before.state); err != nil {
		return Reference{}, err
	}
	return waitStorage(ctx, func(ctx context.Context) (Reference, bool) {
		state, err := n.arrayStatus()
		ok := err == nil && state["mdState"] == wantMD && state["fsState"] == wantFS && (!start || state["startMode"] == "Normal")
		return Reference{Ref: wantMD}, ok
	})
}

func waitStorage(ctx context.Context, read func(context.Context) (Reference, bool)) (Reference, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if ref, ok := read(ctx); ok {
			return ref, nil
		}
		select {
		case <-ctx.Done():
			return Reference{}, ctx.Err()
		case <-ticker.C:
		}
	}
}
