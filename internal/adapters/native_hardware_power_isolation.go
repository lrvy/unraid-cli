package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var cpuNumber = regexp.MustCompile(`^(0|[1-9][0-9]{0,4})$`)

func cpuList(input string) ([]int, error) {
	if input == "" {
		return []int{}, nil
	}
	if len(input) > 32768 {
		return nil, errTarget
	}
	used := map[int]bool{}
	for _, span := range strings.Split(input, ",") {
		a, b, hasRange := strings.Cut(span, "-")
		if !hasRange {
			b = a
		}
		if !cpuNumber.MatchString(a) || !cpuNumber.MatchString(b) {
			return nil, errTarget
		}
		low, _ := strconv.Atoi(a)
		high, _ := strconv.Atoi(b)
		if high < low || high > 65535 || high-low > 8191 {
			return nil, errTarget
		}
		for i := low; i <= high; i++ {
			if used[i] || len(used) >= 8192 {
				return nil, errTarget
			}
			used[i] = true
		}
	}
	out := make([]int, 0, len(used))
	for i := range used {
		out = append(out, i)
	}
	slices.Sort(out)
	return out, nil
}
func canonicalCPUs(cpus []int) string {
	spans := []string{}
	for i := 0; i < len(cpus); {
		first := cpus[i]
		last := first
		i++
		for i < len(cpus) && cpus[i] == last+1 {
			last = cpus[i]
			i++
		}
		v := strconv.Itoa(first)
		if last != first {
			v += "-" + strconv.Itoa(last)
		}
		spans = append(spans, v)
	}
	return strings.Join(spans, ",")
}
func (n NativeHardware) desiredCPUs(want string, isolation bool) ([]int, string, error) {
	online, err := file(n.hwPath("/sys/devices/system/cpu/online"))
	if err != nil {
		return nil, "", err
	}
	present, err := cpuList(online)
	if err != nil || len(present) == 0 {
		return nil, "", errTarget
	}
	selected, err := cpuList(want)
	if err != nil {
		return nil, "", err
	}
	if isolation && len(selected) >= len(present) {
		return nil, "", errors.New("isolation must leave an online CPU")
	}
	for _, cpu := range selected {
		if _, ok := slices.BinarySearch(present, cpu); !ok {
			return nil, "", errors.New("requested CPU is offline")
		}
	}
	return selected, canonicalCPUs(present), nil
}

var isoArg = regexp.MustCompile(`(^|[\t ])isolcpus=([^\t \r\n]*)`)

func isolationArg(line string) (string, error) {
	matches := isoArg.FindAllStringSubmatch(line, -1)
	if len(matches) == 0 {
		return "", nil
	}
	if len(matches) != 1 || matches[0][2] == "" {
		return "", errors.New("ambiguous isolation argument")
	}
	cpus, err := cpuList(matches[0][2])
	if err != nil {
		return "", errors.New("existing isolation policy includes unsupported flags")
	}
	return canonicalCPUs(cpus), nil
}

type isolationBoot struct {
	cfg   powerFile
	next  []byte
	saved []string
}

