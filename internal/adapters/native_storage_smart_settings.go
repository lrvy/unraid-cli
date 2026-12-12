package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
)

func diskNumber(s string, max int) bool {
	v, err := strconv.Atoi(s)
	return err == nil && v >= 0 && v <= max && strconv.Itoa(v) == s
}
func diskAttributeList(s, delimiter string) bool {
	seen := map[string]bool{}
	for _, p := range strings.Split(s, delimiter) {
		if !diskNumber(p, 255) || p == "0" || seen[p] {
			return false
		}
		seen[p] = true
	}
	return true
}
func smartPort(s string) bool {
	if slices.Contains([]string{"auto", "x", "p"}, s) {
		return true
	}
	if strings.HasPrefix(s, "0x") {
		_, err := strconv.ParseUint(s[2:], 16, 32)
		return err == nil && len(s) <= 10
	}
	v, err := strconv.ParseUint(s, 10, 32)
	return err == nil && strconv.FormatUint(v, 10) == s
}

// Replace or clear individual keys without regenerating another disk's
// section. Empty request values mean "use the native default".
func diskINIChanges(raw []byte, section string, changes map[string]string) ([]byte, error) {
	lines := strings.SplitAfter(string(raw), "\n")
	seen := map[string]bool{}
	visited := false
	active := section == ""
	found := active
	var out strings.Builder
	insert := func() {
		if visited {
			return
		}
		visited = true
		for _, k := range slices.Sorted(maps.Keys(changes)) {
			v := changes[k]
			if !seen[k] && v != "" {
				if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
					out.WriteByte('\n')
				}
				out.WriteString(k + "=\"" + v + "\"\n")
			}
		}
	}
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			if active {
				insert()
			}
			active = strings.Trim(t, "[]\"") == section
			if active && found {
				return nil, errTarget
			}
			if active {
				found = true
			}
			out.WriteString(line)
			continue
		}
		if active {
			k, _, ok := strings.Cut(t, "=")
			k = strings.TrimSpace(k)
			if v, match := changes[k]; match && ok {
				if seen[k] {
					return nil, errTarget
				}
				seen[k] = true
				if v != "" {
					out.WriteString(k + "=\"" + v + "\"\n")
				}
				continue
			}
		}
		out.WriteString(line)
	}
	if active {
		insert()
	} else if !found {
		keep := false
		for _, v := range changes {
			if v != "" {
				keep = true
				break
			}
		}
		if keep {
			if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
				out.WriteByte('\n')
			}
			out.WriteString("[" + section + "]\n")
			insert()
		}
	}
	return []byte(out.String()), nil
}
func validateSmartSetting(k, v string, perDisk bool) bool {
	switch k {
	case "smSelect":
		return slices.Contains([]string{"", "0", "1"}, v)
	case "smLevel":
		return slices.Contains([]string{"", "1.00", "1.05", "1.10", "1.15", "1.20", "1.25", "1.50"}, v)
	case "smType":
		return v == "" || perDisk && v == " " || strings.HasPrefix(v, "-d ") && slices.Contains(smartTypeNames, strings.TrimPrefix(v, "-d "))
	case "smEvents":
		return v == "" || diskAttributeList(v, "|")
	case "smCustom":
		return v == "" || diskAttributeList(v, ",")
	case "smPort1", "smPort2", "smPort3":
		return perDisk && (v == "" || smartPort(v))
	case "smGlue":
		return perDisk && (v == "" || v == "," || v == "/")
	case "smDevice":
		return perDisk && (v == "" || smartDev.MatchString(v))
	case "hotTemp", "maxTemp":
		return perDisk && (v == "" || diskNumber(v, 300))
	}
	return false
}

