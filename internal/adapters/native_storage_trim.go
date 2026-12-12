package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const trimAction = "storage.trim.run"
const fsTrimProgram = "/sbin/fstrim"

type trimTask struct {
	Run, Pool, Boot, Generation, FS, Mount, Program string
	Args                                            []string
	Before                                          map[string]string
}

func (n NativeStorage) trimPool(ctx context.Context, pool string) (poolIdentity, error) {
	var id poolIdentity
	if !poolNamePattern.MatchString(pool) {
		return id, errTarget
	}
	array, err := n.arrayStatus()
	if err != nil || array["mdState"] != "STARTED" || array["fsState"] != "Started" {
		return id, errTarget
	}
	rows, err := n.diskRecords()
	if err != nil {
		return id, err
	}
	r := rows[pool]
	mount := "/mnt/" + pool
	if r["type"] != "Cache" || r["fsStatus"] != "Mounted" || r["fsMountpoint"] != mount {
		return id, errTarget
	}
	if strings.TrimPrefix(r["fsType"], "luks:") == "xfs" {
		if pool == "user" || pool == "user0" || pool == "disks" || !safe(r["id"]) || !safe(r["device"]) {
			return id, errTarget
		}
		raw, err := n.tool.run(ctx, "/bin/findmnt", "--json", "--mountpoint", mount, "--output", "ID,TARGET,FSTYPE,SOURCE,UUID")
		if err != nil {
			return id, err
		}
		var result struct {
			Filesystems []struct {
				ID                           json.RawMessage
				Target, FSType, Source, UUID string
			}
		}
		if json.Unmarshal([]byte(raw), &result) != nil || len(result.Filesystems) != 1 {
			return id, errTarget
		}
		m := result.Filesystems[0]
		mid, err := strconv.ParseUint(strings.Trim(string(m.ID), "\""), 10, 64)
		if err != nil || mid == 0 || m.Target != mount || m.FSType != "xfs" || !strings.HasPrefix(m.Source, "/dev/") || m.UUID == "" || filepath.Clean(m.Source) != m.Source {
			return id, errTarget
		}
		raw, err = n.tool.run(ctx, "/bin/lsblk", "-s", "-n", "-r", "-o", "KNAME,TYPE", m.Source)
		if err != nil {
			return id, err
		}
		physical := []string{}
		for line := range strings.SplitSeq(raw, "\n") {
			f := strings.Fields(line)
			if len(f) == 2 && f[1] == "disk" {
				physical = append(physical, f[0])
			}
		}
		if !slices.Equal(physical, []string{r["device"]}) {
			return id, errTarget
		}
		id = poolIdentity{FS: "xfs", Name: pool, Mount: mount, Members: []string{r["id"]}, Generation: storageDigest([]any{mid, m.UUID, m.Source, r["device"], r["id"]})}
	} else {
		id, err = n.poolIdentity(ctx, "", pool)
		if err != nil {
			return id, err
		}
	}
	if len(id.Members) == 0 {
		return id, errTarget
	}
	for _, serial := range id.Members {
		row, err := matchDevice(rows, serial)
		if err != nil {
			return id, err
		}
		rot, err := file(filepath.Join(n.diskAdminRoot, "/sys/class/block", row["device"], "queue/rotational"))
		if err != nil || rot != "0" {
			return id, errors.New("target pool has rotational or unidentified media")
		}
	}
	return id, nil
}
func (n NativeStorage) zfsTrimStatus(ctx context.Context, name string) (map[string]string, error) {
	raw, err := n.tool.run(ctx, zpoolProgram, "status", "-tLP", name)
	if err != nil {
		return nil, err
	}
	return parseZFSTrimStatus(raw, name)
}
func parseZFSTrimStatus(raw, name string) (map[string]string, error) {
	leaves := map[string]string{}
	pool := ""
	for line := range strings.SplitSeq(raw, "\n") {
		line = strings.TrimSpace(line)
		if p, ok := strings.CutPrefix(line, "pool: "); ok {
			pool = p
		}
		f := strings.Fields(line)
		if len(f) == 0 || !strings.HasPrefix(f[0], "/dev/") {
			continue
		}
		_, v, ok := strings.Cut(line, "(")
		if !ok || !strings.HasSuffix(v, ")") || v == "" || leaves[f[0]] != "" {
			return nil, errTarget
		}
		leaves[f[0]] = strings.TrimSuffix(v, ")")
	}
	if pool != name || len(leaves) == 0 {
		return nil, errTarget
	}
	return leaves, nil
}
func (n NativeStorage) trimState(ctx context.Context, pool string) (trimTask, error) {
	id, err := n.trimPool(ctx, pool)
	if err != nil {
		return trimTask{}, err
	}
	boot, err := n.moverBootVersion()
	if err != nil || boot == "" {
		return trimTask{}, errTarget
	}
	t := trimTask{Pool: pool, FS: id.FS, Mount: id.Mount, Generation: id.Generation, Boot: hash(boot), Program: fsTrimProgram, Args: []string{"-v", id.Mount}}
	if id.FS == "zfs" {
		t.Program = zpoolProgram
		t.Args = []string{"trim", "-w", pool}
		t.Before, err = n.zfsTrimStatus(ctx, pool)
		if err != nil {
			return t, err
		}
		for _, val := range t.Before {
			if val != "untrimmed" && !strings.HasPrefix(val, "100% trimmed, completed at ") {
				return t, errors.New("ZFS trim busy or unavailable")
			}
		}
	}
	return t, nil
}
func (n NativeStorage) TrimVersion(ctx context.Context, pool string) (string, error) {
	task, err := n.trimState(ctx, pool)
	if err != nil {
		return "", err
	}
	return storageDigest(task), nil
}
func (n NativeStorage) StartTrim(ctx context.Context, pool, stateDir, runID, expected string) (Reference, error) {
	if err := authorize(ctx, trimAction, "pool:"+pool); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	task, err := n.trimState(ctx, pool)
	if err != nil || storageDigest(task) != expected {
		return Reference{}, errors.Join(ErrNotApplied, errTarget)
	}
	dir, err := poolTaskDir(stateDir, runID)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	if err = os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return Reference{}, ErrNotApplied
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return Reference{}, ErrNotApplied
	}
	task.Run = runID
	if err = disk.Save(filepath.Join(dir, "trim.json"), task); err != nil {
		return Reference{}, ErrNotApplied
	}
	// Creating a durable job may take time. Recheck the mount and all
	// members immediately before dispatching the native operation.
	current, err := n.TrimVersion(ctx, pool)
	if err != nil || current != expected {
		return Reference{}, ErrNotApplied
	}
	if n.poolLaunch != nil {
		err = n.poolLaunch(dir, task.Program, task.Args...)
	} else if task.FS == "zfs" {
		err = launchPoolCommand(dir, task.Program, task.Args...)
	} else {
		// Only a fixed redirect is interpreted by the shell. After exec the
		// worker PID belongs to the native tool, as it does for pool scrubs.
		argv := append([]string{"-c", `exec "$@" > output`, "trim-worker", task.Program}, task.Args...)
		err = launchPoolCommand(dir, "/bin/sh", argv...)
	}
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	return Reference{Ref: runID, Values: map[string]string{"filesystem": task.FS, "pool": pool}}, nil
}

