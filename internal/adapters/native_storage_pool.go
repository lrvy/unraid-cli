package adapters

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"strconv"
	"strings"
)

const btrfsProgram = "/sbin/btrfs"
const zpoolProgram = "/usr/sbin/zpool"

type poolJob struct{ FS, Operation, Verb, Profile string }

func poolJobFor(action, operation string) (poolJob, error) {
	var j poolJob
	switch action {
	case poolConvertAction:
		if _, known := btrfsConversions[operation]; !known {
			return j, errTarget
		}
		j = poolJob{"btrfs", "balance", "start", operation}
	case "storage.pool.maintenance.start", "storage.pool.maintenance.stop", "storage.pool.maintenance.status":
		j.Operation = operation
		if j.Operation == "" {
			j.Operation = "scrub"
		}
		if j.Operation != "scrub" && j.Operation != "balance" {
			return j, errTarget
		}
		j.Verb = strings.TrimPrefix(action, "storage.pool.maintenance.")
	case "storage.disk.btrfs.scrub.start", "storage.disk.btrfs.scrub.cancel", "storage.disk.btrfs.balance.start", "storage.disk.btrfs.balance.cancel",
		"storage.disk.zfs.scrub.start", "storage.disk.zfs.scrub.cancel":
		parts := strings.Split(action, ".")
		j = poolJob{parts[2], parts[3], parts[4], ""}
	case "storage.disk.zfs.upgrade":
		j = poolJob{"zfs", "upgrade", "upgrade", ""}
	default:
		return j, errTarget
	}
	if j.Verb == "cancel" {
		j.Verb = "stop"
	}
	return j, nil
}

func poolKeys(diskID, pool string) []string {
	var keys []string
	if diskID != "" {
		keys = append(keys, "disk:"+diskID)
	}
	if pool != "" {
		keys = append(keys, "pool:"+pool)
	}
	return keys
}

type poolCheck struct {
	ID      poolIdentity
	Job     poolJob
	State   map[string]string
	Version string
}

func (n NativeStorage) poolCheck(ctx context.Context, action, diskID, pool, operation string, preflight bool) (poolCheck, error) {
	var c poolCheck
	job, e := poolJobFor(action, operation)
	if e != nil || strings.HasPrefix(action, "storage.disk.") && diskID == "" {
		return c, errTarget
	}
	id, e := n.poolIdentity(ctx, diskID, pool)
	if e != nil || job.FS != "" && job.FS != id.FS || job.Operation == "balance" && id.FS != "btrfs" {
		return c, errTarget
	}
	if job.Profile != "" {
		members := map[string]bool{}
		for _, serial := range id.Members {
			members[serial] = true
		}
		if pool == "" || diskID != "" || len(members) < btrfsConversions[job.Profile].minMembers {
			return c, errTarget
		}
	}
	job.FS = id.FS
	state, e := n.poolState(ctx, id, job)
	if e != nil {
		return c, e
	}
	if preflight {
		switch job.Verb {
		case "start":
			if state["state"] == "running" || state["state"] == "paused" || state["state"] == "busy" {
				return c, errTarget
			}
		case "stop":
			if state["state"] != "running" && state["state"] != "paused" {
				return c, errTarget
			}
		case "upgrade":
			if state["state"] != "available" {
				return c, errTarget
			}
		}
	}
	return poolCheck{id, job, state, storageDigest([]any{id.Generation, job, state["state"], state["started"], state["features"], state["data_profiles"], state["metadata_profiles"]})}, nil
}

