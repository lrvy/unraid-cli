//go:build linux && amd64 && integration

package native_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type nativeDeviceReport struct {
	Available *bool             `json:"available"`
	Values    map[string]string `json:"values"`
	Reason    string            `json:"reason"`
}

func testLocalDevices(t *testing.T, call nativeRead) {
	// The parent test requires explicit opt-in and a local Unraid agent.
	var fs syscall.Statfs_t
	if err := syscall.Statfs("/sys", &fs); err != nil || fs.Type != 0x62656572 {
		t.Fatalf("expected a mounted Linux sysfs: type=%x, err=%v", fs.Type, err)
	}
	mode := nativeDeviceFixtureMode(t)
	for _, tc := range []struct {
		action, emptyReason, fixture string
		observe                      func(*testing.T) map[string]string
		fixtureKey                   func(*testing.T) string
	}{
		{"hardware.sensors.get", "no hwmon sensor inputs present", "NVMe unraid-thermal-01", nativeHwmonValues, nativeNVMeTemperatureKey},
		{"hardware.usb.get", "no USB device identifiers present", "QEMU USB Keyboard", nativeUSBIDs, nativeUSBKeyboardKey},
	} {
		t.Run(tc.action, func(t *testing.T) {
			var fixtureKey string
			if mode == "present" {
				deadline := time.Now().Add(10 * time.Second)
				for {
					fixtureKey = tc.fixtureKey(t)
					if fixtureKey != "" {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("%s did not enumerate within 10 seconds", tc.fixture)
					}
					time.Sleep(min(100*time.Millisecond, time.Until(deadline)))
				}
			}
			// Require a stable view for comparison. A sensor can change or a USB
			// device can move between the native observation and the CLI request.
			for range 3 {
				before := tc.observe(t)
				var got nativeDeviceReport
				call(t, tc.action, map[string]any{"target": "host"}, &got)
				after := tc.observe(t)
				if !maps.Equal(before, after) {
					continue
				}
				if mode == "absent" && len(after) != 0 {
					t.Fatalf("expected no %s sysfs readings in the control guest, got %v", tc.action, after)
				}
				if fixtureKey != "" {
					want, ok := after[fixtureKey]
					if !ok || want == "" || got.Values[fixtureKey] != want {
						t.Fatalf("%s reading %s: sysfs %q, CLI %q", tc.fixture, fixtureKey, want, got.Values[fixtureKey])
					}
					t.Logf("verified %s at %s: %s", tc.fixture, fixtureKey, want)
				}
				present := len(after) > 0
				if got.Available == nil || *got.Available != present || got.Values == nil || !maps.Equal(got.Values, after) {
					t.Fatalf("CLI does not match sysfs (expected available=%t, readings=%v, got %+v)", present, after, got)
				}
				if !present && got.Reason != tc.emptyReason || present && got.Reason != "" {
					t.Fatalf("unexpected reason %q for %d sysfs readings", got.Reason, len(after))
				}
				t.Logf("verified %d sysfs readings", len(after))
				return
			}
			t.Fatal("sysfs inventory or readings changed across all three CLI samples")
		})
	}
	t.Run("hardware.ups.get", func(t *testing.T) {
		// Only claim the absent-UPS case on a guest without a local UPS service.
		// apcupsd can use a non-default port, so inspect the process table too.
		procs, err := os.ReadDir("/proc")
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range procs {
			if _, err := strconv.Atoi(p.Name()); err != nil {
				continue
			}
			b, err := os.ReadFile(filepath.Join("/proc", p.Name(), "comm"))
			if errors.Is(err, os.ErrNotExist) { // A short-lived process exited.
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			switch strings.TrimSpace(string(b)) {
			case "upsd", "apcupsd":
				t.Skip("absent-UPS case requires a guest without a running NUT or APC service")
			}
		}
		for _, file := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
			b, err := os.ReadFile(file)
			if errors.Is(err, os.ErrNotExist) && file == "/proc/net/tcp6" {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			for line := range strings.SplitSeq(string(b), "\n") {
				fields := strings.Fields(line)
				if len(fields) >= 4 && fields[3] == "0A" {
					_, port, _ := strings.Cut(fields[1], ":")
					if port == "0DA5" || port == "0DDF" { // NUT 3493, APC 3551
						t.Skip("absent-UPS case requires unused NUT and APC service ports")
					}
				}
			}
		}
		var got nativeDeviceReport
		call(t, "hardware.ups.get", map[string]any{"target": "host"}, &got)
		if got.Available == nil || *got.Available || len(got.Values) != 0 || got.Reason != "no responding local NUT or APC UPS" {
			t.Fatalf("expected unavailable UPS without telemetry, got %+v", got)
		}
	})
}

const (
	nativeUSBRoot   = "/sys/bus/usb/devices"
	nativeHwmonRoot = "/sys/class/hwmon"
	nativeNVMeRoot  = "/sys/class/nvme"
)

func nativeDeviceFixtureMode(t *testing.T) string {
	t.Helper()
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range strings.Fields(string(cmdline)) {
		if mode, ok := strings.CutPrefix(field, "unraid_cli_device_fixture="); ok {
			if mode != "present" && mode != "absent" {
				t.Fatalf("unknown device fixture mode %q", mode)
			}
			return mode
		}
	}
	return ""
}

func nativeDeviceWithSerial(t *testing.T, root, want string) string {
	t.Helper()
	var found string
	for _, dev := range nativeDeviceEntries(t, root) {
		serial, err := os.ReadFile(filepath.Join(root, dev.Name(), "serial"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(serial)) != want {
			continue
		}
		if found != "" {
			t.Fatalf("duplicate serial %q under %s at %s and %s", want, root, found, dev.Name())
		}
		found = dev.Name()
	}
	return found
}

func nativeUSBKeyboardKey(t *testing.T) string {
	t.Helper()
	name := nativeDeviceWithSerial(t, nativeUSBRoot, "unraid-devlab-kbd")
	if name == "" {
		return ""
	}
	product, err := os.ReadFile(filepath.Join(nativeUSBRoot, name, "product"))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil || strings.TrimSpace(string(product)) != "QEMU USB Keyboard" {
		t.Fatalf("USB fixture at %s: unexpected product %q (err %v)", name, product, err)
	}
	return name
}

func nativeNVMeTemperatureKey(t *testing.T) string {
	t.Helper()
	controller := nativeDeviceWithSerial(t, nativeNVMeRoot, "unraid-thermal-01")
	if controller == "" {
		return ""
	}
	owner, err := filepath.EvalSymlinks(filepath.Join(nativeNVMeRoot, controller))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range nativeDeviceEntries(t, nativeHwmonRoot) {
		dir := filepath.Join(nativeHwmonRoot, entry.Name())
		name, err := os.ReadFile(filepath.Join(dir, "name"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(name)) != "nvme" {
			continue
		}
		device, err := filepath.EvalSymlinks(filepath.Join(dir, "device"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if device != owner {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, "temp1_input"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err != nil {
			t.Fatalf("NVMe controller %s has invalid temp1_input %q: %v", controller, data, err)
		}
		return entry.Name() + "/temp1_input"
	}
	return ""
}

func nativeDeviceEntries(t *testing.T, root string) []os.DirEntry {
	t.Helper()
	rows, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func nativeHwmonValues(t *testing.T) map[string]string {
	t.Helper()
	values := map[string]string{}
	for _, dev := range nativeDeviceEntries(t, nativeHwmonRoot) {
		if !strings.HasPrefix(dev.Name(), "hwmon") {
			continue
		}
		dir := filepath.Join(nativeHwmonRoot, dev.Name())
		for _, attr := range nativeDeviceEntries(t, dir) {
			if !strings.HasSuffix(attr.Name(), "_input") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, attr.Name()))
			if err != nil {
				t.Fatal(err)
			}
			values[dev.Name()+"/"+attr.Name()] = strings.TrimSpace(string(b))
		}
	}
	return values
}

func nativeUSBIDs(t *testing.T) map[string]string {
	t.Helper()
	values := map[string]string{}
	for _, dev := range nativeDeviceEntries(t, nativeUSBRoot) {
		dir := filepath.Join(nativeUSBRoot, dev.Name())
		vendor, err := os.ReadFile(filepath.Join(dir, "idVendor"))
		if errors.Is(err, os.ErrNotExist) { // USB interfaces lack device-level IDs.
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		product, err := os.ReadFile(filepath.Join(dir, "idProduct"))
		if err != nil {
			t.Fatal(err)
		}
		values[dev.Name()] = strings.TrimSpace(string(vendor)) + ":" + strings.TrimSpace(string(product))
	}
	return values
}
