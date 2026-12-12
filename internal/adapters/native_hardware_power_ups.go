package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	upsDir      = "/usr/local/emhttp/plugins/dynamix.apcupsd"
	upsConfig   = "/boot/config/plugins/dynamix.apcupsd/dynamix.apcupsd.cfg"
	upsRuntime  = "/etc/apcupsd/apcupsd.conf"
	upsApplyPHP = `$_POST = json_decode($argv[1], true, 16, JSON_THROW_ON_ERROR); $default = []; require '/usr/local/emhttp/plugins/dynamix.apcupsd/include/update.apcupsd.php';`
)

var upsFields = map[string]string{"service": "SERVICE", "cable": "UPSCABLE", "custom_cable": "CUSTOMUPSCABLE", "type": "UPSTYPE", "device": "DEVICE", "capacity": "OVERRIDE_UPS_CAPACITY", "battery_level": "BATTERYLEVEL", "minutes": "MINUTES", "timeout": "TIMEOUT", "kill_ups": "KILLUPS"}
var upsDevice = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9.-]{0,190}(:[0-9]{1,5})?|/dev/(tty[A-Za-z0-9_-]+|usb/hiddev[0-9]+))?$`)
var upsCable = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,39}$`)

func validateUPS(cfg map[string]string) error {
	for key, options := range map[string][]string{"SERVICE": {"disable", "enable"}, "UPSCABLE": {"usb", "simple", "smart", "ether", "custom"}, "UPSTYPE": {"usb", "apcsmart", "net", "snmp", "dumb", "pcnet", "modbus"}, "KILLUPS": {"yes", "no"}} {
		if !slices.Contains(options, cfg[key]) {
			return errTarget
		}
	}
	if (cfg["UPSCABLE"] == "custom") != (cfg["CUSTOMUPSCABLE"] != "") || cfg["CUSTOMUPSCABLE"] != "" && !upsCable.MatchString(cfg["CUSTOMUPSCABLE"]) {
		return errTarget
	}
	if len(cfg["DEVICE"]) > 200 || !upsDevice.MatchString(cfg["DEVICE"]) || cfg["UPSTYPE"] == "usb" && cfg["DEVICE"] != "" {
		return errTarget
	}
	for key, max := range map[string]int{"BATTERYLEVEL": 100, "MINUTES": 999, "TIMEOUT": 9999, "OVERRIDE_UPS_CAPACITY": 99999} {
		raw := cfg[key]
		if key == "OVERRIDE_UPS_CAPACITY" && raw == "" {
			continue
		}
		i, err := strconv.Atoi(raw)
		if err != nil || i < 0 || i > max || strconv.Itoa(i) != raw {
			return errTarget
		}
	}
	return nil
}
func (n NativeHardware) apcProcess() (string, error) {
	value, err := file(n.hwPath("/var/run/apcupsd.pid"))
	if errors.Is(err, os.ErrNotExist) {
		entries, e := os.ReadDir(n.hwPath("/proc"))
		if e != nil {
			return "", e
		}
		for _, entry := range entries {
			if _, e := strconv.ParseUint(entry.Name(), 10, 32); e != nil {
				continue
			}
			comm, e := file(n.hwPath("/proc/" + entry.Name() + "/comm"))
			if errors.Is(e, os.ErrNotExist) {
				continue
			}
			if e != nil {
				return "", e
			}
			if comm == "apcupsd" {
				// An exited daemon can remain in procfs until its parent reaps it.
				stat, err := file(n.hwPath("/proc/" + entry.Name() + "/stat"))
				end := strings.LastIndex(stat, ") ")
				if err == nil && end >= 0 && (strings.HasPrefix(stat[end+2:], "Z ") || strings.HasPrefix(stat[end+2:], "X ")) {
					continue
				}
				return "", errors.New("active APC daemon has no PID file")
			}
		}
		return "", nil
	}
	if err != nil {
		return "", err
	}
	pid, err := strconv.Atoi(value)
	if err != nil || pid <= 1 || strconv.Itoa(pid) != value {
		return "", errTarget
	}
	comm, err := file(n.hwPath("/proc/" + value + "/comm"))
	if err != nil || comm != "apcupsd" {
		return "", errors.New("APC daemon PID is stale or belongs to a different process")
	}
	return value, nil
}