func (n NativeStorage) poolState(ctx context.Context, id poolIdentity, job poolJob) (map[string]string, error) {
	v := map[string]string{"filesystem": id.FS, "pool": id.Name, "operation": job.Operation, "identity": id.Generation}
	if id.FS == "btrfs" {
		out, e := n.tool.run(ctx, btrfsProgram, job.Operation, "status", id.Mount)
		if e != nil {
			// btrfs balance status exits 1 for a successfully observed
			// pending balance and 2 for an actual query failure.
			var exit interface{ ExitCode() int }
			if job.Operation != "balance" || !errors.As(e, &exit) || exit.ExitCode() != 1 ||
				!(strings.HasPrefix(out, "Balance on '"+id.Mount+"' is running") || strings.HasPrefix(out, "Balance on '"+id.Mount+"' is paused")) {
				return nil, e
			}
		}
		if job.Operation == "balance" {
			switch {
			case strings.HasPrefix(out, "No balance found on '"+id.Mount+"'"):
				v["state"] = "idle"
			case strings.HasPrefix(out, "Balance on '"+id.Mount+"' is running"):
				v["state"] = "running"
			case strings.HasPrefix(out, "Balance on '"+id.Mount+"' is paused"):
				v["state"] = "paused"
			default:
				return nil, errTarget
			}
			if job.Profile != "" {
				raw, err := n.tool.run(ctx, btrfsProgram, "filesystem", "df", "--raw", id.Mount)
				d, m, ok := btrfsProfiles(raw)
				if err != nil || !ok {
					return nil, errTarget
				}
				v["data_profiles"] = strings.Join(d, ",")
				v["metadata_profiles"] = strings.Join(m, ",")
				v["requested_profile"] = job.Profile
			}
			if _, progress, ok := strings.Cut(out, "\n"); ok {
				v["progress"] = strings.TrimSpace(progress)
			}
			return v, nil
		}
		if uuid := poolFSID.FindStringSubmatch(out); len(uuid) != 2 || !strings.EqualFold(uuid[1], id.FSID) {
			return nil, errTarget
		}
		for line := range strings.SplitSeq(out, "\n") {
			key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
			value = strings.TrimSpace(value)
			switch key {
			case "no stats available":
				v["state"] = "idle"
			case "Status":
				v["state"] = value
			case "Scrub started", "Scrub resumed":
				v["started"] = value
			case "Error summary":
				v["errors"] = value
			case "Total to scrub", "Bytes scrubbed", "Rate", "Duration", "Time left":
				v[key] = value
			}
		}
		switch v["state"] {
		case "idle", "running", "finished", "aborted", "interrupted":
			return v, nil
		}
		return nil, errTarget
	}
	if job.Operation == "upgrade" {
		out, e := n.tool.run(ctx, zpoolProgram, "get", "-Hp", "-o", "property,value", "all", id.Name)
		if e != nil {
			return nil, e
		}
		features := map[string]string{}
		disabled := 0
		for line := range strings.SplitSeq(out, "\n") {
			k, val, ok := strings.Cut(line, "\t")
			if !ok || !strings.HasPrefix(k, "feature@") {
				continue
			}
			switch val {
			case "disabled":
				disabled++
			case "enabled", "active":
			default:
				return nil, errTarget
			}
			features[k] = val
		}
		if len(features) == 0 {
			return nil, errTarget
		}
		v["features"] = storageDigest(features)
		v["disabled_features"] = strconv.Itoa(disabled)
		// A compatibility profile can intentionally leave supported features
		// disabled. Check the pool's native upgrade advisory as the WebGUI does.
		text, err := n.tool.run(ctx, zpoolProgram, "status", "-P", id.Name)
		if err != nil || !strings.Contains(text, "pool: "+id.Name+"\n") || !strings.Contains(text, "config:") {
			return nil, errTarget
		}
		v["state"] = "upgraded"
		if strings.Contains(text, "Enable all features using 'zpool upgrade'") || strings.Contains(text, "Upgrade the pool using 'zpool upgrade'") {
			if disabled == 0 {
				return nil, errTarget
			}
			v["state"] = "available"
		}
		return v, nil
	}
	out, e := n.tool.run(ctx, zpoolProgram, "status", "-P", id.Name)
	if e != nil {
		return nil, e
	}
	if !strings.Contains("\n"+out, "pool: "+id.Name+"\n") || !strings.Contains(out, "config:") || !strings.Contains(out, "errors:") {
		return nil, errTarget
	}
	v["state"] = "idle"
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if scan, ok := strings.CutPrefix(line, "scan:"); ok {
			scan = strings.TrimSpace(scan)
			switch {
			case strings.HasPrefix(scan, "scrub in progress since "):
				v["state"] = "running"
				v["started"] = strings.TrimPrefix(scan, "scrub in progress since ")
			case strings.HasPrefix(scan, "scrub paused since "):
				v["state"] = "paused"
				v["started"] = strings.TrimPrefix(scan, "scrub paused since ")
			case strings.HasPrefix(scan, "scrub repaired "):
				v["state"] = "finished"
				v["result"] = scan
			case strings.HasPrefix(scan, "scrub canceled on "):
				v["state"] = "aborted"
				v["result"] = scan
			case scan == "none requested", strings.HasPrefix(scan, "resilvered "), strings.HasPrefix(scan, "rebuild completed "):
			default:
				v["state"] = "busy"
			}
		}
		if strings.Contains(line, "% done") {
			v["progress"] = line
		}
	}
	return v, nil
}

