package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// PoolSchedule describes the fields offered by DeviceInfo.page. Usage is
// optional because a zero-percent balance and the fifty-percent default differ.
type PoolSchedule struct {
	Mode                                    string
	Minute, Hour, Interval, Day, DayOfMonth int
	Usage                                   *int
}

type poolScheduleSpec struct {
	storageSchedule
	fs, command string
	form        map[string]string
}

func poolScheduleFor(action, pool string, req PoolSchedule) (poolScheduleSpec, error) {
	var s poolScheduleSpec
	if !poolNamePattern.MatchString(pool) {
		return s, errTarget
	}
	var op string
	switch action {
	case "storage.pool.btrfs.balance.schedule.update":
		s.fs, op = "btrfs", "balance"
	case "storage.pool.btrfs.scrub.schedule.update":
		s.fs, op = "btrfs", "scrub"
	case "storage.pool.zfs.scrub.schedule.update":
		s.fs, op = "zfs", "scrub"
	default:
		return s, errTarget
	}
	s.job = op + "_" + pool
	s.section = strings.ReplaceAll(s.job, "-", "_")
	s.header = "# Generated " + s.fs + " " + strings.ReplaceAll(s.job, "_", " ") + " schedule:"
	s.include = "/usr/local/emhttp/webGui/include/update." + s.fs + ".php"
	s.command = "/usr/local/emhttp/plugins/dynamix/scripts/" + s.fs + "_" + op + " start "
	s.form = map[string]string{}
	var mode int
	if req.Minute < 0 || req.Minute > 55 || req.Minute%5 != 0 || req.Hour < 0 || req.Hour > 23 {
		return s, errTarget
	}
	switch req.Mode {
	case "disabled":
		mode = 0
	case "hourly":
		mode = 1
	case "daily":
		mode = 2
	case "weekly":
		mode = 3
	case "monthly":
		mode = 4
	default:
		return s, errTarget
	}
	if mode != 1 && req.Interval != 0 || mode != 3 && req.Day != 0 || mode != 4 && req.DayOfMonth != 0 ||
		mode <= 1 && (req.Hour != 0 || req.Minute != 0) || req.Usage != nil && (op != "balance" || mode == 0) {
		return s, errTarget
	}
	s.form["mode"] = strconv.Itoa(mode)
	switch mode {
	case 1:
		if !slices.Contains([]int{1, 2, 3, 4, 6, 8}, req.Interval) {
			return s, errTarget
		}
		s.form["hour"] = "*/" + strconv.Itoa(req.Interval)
		s.form["min"] = "0"
	case 2, 3, 4:
		s.form["hour"] = strconv.Itoa(req.Hour)
		s.form["min"] = strconv.Itoa(req.Minute)
	}
	if mode == 3 {
		if req.Day < 0 || req.Day > 6 {
			return s, errTarget
		}
		s.form["day"] = strconv.Itoa(req.Day)
	}
	if mode == 4 {
		if req.DayOfMonth < 1 || req.DayOfMonth > 31 {
			return s, errTarget
		}
		s.form["dotm"] = strconv.Itoa(req.DayOfMonth)
	}
	switch {
	case op == "balance":
		usage := 50
		if req.Usage != nil {
			usage = *req.Usage
		}
		if usage < 0 || usage > 100 {
			return s, errTarget
		}
		if mode != 0 {
			s.form["usage"] = strconv.Itoa(usage)
		}
		s.command += "/mnt/" + pool + " -dusage=" + strconv.Itoa(usage)
	case s.fs == "btrfs":
		s.command += "/mnt/" + pool + " -r"
	default:
		s.command += pool
	}
	return s, nil
}

type poolScheduleObservation struct {
	scheduleSnapshot
	spec                poolScheduleSpec
	version, generation string
	active              []string
}

