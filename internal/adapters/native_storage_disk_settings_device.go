package adapters

import (
	"context"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

const perDiskSettings = "storage.disk.settings.update"

var deviceSettingsFields = []string{"comment", "spinupGroup", "spindownDelay", "fsType", "fsProfile", "fsWidth", "compression", "autotrim", "shareEnabled", "shareFloor", "warning", "critical"}

func diskSettingsKeys(in map[string]any) ([]string, error) {
	a, ok := catalog.Find("storage.disk.settings", perDiskSettings)
	if !ok {
		return nil, errTarget
	}
	return a.Targets(in)
}

type deviceSettingsSnapshot struct {
	row, array  map[string]string
	members     map[string]map[string]string
	name, pool  string
	hasSubpools bool
}

var deviceSettingIDFields = []string{"id", "idSb", "name", "type", "idx", "device", "status", "fsStatus", "bootPool", "uuid", "fsUUID", "slots", "fsWidth", "fsGroups", "fsMountpoint", "fsType"}

func (n NativeStorage) deviceSettingsSnapshot(in map[string]any, keys []string) (deviceSettingsSnapshot, error) {
	st := deviceSettingsSnapshot{members: map[string]map[string]string{}}
	var err error
	st.array, err = n.arrayStatus()
	if err != nil || !slices.Contains([]string{"Started", "Stopped"}, st.array["fsState"]) || st.array["mdState"] == "" {
		return st, errTarget
	}
	rows, err := n.diskRecords()
	if err != nil {
		return st, err
	}
	id := in["target"].(string)
	st.row, err = matchDevice(rows, id)
	if err != nil {
		return st, err
	}
	for name, row := range rows {
		if row["id"] == id {
			st.name = name
			break
		}
	}
	kind := st.row["type"]
	if kind != "Cache" && kind != "Data" && kind != "Parity" {
		return st, errTarget
	}
	if kind == "Cache" {
		st.pool = (slotRecord{Type: kind, Name: st.name}).pool()
	}
	requestedPool, _ := in["pool"].(string)
	if st.pool != requestedPool || kind == "Cache" && st.pool == "" {
		return st, errTarget
	}
	idxs, devs, ids := map[string]int{}, map[string]int{}, map[string]int{}
	for name, row := range rows {
		if name != "" {
			idxs[row["idx"]]++
			devs[row["device"]]++
			ids[row["id"]]++
		}
	}
	actual := []string{}
	if st.pool != "" {
		actual = append(actual, "pool:"+st.pool)
	}
	for name, row := range rows {
		if name == "" {
			continue
		}
		idx, dev := row["idx"], row["device"]
		s := slotRecord{Type: row["type"], Name: name, Boot: row["bootPool"]}
		if name != st.name && (st.pool == "" || s.pool() != st.pool) {
			continue
		}
		// emcmd addresses the native slot index. Check each affected slot
		// against the complete inventory before accepting its identifier.
		if !diskNumber(idx, 65535) || idxs[idx] != 1 || dev != "" && devs[dev] != 1 {
			return st, errTarget
		}
		if s.protected() || row["name"] != "" && row["name"] != name || row["idSb"] != "" && row["idSb"] != row["id"] {
			return st, errTarget
		}
		if strings.Contains(name, "~") {
			st.hasSubpools = true
		}
		if row["id"] != "" {
			if ids[row["id"]] != 1 || !safe(row["id"]) || !safe(dev) {
				return st, errTarget
			}
			actual = append(actual, "disk:"+row["id"])
		} else if dev != "" {
			return st, errTarget
		}
		st.members[name] = selected(row, deviceSettingIDFields...).Values
	}
	slices.Sort(actual)
	if !slices.Equal(actual, keys) || st.row["idx"] == "" {
		return st, errTarget
	}
	return st, nil
}

func (st deviceSettingsSnapshot) identity() string {
	return storageDigest([]any{st.members, selected(st.array, "fsState", "mdState", "startMode", "spinupGroups"), st.name, st.pool})
}

func validDiskText(s string) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= 256 && strings.IndexFunc(s, unicode.IsControl) < 0
}
func poolProfile(fs, profile, width string, slots int, sub string) bool {
	if fs == "auto" {
		return profile == "" && width == ""
	}
	if slots < 1 {
		return false
	}
	n, err := strconv.Atoi(width)
	if err != nil || strconv.Itoa(n) != width || n < 1 || n > slots {
		return false
	}
	switch fs {
	case "btrfs":
		minimum, ok := map[string]int{"single": 1, "raid0": 2, "raid1": 2, "raid1c3": 3, "raid1c4": 4, "raid10": 4, "raid5": 3, "raid6": 4}[profile]
		return ok && slots >= minimum && n == slots
	case "zfs":
		if profile == "" {
			return n == 1
		}
		if sub == "cache" || sub == "spares" || slots%n != 0 {
			return false
		}
		if profile == "mirror" {
			return n >= 2 && n <= 4
		}
		minimum, ok := map[string]int{"raidz1": 2, "raidz2": 3, "raidz3": 4}[profile]
		return sub == "" && ok && n >= minimum
	default:
		return slots == 1 && profile == "" && n == 1
	}
}

