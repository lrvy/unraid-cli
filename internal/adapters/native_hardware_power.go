package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const (
	hwGovernor         = "hardware.cpu.governor.update"
	hwButton           = "hardware.power.button.update"
	hwIsolation        = "hardware.cpu.isolation.update"
	hwPin              = "hardware.cpu.pinning.update"
	hwUPSConfig        = "hardware.ups.config.update"
	dynamixPowerConfig = "/boot/config/plugins/dynamix/dynamix.cfg"
)

type powerOperation struct {
	state any
	apply func(context.Context) (map[string]any, error)
}

// PowerVersion binds both the relevant native generation and the boot. It also
// validates hardware-dependent input while the request is still a plan.
func (n NativeHardware) PowerVersion(ctx context.Context, action, target string, args map[string]any) (string, error) {
	op, err := n.preparePower(ctx, action, target, args)
	if err != nil {
		return "", errors.Join(ErrNotApplied, err)
	}
	boot, err := file(n.hwPath("/proc/sys/kernel/random/boot_id"))
	if err != nil || boot == "" {
		return "", errors.Join(ErrNotApplied, errTarget)
	}
	data, err := json.Marshal([]any{action, target, boot, op.state})
	if err != nil {
		return "", err
	}
	return disk.Hash(data), nil
}
func (n NativeHardware) UpdatePower(ctx context.Context, action, target string, args map[string]any) (map[string]any, error) {
	if err := authorize(ctx, action, target); err != nil {
		return nil, err
	}
	op, err := n.preparePower(ctx, action, target, args)
	if err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	return op.apply(ctx)
}
func (n NativeHardware) preparePower(ctx context.Context, action, target string, args map[string]any) (powerOperation, error) {
	values := map[string]string{}
	for key, raw := range args {
		if key == "target" {
			continue
		}
		value, ok := raw.(string)
		if !ok {
			return powerOperation{}, errTarget
		}
		values[key] = value
	}
	if action == hwPin {
		return n.preparePin(ctx, target, values)
	}
	if target != "host" {
		return powerOperation{}, errTarget
	}
	switch action {
	case hwUPSConfig:
		return n.prepareUPS(ctx, values)
	case hwIsolation:
		cpus, ok := values["cpus"]
		if !ok || len(values) != 1 {
			return powerOperation{}, errTarget
		}
		return n.prepareIsolation(cpus)
	case hwButton, hwGovernor:
		return n.prepareMode(action, values)
	default:
		return powerOperation{}, errTarget
	}
}

// Configuration changes are checked against the exact observed bytes before
// publication. Read-back uses fresh bytes, including for an idempotent request.
type powerFile struct {
	path   string
	bytes  []byte
	exists bool
	mode   os.FileMode
	uid    int
	gid    int
}

func readPowerFile(path string, optional bool) (powerFile, error) {
	f := powerFile{path: path}
	dir := filepath.Dir(path)
	// Native plugin configuration can be absent on a fresh installation.
	// Check the nearest existing ancestor, including dangling symlinks.
	for {
		entry, err := os.Lstat(dir)
		if err == nil {
			if !entry.IsDir() {
				return f, errTarget
			}
			break
		}
		if !optional || !errors.Is(err, os.ErrNotExist) || filepath.Dir(dir) == dir {
			return f, err
		}
		dir = filepath.Dir(dir)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return f, errTarget
	}
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && optional {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if !st.Mode().IsRegular() {
		return f, errTarget
	}
	meta, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return f, errTarget
	}
	f.exists, f.mode, f.uid, f.gid = true, st.Mode().Perm(), int(meta.Uid), int(meta.Gid)
	f.bytes, err = os.ReadFile(path)
	return f, err
}
func (f powerFile) write(next []byte) error {
	return f.writeWithin(context.Background(), next)
}

// writeWithin is write under a caller-supplied deadline so a fail-safe restore
// still has time to finish after the request context expired.
func (f powerFile) writeWithin(ctx context.Context, next []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := readPowerFile(f.path, !f.exists)
	if err != nil || current.exists != f.exists || current.mode != f.mode || current.uid != f.uid || current.gid != f.gid || !bytes.Equal(current.bytes, f.bytes) {
		return errors.New("native configuration changed")
	}
	if !f.exists {
		err = disk.Write(f.path, next)
	} else if !bytes.Equal(next, f.bytes) {
		err = disk.WriteOwned(f.path, next, f.mode, f.uid, f.gid)
	}
	if err != nil {
		return err
	}
	verified, err := readPowerFile(f.path, false)
	if err != nil || !bytes.Equal(next, verified.bytes) || f.exists && (verified.mode != f.mode || verified.uid != f.uid || verified.gid != f.gid) {
		return errors.New("configuration read-back mismatch")
	}
	return nil
}

