package catalog

import (
	"errors"
	"slices"
	"strconv"
	"strings"
)

const FSCheckStart = "storage.disk.filesystem.check.start"
const FSCheckCancel = "storage.disk.filesystem.check.cancel"

// One additional grant is needed for the pool; the selected disk is a member.
const maxDiskSettingsMembers = min(256, maxExplicitTargets-1)

func storageDiskAdminActions() []Action {
	type p = map[string]Schema
	host := targetSchema("host")
	out := []Action{}
	ref := Object(p{"ref": Str, "values": {Type: "object"}}, "ref")
	add := func(action, kind string, in p, req []string, requires []string, evidence string) {
		switch kind {
		case "disk":
			in["target"] = targetSchema("disk")
			req = append(req, "target")
		case "pool":
			in["target"] = pattern(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
			req = append(req, "target")
		case "disk-or-host":
			in["target"] = Schema{Type: "string", OneOf: []Schema{host, pattern(`^disk:[A-Za-z0-9_][A-Za-z0-9_. -]{0,127}$`)}}
		default:
			in["target"] = host
		}
		effect := "write"
		if action == "storage.trim.run" || action == FSCheckStart || action == FSCheckCancel {
			effect = "exec"
		}
		outSchema := runSchema(ref)
		if action == "storage.disk.settings.update" {
			outSchema.Properties["dependencies"] = array(Str, maxDiskSettingsMembers)
		}
		out = append(out, Action{ID: action, Effect: effect, Target: kind, Preflight: true, Input: Object(in, req...), Output: outSchema, Requires: requires, Evidence: evidence})
	}
	checks := []string{"lsblk", "mdcmd", "/var/local/emhttp"}
	add(FSCheckStart, "disk", p{"mode": pattern("^(check|repair|zero_log)$")}, nil, checks, "Bound maintenance-mode filesystem, checker identity, native exit code and check-log fingerprint")
	add(FSCheckCancel, "disk", p{}, nil, checks, "Verified exit of the pinned native worker for the selected disk")
	smart := []string{"smartctl", "/var/local/emhttp"}
	add("storage.disk.smart.test.start", "disk", p{"test": pattern(`^(short|long)$`)}, []string{"test"}, smart, "Running self-test on the selected stable disk, or a newly completed log entry")
	add("storage.disk.smart.test.abort", "disk", p{}, nil, smart, "Stopped self-test confirmed by a new abort record on the same disk")
	settings := p{"smSelect": pattern(`^(|0|1)$`), "smLevel": pattern(`^(|1\.(00|05|10|15|20|25|50))$`), "smEvents": pattern(`^([0-9]{1,3}(\|[0-9]{1,3}){0,254})?$`), "smCustom": pattern(`^([0-9]{1,3}(,[0-9]{1,3}){0,254})?$`),
		"smType": pattern(`^( |(-d (ata|nvme|sat|scsi|3ware|aacraid|areca|hpt|cciss|marvell|megaraid|usbcypress|usbjmicron|usbprolific|usbsunplus|sntasmedia|sntjmicron|sntrealtek)))?$`),
		"smGlue": pattern(`^[,/]?$`), "smDevice": pattern(`^([A-Za-z0-9_-]{1,64}|bus/[0-9]+|cciss/c[0-9]+d[0-9]+|csmi[0-9]+,[0-9]+)?$`), "hotTemp": pattern(`^[0-9]{0,3}$`), "maxTemp": pattern(`^[0-9]{0,3}$`)}
	for _, k := range []string{"smPort1", "smPort2", "smPort3"} {
		settings[k] = pattern(`^([0-9]{1,10}|0x[0-9a-fA-F]{1,8}|auto|p|x)?$`)
	}
	add("storage.disk.smart.settings.update", "disk-or-host", settings, nil, []string{"/boot/config"}, "Selected global or per-disk SMART settings read back from persistent configuration")
	global := p{"startArray": pattern(`^(yes|no)$`), "spinupGroups": pattern(`^(yes|no)$`), "spindownDelay": pattern(`^([0-9]|15|30|45)$`), "defaultFsType": pattern(`^(luks:)?(xfs|btrfs|zfs|ext4)$`),
		"nr_requests": pattern(`^(Auto|[0-9]{1,10})$`), "queueDepth": pattern(`^(auto|1)$`), "md_scheduler": pattern(`^(auto|mq-deadline|kyber|bfq|none)$`), "md_write_method": pattern(`^(auto|0|1)$`), "display_power": pattern(`^1?$`)}
	for _, k := range []string{"shutdownTimeout", "poll_attributes", "md_num_stripes", "md_queue_limit", "md_sync_limit", "display_warning", "display_critical", "display_hot", "display_max", "display_hotssd", "display_maxssd", "zfs_arc_max"} {
		global[k] = pattern(`^[0-9]{1,20}$`)
		if strings.HasPrefix(k, "display_") {
			global[k] = pattern(`^[0-9]{0,3}$`)
		}
	}
	diskSettings := p{
		"comment": pattern(`^[^[:cntrl:]]{0,256}$`), "spinupGroup": pattern(`^[^[:cntrl:]]{0,256}$`),
		"spindownDelay": pattern(`^(-1|[0-9]|15|30|45)$`),
		"fsType":        pattern(`^(auto|(luks:)?(xfs|ext4|btrfs|zfs)|ntfs|exfat)$`), "fsProfile": pattern(`^(single|raid0|raid1|raid1c3|raid1c4|raid10|raid5|raid6|mirror|raidz1|raidz2|raidz3)?$`),
		"fsWidth": pattern(`^([1-9][0-9]{0,4})?$`), "compression": pattern(`^(on|off)$`), "autotrim": pattern(`^(on|off)$`),
		"shareEnabled": pattern(`^(yes|no)$`), "shareFloor": pattern(`^(0|[1-9][0-9]{0,15})$`),
		"warning": pattern(`^(100|[1-9]?[0-9])?$`), "critical": pattern(`^(100|[1-9]?[0-9])?$`),
		"pool": pattern(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`), "members": array(targetSchema("disk"), maxDiskSettingsMembers),
	}
	add("storage.disk.settings.update", "disk", diskSettings, nil, []string{"emcmd", "/var/local/emhttp"}, "Effective disk settings read back from the same slot, stable disk identity and any affected pool members")
	add("storage.disk.settings.global.update", "host", global, nil, []string{"emcmd", "/boot/config"}, "Persistent disk settings and effective emhttp values")
	add("storage.trim.run", "pool", p{}, nil, []string{"/var/local/emhttp", "findmnt", "lsblk"}, "Completed FITRIM byte count or ZFS device trim status for the same mounted SSD pool")
	for _, id := range []string{"storage.trim.settings.update", "storage.parity.schedule.update"} {
		in := p{"hour": integerRange(0, 23), "minute": integerRange(0, 59), "days": pattern(`^(\*|[0-6](,[0-6]){0,6})$`), "day_of_month": pattern(`^(\*|[1-9]|[12][0-9]|3[01]|28-31|W[1-4L])$`)}
		if id == "storage.trim.settings.update" {
			in["mode"] = pattern(`^(disabled|hourly|daily|weekly|monthly)$`)
			in["interval_hours"] = Number
		} else {
			in["mode"] = pattern(`^(disabled|daily|weekly|monthly|yearly|custom)$`)
			in["months"] = pattern(`^(\*|([1-9]|1[0-2])(,([1-9]|1[0-2])){0,11})$`)
			in["correct"] = Bool
			in["duration_hours"] = integerRange(1, 23)
			in["frequency_days"] = Number
		}
		scheduleProbe := "parity_schedule"
		if id == "storage.trim.settings.update" {
			scheduleProbe = "trim_schedule"
		}
		add(id, "host", in, []string{"mode"}, []string{"/boot/config", "php", "update_cron", scheduleProbe}, "Saved Dynamix settings and matching generated schedule in the installed root crontab")
	}
	return out
}

// StorageScheduleForm compiles the complete schedule to the whitelisted fields
// used by the 7.4.1 native scheduler. No free-form cron command is accepted.
func StorageScheduleForm(action string, args M) (map[string]string, error) {
	bad := errors.New("invalid storage schedule")
	mode, _ := args["mode"].(string)
	trim := action == "storage.trim.settings.update"
	modes := []string{"disabled", "daily", "weekly", "monthly", "yearly", "custom"}
	if trim {
		modes = []string{"disabled", "hourly", "daily", "weekly", "monthly"}
	} else if action != "storage.parity.schedule.update" {
		return nil, bad
	}
	i := slices.Index(modes, mode)
	if i < 0 {
		return nil, bad
	}
	allowed := map[string]bool{"mode": true, "target": true}
	form := map[string]string{"mode": strconv.Itoa(i)}
	integer := func(k string, lo, hi int) (int, bool) {
		allowed[k] = true
		n, ok := args[k].(float64)
		v := int(n)
		return v, ok && float64(v) == n && v >= lo && v <= hi
	}
	list := func(k string, lo, hi int, multi bool) (string, bool) {
		allowed[k] = true
		v, ok := args[k].(string)
		if !ok {
			return "", false
		}
		if v == "*" && multi {
			return v, true
		}
		seen := map[int]bool{}
		for _, s := range strings.Split(v, ",") {
			n, e := strconv.Atoi(s)
			if e != nil || s != strconv.Itoa(n) || n < lo || n > hi || seen[n] {
				return "", false
			}
			seen[n] = true
		}
		return v, multi || len(seen) == 1
	}
	if mode == "hourly" {
		n, ok := integer("interval_hours", 1, 8)
		if !ok || !slices.Contains([]int{1, 2, 3, 4, 6, 8}, n) {
			return nil, bad
		}
		form["hour"] = "*/" + strconv.Itoa(n)
		form["min"] = "0"
	} else if mode != "disabled" {
		h, ok := integer("hour", 0, 23)
		if !ok {
			return nil, bad
		}
		m, ok := integer("minute", 0, 59)
		if !ok || trim && m%5 != 0 || !trim && m%30 != 0 {
			return nil, bad
		}
		form["hour"] = strconv.Itoa(h)
		if trim {
			form["min"] = strconv.Itoa(m)
		} else {
			form["hour"] = strconv.Itoa(m) + " " + form["hour"]
			allowed["correct"] = true
			correct, ok := args["correct"].(bool)
			if !ok {
				return nil, bad
			}
			form["write"] = "NOCORRECT"
			if correct {
				form["write"] = ""
			}
			form["cumulative"] = ""
			if args["duration_hours"] != nil {
				if mode == "daily" {
					return nil, bad
				}
				hours, ok := integer("duration_hours", 1, 23)
				if !ok {
					return nil, bad
				}
				freq, ok := integer("frequency_days", 1, 7)
				if !ok || freq != 1 && (freq != 7 || mode == "weekly") {
					return nil, bad
				}
				form["cumulative"] = "1"
				form["duration"] = strconv.Itoa(hours)
				form["frequency"] = strconv.Itoa(freq)
			}
		}
	}
	if mode == "weekly" || mode == "custom" {
		d, ok := list("days", 0, 6, mode == "custom")
		if !ok {
			return nil, bad
		}
		form["day"] = d
	}
	if mode == "monthly" || mode == "yearly" || mode == "custom" {
		allowed["day_of_month"] = true
		d, ok := args["day_of_month"].(string)
		if mode == "custom" {
			if !slices.Contains([]string{"*", "W1", "W2", "W3", "W4", "WL"}, d) {
				return nil, bad
			}
		} else if d != "28-31" || trim {
			v, e := strconv.Atoi(d)
			if !ok || e != nil || d != strconv.Itoa(v) || v < 1 || v > 31 {
				return nil, bad
			}
		}
		form["dotm"] = d
	}
	if mode == "yearly" || mode == "custom" {
		v, ok := list("months", 1, 12, mode == "custom")
		if !ok {
			return nil, bad
		}
		form["month"] = v
	}
	for k := range args {
		if !allowed[k] {
			return nil, bad
		}
	}
	return form, nil
}

// diskSettingsTargets includes the entire pool for a change to shared settings.
// The native adapter independently compares the submitted IDs to assigned devices.
func diskSettingsTargets(in M) ([]string, error) {
	bad := errors.New("invalid disk settings or membership")
	target := "disk:" + in["target"].(string)
	pool, hasPool := in["pool"].(string)
	members, hasMembers := in["members"].([]any)
	if hasPool != hasMembers || len(in) == 1 || hasPool && len(in) == 3 {
		return nil, bad
	}
	if width, _ := in["fsWidth"].(string); width != "" {
		n, err := strconv.Atoi(width)
		if err != nil || n > 65535 {
			return nil, bad
		}
	}
	if !hasPool {
		return []string{target}, nil
	}
	keys := []string{"pool:" + pool}
	for _, id := range members {
		key := "disk:" + id.(string)
		if slices.Contains(keys, key) {
			return nil, bad
		}
		keys = append(keys, key)
	}
	if !slices.Contains(keys, target) {
		return nil, bad
	}
	slices.Sort(keys)
	return keys, nil
}