func (n NativeHardware) isolationFile(requested string) (isolationBoot, error) {
	var f powerFile
	var err error
	grub := false
	for _, path := range []string{"/boot/syslinux/syslinux.cfg", "/boot/grub/grub.cfg"} {
		p := n.hwPath(path)
		if _, err = os.Lstat(p); errors.Is(err, os.ErrNotExist) {
			continue
		}
		f, err = readPowerFile(p, false)
		if err != nil {
			return isolationBoot{}, err
		}
		grub = strings.Contains(path, "/grub/")
		break
	}
	if !f.exists {
		return isolationBoot{}, errors.New("supported bootloader configuration unavailable")
	}
	result := isolationBoot{cfg: f}
	lines := strings.Split(string(f.bytes), "\n")
	for i := 0; i < len(lines); {
		fields := strings.Fields(lines[i])
		section := "label"
		if grub {
			section = "menuentry"
		}
		if len(fields) < 2 || !strings.EqualFold(fields[0], section) {
			i++
			continue
		}
		start := i
		i++
		safeMode := false
		kernel := false
		title := strings.ToLower(lines[start])
		if strings.Contains(title, "safe mode") || strings.Contains(title, "safemode") || strings.Contains(title, "memtest") {
			safeMode = true
		}
		var indexes []int
		for ; i < len(lines); i++ {
			row := strings.Fields(lines[i])
			if len(row) == 0 {
				continue
			}
			if strings.EqualFold(row[0], section) {
				break
			}
			if grub && row[0] == "}" {
				i++
				break
			}
			switch strings.ToLower(row[0]) {
			case "linux", "linuxefi":
				if grub && len(row) > 1 && strings.EqualFold(filepath.Base(row[1]), "bzimage") {
					kernel = true
					indexes = append(indexes, i)
				}
			case "kernel":
				if !grub && len(row) == 2 && strings.EqualFold(filepath.Base(row[1]), "bzimage") {
					kernel = true
				}
			case "append":
				if !grub {
					indexes = append(indexes, i)
				}
			}
			if slices.Contains(row, "unraidsafemode") {
				safeMode = true
			}
		}
		if safeMode || !kernel {
			continue
		}
		if len(indexes) != 1 {
			return result, errors.New("ambiguous Unraid boot entry")
		}
		idx := indexes[0]
		line := lines[idx]
		actual, err := isolationArg(line)
		if err != nil {
			return result, err
		}
		result.saved = append(result.saved, actual)
		if actual == requested {
			continue
		}
		// Preserve quotes, whitespace and inline comments in unrelated arguments.
		if strings.Contains(line, "#") || strings.HasSuffix(strings.TrimSpace(line), "\\") {
			return result, errors.New("unsupported boot argument syntax")
		}
		value := ""
		if requested != "" {
			value = " isolcpus=" + requested
		}
		if actual != "" {
			lines[idx] = isoArg.ReplaceAllLiteralString(line, value)
		} else {
			lines[idx] = strings.TrimRight(line, " \t\r") + value
		}
	}
	if len(result.saved) == 0 {
		return result, errors.New("no supported Unraid boot entries")
	}
	result.next = []byte(strings.Join(lines, "\n"))
	return result, nil
}

type isolationState struct {
	boot, live, online, requested, isolated string
	bootcfg                                 isolationBoot
}

func (n NativeHardware) isolationState(want string) (isolationState, error) {
	var s isolationState
	info, err := file(n.hwPath("/var/local/emhttp/var.ini"))
	if err != nil {
		return s, err
	}
	if parseINI(info)[""]["safeMode"] != "no" {
		return s, errors.New("safe mode is enabled or unknown")
	}
	cpus, online, err := n.desiredCPUs(want, true)
	if err != nil {
		return s, err
	}
	s.requested = canonicalCPUs(cpus)
	s.online = online
	s.boot, err = file(n.hwPath("/proc/sys/kernel/random/boot_id"))
	if err != nil || s.boot == "" {
		return s, errTarget
	}
	cmdline, err := file(n.hwPath("/proc/cmdline"))
	if err != nil {
		return s, err
	}
	s.live, err = isolationArg(cmdline)
	if err != nil {
		return s, err
	}
	raw, err := file(n.hwPath("/sys/devices/system/cpu/isolated"))
	if err != nil {
		return s, err
	}
	isolated, err := cpuList(raw)
	if err != nil {
		return s, err
	}
	s.isolated = canonicalCPUs(isolated)
	s.bootcfg, err = n.isolationFile(s.requested)
	return s, err
}
func (s isolationState) evidence() map[string]any {
	return map[string]any{"requested": s.requested, "saved": s.bootcfg.saved, "live": s.live, "kernel_isolated": s.isolated, "boot_id": s.boot, "reboot_required": s.live != s.requested || s.isolated != s.requested}
}
func (n NativeHardware) prepareIsolation(want string) (powerOperation, error) {
	s, err := n.isolationState(want)
	if err != nil {
		return powerOperation{}, err
	}
	return powerOperation{[]any{s.boot, s.live, s.isolated, s.online, hash(string(s.bootcfg.cfg.bytes))}, func(context.Context) (map[string]any, error) {
		if err := s.bootcfg.cfg.write(s.bootcfg.next); err != nil {
			return nil, err
		}
		after, err := n.isolationState(want)
		if err != nil {
			return nil, err
		}
		for _, saved := range after.bootcfg.saved {
			if saved != s.requested {
				return nil, errors.New("boot configuration read-back mismatch")
			}
		}
		return after.evidence(), nil
	}}, nil
}
func (n NativeHardware) VerifyIsolationBoot(ctx context.Context, previousBoot, requested string) (map[string]any, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if previousBoot == "" {
		return nil, false, errTarget
	}
	state, err := n.isolationState(requested)
	if err != nil {
		return nil, false, err
	}
	if state.boot == previousBoot {
		return state.evidence(), false, nil
	}
	for _, saved := range state.bootcfg.saved {
		if saved != state.requested {
			return state.evidence(), false, fmt.Errorf("saved isolation changed after reboot")
		}
	}
	return state.evidence(), state.live == state.requested && state.isolated == state.requested, nil
}