// The UI form stores custom attributes for display but monitor reads smEvents.
// Keep the two representations in sync when either one changes.
func normalizeSMARTEvents(changes, current map[string]string) {
	events, explicitEvents := changes["smEvents"]
	custom, explicitCustom := changes["smCustom"]
	if !explicitEvents && !explicitCustom {
		return
	}
	if explicitEvents && events == "" && !explicitCustom {
		changes["smCustom"] = ""
		return
	}
	const defaults = "5|187|197|198|199"
	if !explicitEvents {
		events = current["smEvents"]
	}
	if events == "" {
		events = defaults
	}
	selectable := []string{"5", "187", "188", "197", "198", "199"}
	var combined, extra []string
	for _, e := range strings.Split(events, "|") {
		if !slices.Contains(selectable, e) {
			if explicitCustom && !explicitEvents {
				continue
			}
			if !slices.Contains(extra, e) {
				extra = append(extra, e)
			}
		}
		if !slices.Contains(combined, e) {
			combined = append(combined, e)
		}
	}
	if explicitCustom && custom != "" {
		for _, e := range strings.Split(custom, ",") {
			if !slices.Contains(combined, e) {
				combined = append(combined, e)
			}
			if !slices.Contains(extra, e) {
				extra = append(extra, e)
			}
		}
	}
	changes["smCustom"] = strings.Join(extra, ",")
	changes["smEvents"] = strings.Join(combined, "|")
	if changes["smEvents"] == defaults {
		changes["smEvents"] = ""
	}
}
func (n NativeStorage) planSMARTSettings(ctx context.Context, key string, v map[string]string) (diskAdminOp, error) {
	perDisk := key != "host"
	section := ""
	cfg := smartAll
	var disk map[string]string
	var err error
	if perDisk {
		id, ok := strings.CutPrefix(key, "disk:")
		if !ok || !safe(id) {
			return diskAdminOp{}, errTarget
		}
		section = id
		cfg = smartOne
		disk, err = n.smartDisk(id)
		if err != nil {
			return diskAdminOp{}, err
		}
	}
	if len(v) == 0 {
		return diskAdminOp{}, errTarget
	}
	for k, val := range v {
		if !validateSmartSetting(k, val, perDisk) {
			return diskAdminOp{}, errTarget
		}
	}
	original, err := readPowerFile(n.adminPath(cfg), true)
	if err != nil {
		return diskAdminOp{}, err
	}
	changes := maps.Clone(v)
	if !perDisk && changes["smSelect"] == "0" {
		changes["smSelect"] = ""
	}
	if changes["smLevel"] == "1.00" {
		changes["smLevel"] = ""
	}
	defaults := map[string]string{}
	defaultHash := ""
	if perDisk {
		all, e := readPowerFile(n.adminPath(smartAll), true)
		if e != nil {
			return diskAdminOp{}, e
		}
		defaults = parseINI(string(all.bytes))[""]
		defaultHash = hash(string(all.bytes))
	}
	current := maps.Clone(defaults)
	maps.Copy(current, parseINI(string(original.bytes))[section])
	normalizeSMARTEvents(changes, current)
	for _, k := range []string{"smEvents", "smCustom"} {
		if val, ok := changes[k]; ok && !validateSmartSetting(k, val, perDisk) {
			return diskAdminOp{}, errTarget
		}
	}
	if kind, ok := changes["smType"]; ok && !perDisk {
		idx := slices.Index(smartTypeNames, strings.TrimPrefix(kind, "-d "))
		if idx < 0 {
			changes["smIndex"] = ""
		} else {
			changes["smIndex"] = strconv.Itoa(idx + 1)
		}
	}
	next, err := diskINIChanges(original.bytes, section, changes)
	if err != nil {
		return diskAdminOp{}, err
	}
	newVals := parseINI(string(next))[section]
	if low, high := newVals["hotTemp"], newVals["maxTemp"]; low != "" && high != "" {
		l, _ := strconv.Atoi(low)
		h, _ := strconv.Atoi(high)
		if l > 0 && h > 0 && h < l {
			return diskAdminOp{}, errors.New("critical temperature is below warning temperature")
		}
	}
	if perDisk {
		routeChange := false
		for key := range changes {
			if key == "smType" || key == "smGlue" || key == "smDevice" || strings.HasPrefix(key, "smPort") {
				routeChange = true
			}
		}
		if routeChange {
			merged := maps.Clone(defaults)
			maps.Copy(merged, disk)
			maps.Copy(merged, newVals)
			route, err := smartDeviceArgs(disk, merged)
			if err != nil {
				return diskAdminOp{}, err
			}
			raw, err := n.tool.run(ctx, nativeSmartctl, append([]string{"-j", "-i"}, route...)...)
			var doc smartDocument
			if !smartAllowedExit(err) || json.Unmarshal([]byte(raw), &doc) != nil || !smartSerialMatches(disk, doc.Serial) {
				return diskAdminOp{}, errors.New("proposed SMART route cannot identify the authorized disk")
			}
		}
	}
	return diskAdminOp{[]any{key, disk["device"], hash(string(original.bytes)), original.exists, defaultHash}, func(context.Context) (Reference, error) {
		if perDisk {
			after, e := n.smartDisk(section)
			if e != nil || after["device"] != disk["device"] {
				return Reference{}, ErrNotApplied
			}
		}
		if len(next) != 0 || original.exists {
			if err := original.write(next); err != nil {
				return Reference{}, err
			}
		}
		saved, e := readPowerFile(n.adminPath(cfg), true)
		if e != nil {
			return Reference{}, e
		}
		actual := parseINI(string(saved.bytes))[section]
		observed := map[string]string{}
		for k, want := range changes {
			if actual[k] != want {
				return Reference{}, errors.New("SMART setting read-back differs")
			}
			observed[k] = actual[k]
		}
		return Reference{Ref: hash(string(saved.bytes)), Values: observed}, nil
	}}, nil
}