func (n NativeStorage) inspectPoolSchedule(ctx context.Context, action, pool string, req PoolSchedule) (poolScheduleObservation, error) {
	var o poolScheduleObservation
	if e := authorize(ctx, action, "pool:"+pool); e != nil {
		return o, e
	}
	s, e := poolScheduleFor(action, pool, req)
	if e != nil {
		return o, e
	}
	id, e := n.poolIdentity(ctx, "", pool)
	if e != nil || id.FS != s.fs {
		return o, errTarget
	}
	// The upstream settings section normalizes hyphens to underscores. Refuse
	// two live pool names that could address the very same section.
	rows, e := n.diskRecords()
	if e != nil {
		return o, e
	}
	for name, row := range rows {
		if name != pool && row["type"] == "Cache" && strings.ReplaceAll(name, "-", "_") == strings.ReplaceAll(pool, "-", "_") {
			return o, errTarget
		}
	}
	if _, e = readPowerFile(filepath.Join(n.diskAdminRoot, "/boot/config/plugins/dynamix", s.job+".cron"), true); e != nil {
		return o, e
	}
	snap, e := n.scheduleSnapshot(s.storageSchedule)
	if e != nil {
		return o, e
	}
	// update_cron installs all plugin fragments in the root crontab. Locate
	// duplicate commands even if another fragment placed them under a different
	// heading, particularly when this job is being disabled.
	rootCron, _, e := optionalMoverFile(filepath.Join(n.diskAdminRoot, "/etc/cron.d/root"))
	if e != nil {
		return o, e
	}
	entry := strings.Fields(s.command)
	var active []string
	for line := range strings.SplitSeq(string(rootCron), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) >= 8 && slices.Equal(f[5:8], entry[:3]) {
			active = append(active, line)
		}
	}
	boot, e := n.moverBootVersion()
	if e != nil || boot == "" {
		return o, errTarget
	}
	return poolScheduleObservation{snap, s, storageDigest([]any{boot, id.Generation, action, req, hash(string(snap.saved.bytes)), snap.fragmentExists, hash(string(snap.fragment)), snap.installed, active}), id.Generation, active}, nil
}

func (n NativeStorage) PoolScheduleVersion(ctx context.Context, action, pool string, req PoolSchedule) (string, error) {
	o, e := n.inspectPoolSchedule(ctx, action, pool, req)
	return o.version, e
}

func (n NativeStorage) SetPoolSchedule(ctx context.Context, action, pool, expected string, req PoolSchedule) (Reference, error) {
	before, e := n.inspectPoolSchedule(ctx, action, pool, req)
	if e != nil || before.version != expected {
		return Reference{}, ErrNotApplied
	}
	s := before.spec
	next, e := patchSystemSection(before.saved.bytes, s.section, s.form)
	if e != nil {
		return Reference{}, errors.Join(ErrNotApplied, e)
	}
	payload := maps.Clone(s.form)
	payload["#job"] = s.job + ";" + s.command
	data, e := json.Marshal(payload)
	if e != nil {
		return Reference{}, errors.Join(ErrNotApplied, e)
	}
	if e = before.saved.write(next); e != nil {
		return Reference{}, e
	}
	_, applyErr := n.tool.run(ctx, "/usr/bin/php", "-d", "short_open_tag=1", "-r", schedulerPHP, "--", string(data), s.include)
	after, e := n.inspectPoolSchedule(ctx, action, pool, req)
	if e != nil {
		return Reference{}, errors.Join(applyErr, e)
	}
	if after.generation != before.generation {
		return Reference{}, errors.New("scheduled pool identity changed")
	}
	actual := parseINI(string(after.saved.bytes))[s.section]
	for k, v := range s.form {
		if actual[k] != v {
			return Reference{}, errors.New("pool schedule configuration differs after application")
		}
	}
	if s.form["mode"] == "0" {
		if after.fragmentExists || len(after.installed) != 0 || len(after.active) != 0 {
			return Reference{}, errors.New("pool schedule is still installed")
		}
	} else {
		line := fmt.Sprintf("%s %s %s * %s %s &> /dev/null", s.form["min"], s.form["hour"], cronField(s.form, "dotm"), cronField(s.form, "day"), s.command)
		want := []string{s.header, line}
		if !after.fragmentExists || !slices.Equal(strings.Split(strings.TrimSpace(string(after.fragment)), "\n"), want) || !slices.Equal(after.installed, want) || !slices.Equal(after.active, []string{line}) {
			return Reference{}, errors.New("pool schedule differs from installed cron entry")
		}
	}
	result := maps.Clone(s.form)
	result["pool"] = pool
	result["cron_digest"] = hash(string(after.fragment))
	return Reference{Ref: after.version, Values: result}, nil
}
