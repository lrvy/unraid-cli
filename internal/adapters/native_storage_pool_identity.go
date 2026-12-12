package adapters

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type poolIdentity struct {
	FS, Name, Mount, Generation, FSID string
	Members                           []string
}

var mdPoolSlot = regexp.MustCompile(`^disk[1-9][0-9]*$`)
var poolNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
var poolFSID = regexp.MustCompile(`(?i)\buuid:\s+([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b`)
var btrfsDeviceCount = regexp.MustCompile(`\bTotal devices ([1-9][0-9]*)\b`)

func (n NativeStorage) poolIdentity(ctx context.Context, diskID, pool string) (poolIdentity, error) {
	var id poolIdentity
	rows, e := n.diskRecords()
	if e != nil || diskID == "" && pool == "" {
		return id, errTarget
	}
	var row map[string]string
	if diskID != "" {
		row, e = matchDevice(rows, diskID)
		if e != nil {
			return id, e
		}
	}
	if pool != "" {
		if !poolNamePattern.MatchString(pool) || rows[pool]["type"] != "Cache" {
			return id, errTarget
		}
		if row != nil && row["fsMountpoint"] != "" && row["fsMountpoint"] != rows[pool]["fsMountpoint"] {
			return id, errTarget
		}
		if row == nil {
			row = rows[pool]
		}
	}
	mounted := row
	if pool != "" {
		mounted = rows[pool]
	}
	mount := mounted["fsMountpoint"]
	name := filepath.Base(mount)
	if mounted["type"] != "Data" && mounted["type"] != "Cache" || mounted["fsStatus"] != "Mounted" || !poolNamePattern.MatchString(name) || mount != "/mnt/"+name || pool != "" && name != pool || name == "user" || name == "user0" || name == "disks" {
		return id, errTarget
	}
	fs := strings.TrimPrefix(mounted["fsType"], "luks:")
	if fs != "btrfs" && fs != "zfs" {
		return id, errTarget
	}
	// An emhttp entry may outlive its mount. Bind the live mount ID as well
	// as the native filesystem identity and all members into the plan.
	raw, e := n.tool.run(ctx, "/bin/findmnt", "--json", "--mountpoint", mount, "--output", "ID,TARGET,FSTYPE,SOURCE")
	if e != nil {
		return id, e
	}
	var find struct {
		Filesystems []struct {
			ID                     json.RawMessage
			Target, FSType, Source string
		}
	}
	if json.Unmarshal([]byte(raw), &find) != nil || len(find.Filesystems) != 1 {
		return id, errTarget
	}
	m := find.Filesystems[0]
	mid, e := strconv.ParseUint(strings.Trim(string(m.ID), "\""), 10, 64)
	if e != nil || mid == 0 || m.Target != mount || m.FSType != fs {
		return id, errTarget
	}
	var uuid string
	var devices []string
	if fs == "btrfs" {
		if !strings.HasPrefix(m.Source, "/dev/") {
			return id, errTarget
		}
		raw, e = n.tool.run(ctx, btrfsProgram, "filesystem", "show", "--raw", mount)
		if e != nil {
			return id, e
		}
		uu := poolFSID.FindAllStringSubmatch(raw, -1)
		count := btrfsDeviceCount.FindStringSubmatch(raw)
		if len(uu) != 1 || len(count) != 2 {
			return id, errTarget
		}
		uuid = strings.ToLower(uu[0][1])
		for l := range strings.SplitSeq(raw, "\n") {
			f := strings.Fields(l)
			if len(f) > 2 && f[0] == "devid" && f[len(f)-2] == "path" {
				devices = append(devices, f[len(f)-1])
			}
		}
		if count[1] != strconv.Itoa(len(devices)) {
			return id, errTarget
		}
	} else {
		if m.Source != name {
			return id, errTarget
		}
		uuid, e = n.tool.run(ctx, zpoolProgram, "get", "-Hp", "-o", "value", "guid", name)
		if guid, parseErr := strconv.ParseUint(uuid, 10, 64); e != nil || parseErr != nil || guid == 0 {
			return id, errTarget
		}
		raw, e = n.tool.run(ctx, zpoolProgram, "status", "-LP", name)
		if e != nil {
			return id, e
		}
		// Every leaf must resolve to a local device. Do not count aggregate
		// mirror/raidz entries as member disks, or omit missing/offline leaves.
		_, table, ok := strings.Cut(raw, "config:")
		if !ok {
			return id, errTarget
		}
		table, _, ok = strings.Cut(table, "errors:")
		if !ok {
			return id, errTarget
		}
		for line := range strings.SplitSeq(table, "\n") {
			f := strings.Fields(line)
			if len(f) < 2 || f[0] == "NAME" || f[0] == name {
				continue
			}
			if strings.HasPrefix(f[0], "/dev/") {
				devices = append(devices, f[0])
				continue
			}
			if !strings.HasPrefix(f[0], "mirror-") && !strings.HasPrefix(f[0], "raidz") && !strings.HasPrefix(f[0], "draid") {
				return id, errTarget
			}
		}
	}
	slices.Sort(devices)
	if len(devices) == 0 || len(slices.Compact(slices.Clone(devices))) != len(devices) || len(devices) > 1 && pool == "" {
		return id, errTarget
	}
	for _, device := range devices {
		if !strings.HasPrefix(device, "/dev/") || filepath.Clean(device) != device {
			return id, errTarget
		}
	}
	// Bind the stable serials of every actual leaf. A recycled /dev/sdX
	// name is not sufficient evidence that the same pool is still present.
	var members []string
	for _, device := range devices {
		var ids []string
		if mounted["type"] == "Data" && mdPoolSlot.MatchString(name) {
			md := "/dev/md" + strings.TrimPrefix(name, "disk")
			if device == md || device == md+"p1" {
				ids = append(ids, mounted["id"])
			}
		}
		if len(ids) == 0 {
			ancestors, err := n.tool.run(ctx, "/bin/lsblk", "-s", "-n", "-r", "-o", "KNAME", device)
			if err != nil {
				return id, errTarget
			}
			for _, dev := range strings.Fields(ancestors) {
				if mounted["type"] == "Data" && mdPoolSlot.MatchString(name) {
					slot := "md" + strings.TrimPrefix(name, "disk")
					if dev == slot || dev == slot+"p1" {
						ids = append(ids, mounted["id"])
					}
				}
				for _, record := range rows {
					if record["device"] == dev && safe(record["id"]) {
						ids = append(ids, record["id"])
					}
				}
			}
		}
		slices.Sort(ids)
		ids = slices.Compact(ids)
		if len(ids) != 1 || !safe(ids[0]) {
			return id, errTarget
		}
		members = append(members, ids[0])
	}
	if diskID != "" && !slices.Contains(members, diskID) {
		return id, errTarget
	}

	return poolIdentity{FS: fs, Name: name, Mount: mount, FSID: uuid, Generation: storageDigest([]any{fs, name, mid, uuid, devices, members, diskID, row["device"], mounted["id"]}), Members: members}, nil
}