func powerSection(data []byte, key, value string) ([]byte, error) {
	// Only change the selected key in the powermode section. A similarly named
	// key in a plugin extension's section belongs to that extension.
	lines := strings.SplitAfter(string(data), "\n")
	const section = "[powermode]"
	start, end, entry := -1, len(lines), -1
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[") {
			if trim == section {
				if start >= 0 {
					return nil, errTarget
				}
				start = i
			} else if start >= 0 && end == len(lines) {
				end = i
			}
		} else if start >= 0 && i < end {
			k, _, ok := strings.Cut(trim, "=")
			if ok && strings.TrimSpace(k) == key {
				if entry >= 0 {
					return nil, errTarget
				}
				entry = i
			}
		}
	}
	setting := fmt.Sprintf("%s=\"%s\"\n", key, value)
	if entry >= 0 {
		lines[entry] = setting
		return []byte(strings.Join(lines, "")), nil
	}
	if start < 0 {
		return []byte(strings.TrimRight(string(data), "\n") + "\n" + section + "\n" + setting), nil
	}
	prefix := strings.TrimRight(strings.Join(lines[:end], ""), "\n") + "\n"
	return []byte(prefix + setting + strings.Join(lines[end:], "")), nil
}
func (n NativeHardware) governors(want string) (map[string]string, error) {
	paths, err := filepath.Glob(n.hwPath("/sys/devices/system/cpu/cpu[0-9]*/cpufreq/scaling_governor"))
	if err != nil || len(paths) == 0 {
		return nil, errors.New("CPU frequency governors unavailable")
	}
	out := map[string]string{}
	for _, p := range paths {
		allowed, err := file(filepath.Join(filepath.Dir(p), "scaling_available_governors"))
		if err != nil || !slices.Contains(strings.Fields(allowed), want) {
			return nil, errors.New("governor unavailable on a CPU")
		}
		current, err := file(p)
		if err != nil || current == "" {
			return nil, errTarget
		}
		out[filepath.Base(filepath.Dir(filepath.Dir(p)))] = current
	}
	return out, nil
}

// Unraid's ACPI handler reads the first column-zero, quoted powerbutton
// value anywhere in this file. The WebUI writes the powermode section.
var acpiButtonSetting = regexp.MustCompile(`(?m)^powerbutton="([^"\n]+)`)

func (n NativeHardware) prepareMode(action string, args map[string]string) (powerOperation, error) {
	key, value := "powerbutton", args["behavior"]
	allowed := []string{"shutdown", "reboot", "ignore"}
	var old map[string]string
	if action == hwGovernor {
		key, value = "powermode", args["governor"]
		allowed = []string{"powersave", "ondemand", "balance_power", "performance"}
	}
	if len(args) != 1 || !slices.Contains(allowed, value) {
		return powerOperation{}, errTarget
	}
	cfg, err := readPowerFile(n.hwPath(dynamixPowerConfig), true)
	if err != nil {
		return powerOperation{}, err
	}
	next, err := powerSection(cfg.bytes, key, value)
	if err != nil {
		return powerOperation{}, err
	}
	if action == hwButton {
		selected := acpiButtonSetting.FindSubmatch(next)
		if bytes.IndexByte(next, 0) >= 0 || len(selected) != 2 || string(selected[1]) != value {
			return powerOperation{}, errTarget
		}
		// powerFile.write reads back exactly these bytes before reporting saved.
	}
	if action == hwGovernor {
		old, err = n.governors(value)
		if err != nil {
			return powerOperation{}, err
		}
	}
	return powerOperation{[]any{disk.Hash(cfg.bytes), old}, func(ctx context.Context) (map[string]any, error) {
		if err := cfg.write(next); err != nil {
			return nil, err
		}
		evidence := map[string]any{"saved": value}
		if action == hwGovernor {
			if _, err := n.tool.run(ctx, "/usr/local/emhttp/webGui/scripts/powermode", value); err != nil {
				return nil, err
			}
			live, err := n.governors(value)
			if err != nil {
				return nil, err
			}
			if len(live) != len(old) {
				return nil, errors.New("CPU policy set changed")
			}
			for cpu, current := range live {
				if _, ok := old[cpu]; !ok || current != value {
					return nil, errors.New("CPU governor read-back mismatch")
				}
			}
			evidence["live"] = live
		}
		return evidence, nil
	}}, nil
}