var trimmedCount = regexp.MustCompile(`^[^\n()]+ \(([0-9]+) bytes?\) trimmed$`)

func (n NativeStorage) ObserveTrim(ctx context.Context, pool, stateDir, runID string) (string, Reference, error) {
	if err := authorize(ctx, trimAction, "pool:"+pool); err != nil {
		return "unknown", Reference{}, err
	}
	dir, err := poolTaskDir(stateDir, runID)
	if err != nil {
		return "unknown", Reference{}, err
	}
	var task trimTask
	if err = disk.Load(filepath.Join(dir, "trim.json"), &task); err != nil || task.Run != runID || task.Pool != pool {
		return "unknown", Reference{}, errTarget
	}
	ref := Reference{Ref: runID, Values: map[string]string{"pool": pool, "filesystem": task.FS}}
	boot, err := n.moverBootVersion()
	if err != nil || hash(boot) != task.Boot {
		return "unknown", ref, nil
	}
	id, err := n.trimPool(ctx, pool)
	if err != nil || id.Generation != task.Generation {
		return "unknown", ref, nil
	}
	exit, err := file(filepath.Join(dir, "exit"))
	if os.IsNotExist(err) {
		pid, err := file(filepath.Join(dir, "pid"))
		if err != nil || !validMoverPID(pid) {
			return "unknown", ref, nil
		}
		root := n.procRoot
		if root == "" {
			root = "/proc"
		}
		raw, err := os.ReadFile(filepath.Join(root, pid, "cmdline"))
		if err != nil || !slices.Equal(strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00"), append([]string{task.Program}, task.Args...)) {
			return "unknown", ref, nil
		}
		ref.Values["pid"] = pid
		return "running", ref, nil
	}
	code, e := strconv.Atoi(exit)
	if err != nil || e != nil || code < 0 || code > 255 {
		return "unknown", ref, nil
	}
	ref.Values["exit_code"] = exit
	if code != 0 {
		return "failed", ref, nil
	}
	if task.FS == "zfs" {
		terminal, err := file(filepath.Join(dir, "terminal"))
		if err != nil {
			return "unknown", ref, nil
		}
		leaves, err := parseZFSTrimStatus(terminal, pool)
		if err != nil || len(leaves) != len(task.Before) {
			return "unknown", ref, nil
		}
		for leaf, state := range leaves {
			old, ok := task.Before[leaf]
			if !ok || old == state || !strings.HasPrefix(state, "100% trimmed, completed at ") {
				return "unknown", ref, nil
			}
		}
		ref.Values["device_status_digest"] = storageDigest(leaves)
		ref.Values["devices_completed"] = strconv.Itoa(len(leaves))
	} else {
		out, err := file(filepath.Join(dir, "output"))
		msg, ok := strings.CutPrefix(out, id.Mount+": ")
		parts := trimmedCount.FindStringSubmatch(msg)
		if err != nil || !ok || len(parts) != 2 {
			return "unknown", ref, nil
		}
		if _, err = strconv.ParseUint(parts[1], 10, 64); err != nil {
			return "unknown", ref, nil
		}
		ref.Values["bytes_trimmed"] = parts[1]
	}
	return "succeeded", ref, nil
}
