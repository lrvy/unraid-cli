package adapters

import (
	"context"
	"errors"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	globalDiskCfg   = "/boot/config/disk.cfg"
	globalZFSConfig = "/boot/config/modprobe.d/zfs.conf"
	zfsARCParameter = "/sys/module/zfs/parameters/zfs_arc_max"
)

func validGlobalDiskField(k, v string) bool {
	switch k {
	case "startArray", "spinupGroups":
		return v == "yes" || v == "no"
	case "spindownDelay":
		return slices.Contains([]string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "15", "30", "45"}, v)
	case "defaultFsType":
		return slices.Contains([]string{"xfs", "zfs", "btrfs", "ext4"}, strings.TrimPrefix(v, "luks:"))
	case "queueDepth":
		return v == "auto" || v == "1"
	case "md_scheduler":
		return slices.Contains([]string{"auto", "mq-deadline", "kyber", "bfq", "none"}, v)
	case "md_write_method":
		return v == "auto" || v == "0" || v == "1"
	case "nr_requests":
		return v == "Auto" || diskNumber(v, 2147483647)
	case "shutdownTimeout", "poll_attributes", "md_num_stripes", "md_queue_limit", "md_sync_limit":
		return diskNumber(v, 2147483647)
	case "display_power":
		return v == "" || v == "1"
	case "display_warning", "display_critical":
		return v == "" || diskNumber(v, 100)
	case "display_hot", "display_max", "display_hotssd", "display_maxssd":
		return v == "" || diskNumber(v, 300)
	case "zfs_arc_max":
		b, e := strconv.ParseUint(v, 10, 63)
		return e == nil && strconv.FormatUint(b, 10) == v
	}
	return false
}
func patchARC(data []byte, value string) ([]byte, error) {
	lines := strings.SplitAfter(string(data), "\n")
	found := false
	for i, line := range lines {
		body, comment, hasComment := strings.Cut(line, "#")
		fields := strings.Fields(body)
		if len(fields) < 2 || fields[0] != "options" || fields[1] != "zfs" {
			continue
		}
		for j := 2; j < len(fields); j++ {
			if !strings.HasPrefix(fields[j], "zfs_arc_max=") {
				continue
			}
			if found {
				return nil, errors.New("duplicate ZFS ARC setting")
			}
			found = true
			if strings.HasSuffix(strings.TrimSpace(body), "\\") {
				return nil, errors.New("unsupported multiline ZFS options")
			}
			fields[j] = "zfs_arc_max=" + value
			lines[i] = strings.Join(fields, " ")
			if hasComment {
				lines[i] += " #" + strings.TrimSuffix(comment, "\n")
			}
			lines[i] += "\n"
		}
	}
	out := strings.Join(lines, "")
	if !found {
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		out += "options zfs zfs_arc_max=" + value + "\n"
	}
	return []byte(out), nil
}
func (n NativeStorage) checkARCLimit(v string) error {
	if v == "0" {
		return nil
	}
	mem, err := file(n.adminPath("/proc/meminfo"))
	if err != nil {
		return err
	}
	for _, line := range strings.Split(mem, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "MemTotal:" || fields[2] != "kB" {
			continue
		}
		kb, err := strconv.ParseUint(fields[1], 10, 48)
		if err != nil {
			return err
		}
		max := ((kb*1024/10*9 + (1 << 30) - 1) / (1 << 30)) * (1 << 30)
		desired, _ := strconv.ParseUint(v, 10, 63)
		if desired > max {
			return errors.New("ARC limit exceeds the native memory bound")
		}
		return nil
	}
	return errors.New("physical memory unavailable")
}
func currentARC(path string) (string, bool, error) {
	value, err := file(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	return value, err == nil, err
}
func (n NativeStorage) planGlobalDisk(v map[string]string) (diskAdminOp, error) {
	if len(v) == 0 {
		return diskAdminOp{}, errTarget
	}
	fields, display := map[string]string{}, map[string]string{}
	for k, val := range v {
		if !validGlobalDiskField(k, val) {
			return diskAdminOp{}, errTarget
		}
		if short, ok := strings.CutPrefix(k, "display_"); ok {
			display[short] = val
		} else if k != "zfs_arc_max" {
			fields[k] = val
		}
	}
	var diskCfg, displayCfg, arcCfg powerFile
	var nextDisplay, nextARC []byte
	var liveFields map[string]string
	var err error
	var arcLive string
	var moduleLoaded bool
	arc, arcRequested := v["zfs_arc_max"]
	if len(fields) > 0 {
		liveFields, err = n.arrayStatus()
		if err != nil {
			return diskAdminOp{}, err
		}
		if liveFields["fsState"] != "Started" && liveFields["fsState"] != "Stopped" {
			return diskAdminOp{}, errors.New("array state is transitioning")
		}
		diskCfg, err = readPowerFile(n.adminPath(globalDiskCfg), true)
		if err != nil {
			return diskAdminOp{}, err
		}
	}
	if len(display) > 0 {
		displayCfg, err = readPowerFile(n.adminPath(dynamixPowerConfig), true)
		if err != nil {
			return diskAdminOp{}, err
		}
		nextDisplay, err = diskINIChanges(displayCfg.bytes, "display", display)
		if err != nil {
			return diskAdminOp{}, err
		}
		newValues := parseINI(string(nextDisplay))["display"]
		for _, pair := range [][2]string{{"hot", "max"}, {"hotssd", "maxssd"}, {"warning", "critical"}} {
			low, _ := strconv.Atoi(newValues[pair[0]])
			hi, _ := strconv.Atoi(newValues[pair[1]])
			if hi > 0 && low > hi {
				return diskAdminOp{}, errors.New("critical threshold is below warning threshold")
			}
		}
	}
	if arcRequested {
		if err = n.checkARCLimit(arc); err != nil {
			return diskAdminOp{}, err
		}
		arcCfg, err = readPowerFile(n.adminPath(globalZFSConfig), true)
		if err != nil {
			return diskAdminOp{}, err
		}
		nextARC, err = patchARC(arcCfg.bytes, arc)
		if err != nil {
			return diskAdminOp{}, err
		}
		arcLive, moduleLoaded, err = currentARC(n.adminPath(zfsARCParameter))
		if err != nil {
			return diskAdminOp{}, err
		}
	}
	observed := selected(liveFields, append(slices.Sorted(maps.Keys(fields)), "fsState", "mdState")...)
	generation := []any{observed, hash(string(diskCfg.bytes)), hash(string(displayCfg.bytes)), hash(string(arcCfg.bytes)), arcLive, moduleLoaded}
	return diskAdminOp{generation, func(ctx context.Context) (Reference, error) {
		evidence := map[string]string{}
		if len(fields) > 0 {
			query := url.Values{"changeDisk": {"apply"}}
			saved := parseINI(string(diskCfg.bytes))[""]
			changed := false
			for k, want := range fields {
				query.Set(k, want)
				if liveFields[k] != want || saved[k] != want {
					changed = true
				}
			}
			if changed {
				if _, err := n.tool.run(ctx, emcmd, query.Encode()); err != nil {
					return Reference{}, err
				}
			}
			poll, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			for {
				real, e := n.arrayStatus()
				persisted, e2 := readPowerFile(n.adminPath(globalDiskCfg), true)
				actual := parseINI(string(persisted.bytes))[""]
				match := e == nil && e2 == nil
				for k, want := range fields {
					if real[k] != want || actual[k] != want {
						match = false
					}
				}
				if match {
					maps.Copy(evidence, fields)
					break
				}
				select {
				case <-poll.Done():
					return Reference{}, errors.New("persistent and emhttp disk settings do not agree")
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
		if len(display) > 0 {
			if err := displayCfg.write(nextDisplay); err != nil {
				return Reference{}, err
			}
			saved, err := readPowerFile(n.adminPath(dynamixPowerConfig), false)
			if err != nil {
				return Reference{}, err
			}
			actual := parseINI(string(saved.bytes))["display"]
			for k, want := range display {
				if actual[k] != want {
					return Reference{}, errors.New("disk warning setting differs")
				}
				evidence["display_"+k] = actual[k]
			}
		}
		if arcRequested {
			if err := arcCfg.write(nextARC); err != nil {
				return Reference{}, err
			}
			evidence["zfs_arc_max"] = arc
			p := n.adminPath(zfsARCParameter)
			before, loaded, err := currentARC(p)
			if err != nil || loaded != moduleLoaded {
				return Reference{}, errors.New("ZFS module state changed")
			}
			if loaded {
				if before != arc {
					f, err := os.OpenFile(p, os.O_WRONLY|os.O_TRUNC, 0)
					if err != nil {
						return Reference{}, err
					}
					_, we := f.WriteString(arc)
					ce := f.Close()
					if we != nil || ce != nil {
						return Reference{}, errors.Join(we, ce)
					}
				}
				after, loaded, err := currentARC(p)
				if err != nil || !loaded || after != arc {
					return Reference{}, errors.New("ZFS ARC runtime read-back differs")
				}
				evidence["zfs_arc_max_runtime"] = after
			} else {
				evidence["zfs_module"] = "unloaded"
			}
		}
		return Reference{Ref: storageDigest(evidence), Values: evidence}, nil
	}}, nil
}
