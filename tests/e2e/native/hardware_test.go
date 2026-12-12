//go:build linux && amd64 && integration

package native_test

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

type hardwareReport struct {
	Available *bool               `json:"available"`
	Reason    string              `json:"reason"`
	Items     []map[string]string `json:"items"`
}

func (r hardwareReport) checkAvailability(t *testing.T, count int, absentReason string) {
	t.Helper()
	if r.Available == nil {
		t.Fatal("hardware report missing availability field")
	}
	if *r.Available != (count > 0) || len(r.Items) != count {
		t.Fatalf("report has %d rows and available=%t; independent guest count is %d", len(r.Items), *r.Available, count)
	}
	if count == 0 {
		if r.Reason != absentReason {
			t.Fatalf("unexpected unavailable reason %q", r.Reason)
		}
		t.Logf("Verified unavailable: %s", r.Reason)
	} else if r.Reason != "" {
		t.Fatalf("unexpected reason on available report: %q", r.Reason)
	}
}

func hardwareFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func checkGuestPCI(t *testing.T, call nativeRead) {
	t.Helper()
	const bus = "/sys/bus/pci/devices"
	devices, err := os.ReadDir(bus)
	absentReason := "no PCI devices present"
	if errors.Is(err, os.ErrNotExist) {
		absentReason = "PCI bus unavailable"
	} else if err != nil {
		t.Fatal(err)
	}
	expected := make(map[string]map[string]string, len(devices))
	for _, device := range devices {
		addr := device.Name()
		base := filepath.Join(bus, addr)
		fields := map[string]string{}
		for line := range strings.SplitSeq(hardwareFile(t, filepath.Join(base, "uevent")), "\n") {
			key, v, ok := strings.Cut(line, "=")
			if ok {
				fields[key] = v
			}
		}
		// uevent combines the IDs and reports class as a hexadecimal number;
		// the public fields use individual sysfs-style zero-padded identifiers.
		vendor, product, ok := strings.Cut(fields["PCI_ID"], ":")
		class, err := strconv.ParseUint(fields["PCI_CLASS"], 16, 24)
		if !ok || len(vendor) != 4 || len(product) != 4 || err != nil || fields["PCI_SLOT_NAME"] != addr {
			t.Fatalf("invalid native PCI uevent for %s", addr)
		}
		group, err := filepath.EvalSymlinks(filepath.Join(base, "iommu_group"))
		if errors.Is(err, os.ErrNotExist) {
			group = ""
		} else if err != nil {
			t.Fatal(err)
		} else {
			group = filepath.Base(group)
		}
		expected[addr] = map[string]string{"address": addr, "vendor": "0x" + strings.ToLower(vendor), "device": "0x" + strings.ToLower(product),
			"class": fmt.Sprintf("0x%06x", class), "driver": fields["DRIVER"], "iommu_group": group}
	}
	var report hardwareReport
	call(t, "hardware.pci.devices.get", map[string]any{"target": "host"}, &report)
	report.checkAvailability(t, len(expected), absentReason)
	seen := make(map[string]bool, len(expected))
	for _, row := range report.Items {
		addr := row["address"]
		if seen[addr] || expected[addr] == nil || !maps.Equal(row, expected[addr]) {
			t.Fatalf("PCI identity or attributes differ at %q", addr)
		}
		seen[addr] = true
	}
	if len(expected) > 0 {
		t.Logf("Compared all %d PCI functions, IDs, classes, driver bindings and IOMMU groups", len(expected))
	}
}

type guestProcess struct {
	name, state, startTicks string
}

func hardwareProcess(t *testing.T, pid string) guestProcess {
	t.Helper()
	path := filepath.Join("/proc", pid)
	raw := hardwareFile(t, filepath.Join(path, "stat"))
	// comm can contain spaces and ')'. The last ')' terminates field 2;
	// stat field 22 is the process start time in clock ticks since boot.
	last := strings.LastIndex(raw, ") ")
	if last < 0 || !strings.HasPrefix(raw, pid+" (") {
		t.Fatalf("invalid stat identity for PID %s", pid)
	}
	fields := strings.Fields(raw[last+2:])
	if len(fields) < 20 {
		t.Fatalf("incomplete stat record for PID %s", pid)
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		t.Fatalf("invalid start time for PID %s", pid)
	}
	return guestProcess{hardwareFile(t, filepath.Join(path, "comm")), fields[0], fields[19]}
}