// DeviceInfo.page selects a new pool layout when the filesystem selector changes.
func poolSettingDefaults(st deviceSettingsSnapshot, values map[string]string) {
	fs, changing := values["fsType"]
	if !changing || fs == st.row["fsType"] || st.pool == "" {
		return
	}
	slots, err := strconv.Atoi(st.row["slots"])
	if err != nil || slots < 1 {
		return
	}
	profile, supplied := values["fsProfile"]
	width := ""
	switch strings.TrimPrefix(fs, "luks:") {
	case "btrfs":
		if !supplied {
			profile = "single"
			if slots > 1 {
				profile = "raid1"
			}
		}
		width = strconv.Itoa(slots)
	case "zfs":
		if !supplied {
			switch {
			case slots >= 9:
				profile = "raidz2"
			case slots >= 3:
				profile = "raidz1"
			case slots == 2:
				profile = "mirror"
			}
		}
		switch profile {
		case "":
			width = "1"
		case "mirror":
			for size := 2; size <= 4; size++ {
				if slots%size == 0 {
					width = strconv.Itoa(size)
					break
				}
			}
		default:
			width = strconv.Itoa(slots)
		}
	case "auto":
	default:
		width = "1"
	}
	values["fsProfile"] = profile
	if _, ok := values["fsWidth"]; !ok {
		values["fsWidth"] = width
	}
}