// APC settings belong to the built-in apcupsd plugin. Its daemon and live UPS
// readings are independent of the optional NUT service.
func (n NativeHardware) prepareUPS(ctx context.Context, changes map[string]string) (powerOperation, error) {
	if len(changes) == 0 {
		return powerOperation{}, errTarget
	}
	defaults, err := file(n.hwPath(upsDir + "/default.cfg"))
	if err != nil {
		return powerOperation{}, err
	}
	f, err := readPowerFile(n.hwPath(upsConfig), true)
	if err != nil {
		return powerOperation{}, err
	}
	cfg := parseINI(defaults)[""]
	maps.Copy(cfg, parseINI(string(f.bytes))[""])
	// Send only known keys to the stock include.
	effective := map[string]string{}
	for _, field := range upsFields {
		effective[field] = cfg[field]
	}
	for k, v := range changes {
		field, ok := upsFields[k]
		if !ok {
			return powerOperation{}, errTarget
		}
		effective[field] = v
	}
	if err = validateUPS(effective); err != nil {
		return powerOperation{}, err
	}
	pid, err := n.apcProcess()
	if err != nil {
		return powerOperation{}, err
	}
	runtime, err := file(n.hwPath(upsRuntime))
	if err != nil {
		return powerOperation{}, err
	}
	shutdown, err := file(n.hwPath("/etc/rc.d/rc.6"))
	if err != nil {
		return powerOperation{}, err
	}
	if !strings.Contains(shutdown, "/sbin/poweroff") {
		return powerOperation{}, errors.New("shutdown hook unavailable")
	}
	// Preserve unrelated configuration. The value grammar has already been
	// checked, including DEVICE's optional host:port form.
	lines := strings.Split(strings.TrimSuffix(string(f.bytes), "\n"), "\n")
	seen := map[string]bool{}
	for i, line := range lines {
		key, _, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		val, known := effective[key]
		if !ok || !known {
			continue
		}
		if seen[key] {
			return powerOperation{}, errTarget
		}
		seen[key] = true
		lines[i] = key + "=\"" + val + "\""
	}
	for _, key := range slices.Sorted(maps.Keys(effective)) {
		if !seen[key] {
			lines = append(lines, key+"=\""+effective[key]+"\"")
		}
	}
	next := []byte(strings.Join(lines, "\n") + "\n")
	return powerOperation{[]any{hash(defaults), hash(string(f.bytes)), hash(runtime), hash(shutdown), pid}, func(ctx context.Context) (map[string]any, error) {
		if f.exists && string(next) == string(f.bytes) {
			if evidence, e := n.apcEvidence(ctx, effective); e == nil {
				return evidence, nil
			}
		}
		if err := f.write(next); err != nil {
			return nil, err
		}
		data, err := json.Marshal(effective)
		if err != nil {
			return nil, err
		}
		if _, err = n.tool.run(ctx, "/usr/bin/php", "-d", "short_open_tag=1", "-r", upsApplyPHP, "--", string(data)); err != nil {
			return nil, err
		}
		// The stock rc script can return before the daemon has published its PID
		// or completed its first exchange with the UPS. Retry only observation.
		settle, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		tick := time.NewTicker(150 * time.Millisecond)
		defer tick.Stop()
		for {
			evidence, err := n.apcEvidence(settle, effective)
			if err == nil {
				return evidence, nil
			}
			select {
			case <-settle.Done():
				return nil, errors.Join(err, settle.Err())
			case <-tick.C:
			}
		}
	}}, nil
}
func (n NativeHardware) apcEvidence(ctx context.Context, want map[string]string) (map[string]any, error) {
	saved, err := file(n.hwPath(upsConfig))
	if err != nil {
		return nil, err
	}
	values := parseINI(saved)[""]
	for k, v := range want {
		actual, ok := values[k]
		if !ok || actual != v {
			return nil, errors.New("APC persistent settings differ")
		}
	}
	data, err := file(n.hwPath(upsRuntime))
	if err != nil {
		return nil, err
	}
	expected := map[string]string{"NISIP": "0.0.0.0", "UPSTYPE": want["UPSTYPE"], "UPSCABLE": want["UPSCABLE"], "BATTERYLEVEL": want["BATTERYLEVEL"], "MINUTES": want["MINUTES"], "TIMEOUT": want["TIMEOUT"], "DEVICE": want["DEVICE"]}
	if want["UPSCABLE"] == "custom" {
		expected["UPSCABLE"] = want["CUSTOMUPSCABLE"]
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(data, "\n") {
		parts := strings.Fields(line)
		if len(parts) == 0 {
			continue
		}
		if val, ok := expected[parts[0]]; ok {
			if seen[parts[0]] || strings.Join(parts[1:], " ") != val {
				return nil, errors.New("APC active settings differ")
			}
			seen[parts[0]] = true
		}
	}
	if len(seen) != len(expected) {
		return nil, errors.New("incomplete APC active configuration")
	}
	hook, err := file(n.hwPath("/etc/rc.d/rc.6"))
	if err != nil {
		return nil, err
	}
	if strings.Contains(hook, "/etc/apcupsd/apccontrol killpower; /sbin/poweroff") != (want["KILLUPS"] == "yes" && want["SERVICE"] == "enable") {
		return nil, errors.New("APC shutdown hook differs")
	}
	pid, err := n.apcProcess()
	if err != nil {
		return nil, err
	}
	enabled := want["SERVICE"] == "enable"
	if enabled != (pid != "") {
		return nil, errors.New("APC daemon state differs")
	}
	evidence := map[string]any{"saved_digest": hash(saved), "service": want["SERVICE"], "running": enabled}
	if enabled {
		status, err := n.tool.run(ctx, "/sbin/apcaccess", "status")
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(status, "\n") {
			k, v, ok := strings.Cut(line, ":")
			if ok && strings.TrimSpace(k) == "STATUS" {
				v = strings.TrimSpace(v)
				if v == "" || strings.Contains(v, "COMMLOST") {
					return nil, errors.New("UPS unavailable")
				}
				evidence["ups_status"] = v
			}
		}
		if evidence["ups_status"] == nil {
			return nil, errors.New("UPS status unavailable")
		}
	}
	return evidence, nil
}
