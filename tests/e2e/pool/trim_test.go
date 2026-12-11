//go:build linux && amd64 && integration

package pool_test

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type trimDiskStat struct {
	requests, sectors uint64
}

func trimRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func trimCounters(t *testing.T, dev string) trimDiskStat {
	t.Helper()
	path := filepath.Join("/sys/class/block", filepath.Base(dev), "stat")
	fields := strings.Fields(trimRead(t, path))
	// Linux block statistics fields 12 and 14 count completed discards
	// and sectors discarded. The intervening field counts merged requests.
	if len(fields) < 15 {
		t.Fatalf("%s lacks discard counters: %v", path, fields)
	}
	requests, err := strconv.ParseUint(fields[11], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	sectors, err := strconv.ParseUint(fields[13], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return trimDiskStat{requests, sectors}
}

// Only the disposable, two-disk QEMU guest may synthesize array state or
// change the kernel queue classification for this filesystem acceptance test.
func prepareTrimFixture(t *testing.T, c poolClient, state, filesystem string) {
	t.Helper()
	cmdline := strings.Fields(trimRead(t, "/proc/cmdline"))
	if os.Getenv("UNRAID_CLI_POOL_E2E") != "1" || !slices.Contains(cmdline, "unraid_cli_pool_acceptance=1") ||
		!slices.Contains(cmdline, "unraid_cli_pool_trim=1") || !slices.Contains(cmdline, "unraid_cli_pool_filesystem="+filesystem) {
		t.Fatal("TRIM requires a marked disposable pool guest")
	}
	disks := []string{"vda", "vdb"}
	poolDisks := disks
	if filesystem == "btrfs" {
		requireBtrfsFixture(t)
		if got := poolFilesystem(t).members; got != [2]string{"/dev/vda", "/dev/vdb"} {
			t.Fatalf("unexpected Btrfs members: %v", got)
		}
	} else if filesystem == "zfs" {
		zfsFixtureIdentity(t, c, zpoolOutput(t, c, "status", "-LP", testPoolName))
	} else if filesystem == "xfs" {
		xfsTrimIdentity(t, c)
		poolDisks = disks[:1]
	} else {
		t.Fatalf("unexpected TRIM filesystem %q", filesystem)
	}
	for _, dev := range disks {
		path := filepath.Join("/sys/class/block", dev)
		driver, err := filepath.EvalSymlinks(filepath.Join(path, "device/driver"))
		if err != nil || filepath.Base(driver) != "virtio_blk" || trimRead(t, path+"/serial") != "pool-e2e-"+strings.TrimPrefix(dev, "vd") ||
			trimRead(t, path+"/size") != "1048576" || trimRead(t, path+"/queue/rotational") != "1" {
			t.Fatalf("unexpected initial virtio fixture %s (driver %s, err %v)", dev, driver, err)
		}
		for _, attr := range []string{"discard_max_bytes", "discard_granularity"} {
			v := trimRead(t, path+"/queue/"+attr)
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil || n == 0 {
				t.Fatalf("invalid %s on %s: %q", attr, dev, v)
			}
			t.Logf("%s %s=%d", dev, attr, n)
		}
	}

	const ini = "/var/local/emhttp/var.ini"
	f, err := os.OpenFile(ini, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatalf("create test-only emhttp array markers: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Remove(ini); err != nil {
			t.Errorf("remove fixture array state: %v", err)
		}
	})
	_, err = f.WriteString("mdState=STARTED\nfsState=Started\n")
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("write fixture array state: %v, %v", err, closeErr)
	}

	setRotation := func(dev, value string) {
		t.Helper()
		p := filepath.Join("/sys/class/block", dev, "queue/rotational")
		if err := os.WriteFile(p, []byte(value+"\n"), 0); err != nil {
			t.Fatal(err)
		}
		if got := trimRead(t, p); got != value {
			t.Fatalf("%s = %s, want %s", p, got, value)
		}
	}
	for _, dev := range poolDisks {
		t.Cleanup(func() { setRotation(dev, "1"); t.Logf("restored %s rotational=1", dev) })
	}
	const action = "storage.trim.run"
	c.denied(t, "plan", action, map[string]any{"target": "pool-denied"})
	input := map[string]any{"target": testPoolName}
	reject := func(rotations ...string) {
		t.Helper()
		for i, dev := range poolDisks {
			setRotation(dev, rotations[i])
		}
		before := []trimDiskStat{trimCounters(t, "vda"), trimCounters(t, "vdb")}
		_, errText := c.request(t, 3, append(poolArgs(t, action, input), "--apply")...)
		lines := strings.Split(strings.TrimSpace(errText), "\n")
		if len(lines) != 2 || !poolRequestID.MatchString(lines[0]) || lines[1] != "agent returned HTTP 502" {
			t.Fatalf("unexpected rotational preflight response: %q", errText)
		}
		jobs, err := filepath.Glob(filepath.Join(state, "native-tasks", "pool", "*", "trim.json"))
		if err != nil || len(jobs) != 0 {
			t.Fatalf("rotational preflight produced a TRIM task: %v, %v", jobs, err)
		}
		for i, dev := range disks {
			if now := trimCounters(t, dev); now != before[i] {
				t.Fatalf("preflight issued discards on %s: %+v -> %+v", dev, before[i], now)
			}
		}
		t.Logf("rotational vda=%s vdb=%s: authorized TRIM refused; no native task or discard", trimRead(t, "/sys/class/block/vda/queue/rotational"), trimRead(t, "/sys/class/block/vdb/queue/rotational"))
	}
	if len(poolDisks) == 1 {
		reject("1")
	} else {
		reject("1", "1")
		reject("0", "1")
		reject("1", "0")
	}
	for _, dev := range poolDisks {
		setRotation(dev, "0")
	}
	t.Logf("fixture emhttp reports started, member queues %v now classified nonrotational; kernel discard support and counters are native", poolDisks)
}