func checkGuestProcesses(t *testing.T, call nativeRead) {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	// Check a process that already exists for the lifetime of this test.
	// The parent waits for this binary while the CLI makes its HTTPS call.
	stable := os.Getppid()
	if stable <= 1 {
		stable = os.Getpid()
	}
	pid := strconv.Itoa(stable)
	anchors := map[string]guestProcess{"1": hardwareProcess(t, "1"), pid: hardwareProcess(t, pid)}
	dockerdCount := 0
	for _, entry := range entries {
		pid := entry.Name()
		if _, err := strconv.ParseUint(pid, 10, 32); err != nil {
			continue
		}
		exe, err := os.Readlink(filepath.Join("/proc", pid, "exe"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(strings.TrimSuffix(exe, " (deleted)")) == "dockerd" {
			anchors[pid] = hardwareProcess(t, pid)
			dockerdCount++
		}
	}
	// State can move while the CLI is making its HTTPS call. Accept a sample
	// corroborated by either surrounding stat read and retry transient changes.
	confirmed := map[string]bool{}
	for attempt := 0; attempt < 3 && len(confirmed) < len(anchors); attempt++ {
		var report hardwareReport
		call(t, "hardware.processes.get", map[string]any{"target": "host"}, &report)
		if report.Available == nil || !*report.Available || report.Reason != "" || len(report.Items) == 0 {
			t.Fatal("process report unavailable while PID 1 is present")
		}
		states := map[string]bool{"R (running)": true, "S (sleeping)": true, "D (disk sleep)": true,
			"T (stopped)": true, "t (tracing stop)": true, "X (dead)": true, "Z (zombie)": true, "I (idle)": true, "P (parked)": true}
		rows := map[string]map[string]string{}
		for _, row := range report.Items {
			pid := row["pid"]
			n, err := strconv.ParseUint(pid, 10, 32)
			if err != nil || n == 0 || strconv.FormatUint(n, 10) != pid || rows[pid] != nil || len(row) != 3 || row["name"] == "" || !states[row["state"]] {
				t.Fatalf("invalid or duplicate process report row for PID %q", pid)
			}
			rows[pid] = row
		}
		for pid, before := range anchors {
			after := hardwareProcess(t, pid)
			row := rows[pid]
			if before.startTicks != after.startTicks || after.name != before.name || row == nil || row["name"] != after.name {
				t.Fatalf("PID %s: comm before=%q after=%q reported=%q, row present=%t, start ticks before=%s after=%s", pid, before.name, after.name, row["name"], row != nil, before.startTicks, after.startTicks)
			}
			// State may change during the HTTPS call even for a long-lived PID.
			// This same process is still alive after the snapshot.
			if strings.HasPrefix(row["state"], "X ") || strings.HasPrefix(row["state"], "Z ") {
				t.Fatalf("terminal state reported for live fixture PID %s", pid)
			}
			if row["state"][:1] == before.state || row["state"][:1] == after.state {
				if !confirmed[pid] {
					t.Logf("Verified PID %s (%s), reported state %s; surrounding guest states %s/%s", pid, after.name, row["state"], before.state, after.state)
				}
				confirmed[pid] = true
			}
			anchors[pid] = after
		}
	}
	if len(confirmed) != len(anchors) {
		t.Fatal("could not corroborate the reported state for every persistent fixture process")
	}
	if os.Getenv("UNRAID_NATIVE_REQUIRE_DOCKER") == "1" && dockerdCount == 0 {
		t.Fatal("guest has no live dockerd executable to verify against the process report")
	}
}

var nativeModule = regexp.MustCompile(`^([[:alnum:]_][[:alnum:]_. -]{0,127})\.ko(\.(xz|zst|gz))?$`)

func checkGuestDrivers(t *testing.T, call nativeRead) {
	t.Helper()
	kernel := hardwareFile(t, "/proc/sys/kernel/osrelease")
	if kernel == "" || filepath.Base(kernel) != kernel {
		t.Fatal("invalid guest kernel release")
	}
	expected := map[string]string{}
	for _, source := range []struct{ file, state string }{{"modules.order", "available"}, {"modules.builtin", "builtin"}} {
		path := filepath.Join("/lib/modules", kernel, source.file)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			t.Logf("%s absent for kernel %s", source.file, kernel)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			if match := nativeModule.FindStringSubmatch(filepath.Base(strings.TrimSpace(line))); match != nil {
				expected[strings.ReplaceAll(match[1], "-", "_")] = source.state
			}
		}
	}
	// Kernel load state takes priority over the installed module indexes.
	for line := range strings.SplitSeq(hardwareFile(t, "/proc/modules"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			t.Fatal("malformed /proc/modules entry")
		}
		expected[fields[0]] = "loaded"
	}
	var report hardwareReport
	call(t, "hardware.drivers.get", map[string]any{"target": "host"}, &report)
	report.checkAvailability(t, len(expected), "kernel module metadata unavailable")
	got := map[string]string{}
	counts := map[string]int{}
	for _, row := range report.Items {
		name, state := row["name"], row["state"]
		if name == "" || state == "" || len(row) != 2 || got[name] != "" {
			t.Fatalf("malformed or duplicate driver row for %q", name)
		}
		got[name] = state
		counts[state]++
	}
	if !maps.Equal(expected, got) {
		t.Fatal("module names or states differ from native kernel indexes and /proc/modules")
	}
	if len(expected) > 0 {
		t.Logf("Verified installed/available=%d builtin=%d loaded=%d for kernel %s", counts["available"], counts["builtin"], counts["loaded"], kernel)
	}
}

func testHardwareReports(t *testing.T, call nativeRead) {
	t.Helper()
	t.Run("pci_devices", func(t *testing.T) { checkGuestPCI(t, call) })
	t.Run("processes", func(t *testing.T) { checkGuestProcesses(t, call) })
	t.Run("drivers", func(t *testing.T) { checkGuestDrivers(t, call) })
}