func (n NativeStorage) PoolVersion(ctx context.Context, action, diskID, pool, operation string) (string, error) {
	if e := authorize(ctx, action, poolKeys(diskID, pool)...); e != nil {
		return "", e
	}
	c, e := n.poolCheck(ctx, action, diskID, pool, operation, true)
	return c.Version, e
}
func (n NativeStorage) PoolStatus(ctx context.Context, action, diskID, pool, operation string) (Fields, error) {
	if e := authorize(ctx, action, poolKeys(diskID, pool)...); e != nil {
		return Fields{}, e
	}
	c, e := n.poolCheck(ctx, action, diskID, pool, operation, false)
	return Fields{c.State}, e
}

func (n NativeStorage) ChangePool(ctx context.Context, action, diskID, pool, operation, stateDir, runID, expectedVersion string) (string, Reference, error) {
	if e := authorize(ctx, action, poolKeys(diskID, pool)...); e != nil || !moverRunID.MatchString(runID) {
		return "failed", Reference{}, ErrNotApplied
	}
	c, e := n.poolCheck(ctx, action, diskID, pool, operation, true)
	if e != nil || c.Version != expectedVersion {
		return "failed", Reference{}, ErrNotApplied
	}
	if c.Job.Verb == "start" {
		return n.launchPoolJob(ctx, c, action, diskID, pool, stateDir, runID)
	}
	var program string
	var args []string
	switch {
	case c.Job.Verb == "upgrade":
		program = zpoolProgram
		args = []string{"upgrade", c.ID.Name}
	case c.Job.Verb != "stop":
		return "failed", Reference{}, ErrNotApplied
	case c.ID.FS == "btrfs":
		program = btrfsProgram
		args = []string{c.Job.Operation, "cancel", c.ID.Mount}
	default:
		program = zpoolProgram
		args = []string{"scrub", "-s", c.ID.Name}
	}
	_, e = n.tool.run(ctx, program, args...)
	post, readErr := n.poolCheck(ctx, action, diskID, pool, operation, false)
	if readErr != nil || post.ID.Generation != c.ID.Generation {
		return "unknown", Reference{}, errors.New("pool identity or status unavailable")
	}
	ref := Reference{Ref: runID, Values: maps.Clone(post.State)}
	beforeDisabled, _ := strconv.Atoi(c.State["disabled_features"])
	afterDisabled, _ := strconv.Atoi(post.State["disabled_features"])
	if c.Job.Verb == "upgrade" && post.State["state"] == "upgraded" && afterDisabled < beforeDisabled && post.State["features"] != c.State["features"] {
		return "succeeded", ref, nil
	}
	if c.Job.Verb == "stop" && (post.State["state"] == "aborted" || c.Job.Operation == "balance" && post.State["state"] == "idle" && e == nil) {
		return "succeeded", ref, nil
	}
	return "unknown", ref, errors.New("pool change not confirmed")
}

func poolTaskDir(state, runID string) (string, error) {
	if !moverRunID.MatchString(runID) {
		return "", errTarget
	}
	return filepath.Join(state, "native-tasks", "pool", runID), nil
}