func (n NativeStorage) diskSettingsUnmounted(st deviceSettingsSnapshot) bool {
	// emhttp supplies the filesystem status. Cross-check Linux mountinfo for
	// mounted array paths, pools and disk partitions before changing FS policy.
	raw, err := file(n.adminPath("/proc/self/mountinfo"))
	if err != nil || raw == "" {
		return false
	}
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\134`, "\\")
	for _, row := range st.members {
		state := strings.ToLower(row["fsStatus"])
		if state == "mounted" || strings.Contains(state, "mounting") {
			return false
		}
		dev := row["device"]
		md := "md" + row["idx"]
		match := regexp.MustCompile(`^(?:/dev/|/dev/mapper/)(?:` + regexp.QuoteMeta(md) + `|` + regexp.QuoteMeta(dev) + `)(?:p?[0-9]+)?$`)
		for _, ln := range strings.Split(raw, "\n") {
			before, after, ok := strings.Cut(ln, " - ")
			left, right := strings.Fields(before), strings.Fields(after)
			if !ok || len(left) < 6 || len(right) < 3 {
				return false
			}
			dst, src := r.Replace(left[4]), r.Replace(right[1])
			root := st.name
			if st.pool != "" {
				root = st.pool
			}
			mount := "/mnt/" + root
			mountedPath := dst == mount || strings.HasPrefix(dst, mount+"/") || (row["fsMountpoint"] != "" && row["fsMountpoint"] == dst)
			mountedDevice := dev != "" && match.MatchString(src)
			zfsDataset := right[0] == "zfs" && (src == root || strings.HasPrefix(src, root+"/"))
			if mountedPath || mountedDevice || zfsDataset {
				return false
			}
		}
	}
	return true
}

func (n NativeStorage) checkDeviceSettings(st deviceSettingsSnapshot, v map[string]string) error {
	row := st.row
	stopped := st.array["fsState"] == "Stopped"
	_, hasFS := row["fsType"]
	poolHead := st.pool != "" && strings.TrimRight(st.name, "0123456789") == st.name
	sub := ""
	if _, s, ok := strings.Cut(st.name, "~"); ok {
		sub = s
	}
	fs := strings.TrimPrefix(row["fsType"], "luks:")
	if t, ok := v["fsType"]; ok {
		fs = strings.TrimPrefix(t, "luks:")
	}
	slots := 1
	if s := row["slots"]; s != "" {
		if !diskNumber(s, 65535) || s == "0" {
			return errTarget
		}
		slots, _ = strconv.Atoi(s)
	}
	fields := maps.Clone(row)
	maps.Copy(fields, v)
	needsUnmounted := false
	for k, s := range v {
		switch k {
		case "comment":
			if !hasFS || !validDiskText(s) {
				return errTarget
			}
		case "spinupGroup":
			if st.pool != "" || st.array["spinupGroups"] != "yes" || !validDiskText(s) {
				return errTarget
			}
		case "spindownDelay":
			if st.pool != "" && !poolHead || s != "-1" && !validGlobalDiskField("spindownDelay", s) {
				return errTarget
			}
		case "warning", "critical":
			if !hasFS || s != "" && !diskNumber(s, 100) {
				return errTarget
			}
		case "shareEnabled", "shareFloor":
			if !poolHead || sub != "" || !stopped || k == "shareEnabled" && s != "yes" && s != "no" {
				return errTarget
			}
			if k == "shareFloor" {
				floor, e := strconv.ParseUint(s, 10, 63)
				if st.array["mdState"] == "STARTED" || e != nil || strconv.FormatUint(floor, 10) != s || len(s) > 16 {
					return errTarget
				}
			}
		case "fsType", "fsProfile", "fsWidth", "compression", "autotrim":
			needsUnmounted = true
			if row["type"] == "Parity" || st.pool != "" && !poolHead || !hasFS && sub == "" || row["fsType"] == "0" {
				return errTarget
			}
			if k == "compression" || k == "autotrim" {
				if s != "on" && s != "off" || sub != "" || k == "compression" && fs != "zfs" && fs != "btrfs" || k == "autotrim" && (st.pool == "" || fs == "auto" || fs == "") {
					return errTarget
				}
				continue
			}
			groups, hasGroups := row["fsGroups"]
			if !stopped || sub == "" && (st.hasSubpools || row["uuid"] != "" && slots != 1) || sub != "" && (k == "fsType" || !hasGroups || groups != "" && groups != "0") {
				return errTarget
			}
			if k == "fsType" {
				ok := slices.Contains([]string{"auto", "btrfs", "zfs", "luks:btrfs", "luks:zfs"}, s) || slots == 1 && slices.Contains([]string{"xfs", "ext4", "luks:xfs", "luks:ext4", "ntfs", "exfat"}, s)
				if !ok {
					return errTarget
				}
			}
		default:
			return errTarget
		}
	}
	if needsUnmounted && !n.diskSettingsUnmounted(st) {
		return errTarget
	}
	if sub != "" {
		fs = "zfs"
	}
	_, p := v["fsProfile"]
	_, w := v["fsWidth"]
	if p || w {
		count := slots
		if a, e := strconv.ParseUint(row["fsWidth"], 10, 16); e == nil && a > 0 {
			if b, e := strconv.ParseUint(row["fsGroups"], 10, 16); e == nil && b > 0 {
				if a*b > 65535 {
					return errTarget
				}
				count = int(a * b)
			}
		}
		if !poolProfile(fs, fields["fsProfile"], fields["fsWidth"], count, sub) {
			return errTarget
		}
	}
	lo, _ := strconv.Atoi(fields["warning"])
	hi, _ := strconv.Atoi(fields["critical"])
	if hi > 0 && lo > hi {
		return errTarget
	}
	return nil
}

func (n NativeStorage) planDeviceSettings(key string, in map[string]any) (diskAdminOp, error) {
	keys, err := diskSettingsKeys(in)
	if err != nil || !slices.Contains(keys, key) {
		return diskAdminOp{}, errTarget
	}
	values := map[string]string{}
	for k, item := range in {
		if k == "pool" || k == "members" || k == "target" {
			continue
		}
		v, ok := item.(string)
		if !ok || !slices.Contains(deviceSettingsFields, k) {
			return diskAdminOp{}, errTarget
		}
		values[k] = v
	}
	if len(values) == 0 {
		return diskAdminOp{}, errTarget
	}
	st, err := n.deviceSettingsSnapshot(in, keys)
	if err != nil {
		return diskAdminOp{}, err
	}
	poolSettingDefaults(st, values)
	if err := n.checkDeviceSettings(st, values); err != nil {
		return diskAdminOp{}, err
	}
	identity := st.identity()
	old := selected(st.row, deviceSettingsFields...)
	generation := storageDigest([]any{identity, old})
	return diskAdminOp{generation, func(ctx context.Context) (Reference, error) {
		now, err := n.deviceSettingsSnapshot(in, keys)
		if err != nil || now.identity() != identity || !maps.Equal(selected(now.row, deviceSettingsFields...).Values, old.Values) || n.checkDeviceSettings(now, values) != nil {
			return Reference{}, ErrNotApplied
		}
		q := url.Values{"changeDisk": {"apply"}}
		changed := false
		for k, val := range values {
			q.Set("disk"+strings.ToUpper(k[:1])+k[1:]+"."+st.row["idx"], val)
			if got, ok := now.row[k]; !ok || got != val {
				changed = true
			}
		}
		if changed {
			if _, err := n.tool.run(ctx, emcmd, q.Encode()); err != nil {
				return Reference{}, err
			}
		}
		return waitStorage(ctx, func(context.Context) (Reference, bool) {
			after, e := n.deviceSettingsSnapshot(in, keys)
			if e != nil || after.row["idx"] != st.row["idx"] || after.name != st.name || len(after.members) != len(st.members) {
				return Reference{}, false
			}
			// FS type, width and profile are mutable. Native disk assignments and
			// slot identities must still match the planned collection exactly.
			for name, prev := range st.members {
				a := after.members[name]
				if a == nil || !maps.Equal(selected(prev, "id", "idSb", "device", "idx", "bootPool", "type", "slots", "uuid", "fsUUID").Values, selected(a, "id", "idSb", "device", "idx", "bootPool", "type", "slots", "uuid", "fsUUID").Values) {
					return Reference{}, false
				}
			}
			for k, want := range values {
				got, ok := after.row[k]
				if !ok || got != want {
					return Reference{}, false
				}
			}
			return Reference{Ref: storageDigest([]any{after.identity(), values}), Values: maps.Clone(values)}, true
		})
	}}, nil
}
