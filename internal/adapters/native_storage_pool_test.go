package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const testPoolUUID = "3b2fdef0-7d92-414f-9a1b-deadbeef0001"

type poolFixture struct {
	n                                          NativeStorage
	t                                          *testing.T
	fs, phase, uuid, boot, root, disk, feature string
	second, missingMount, ignore, fast         bool
	writes                                     [][]string
}

func newPoolFixture(t *testing.T, fs string) *poolFixture {
	t.Helper()
	f := &poolFixture{t: t, fs: fs, phase: "idle", uuid: testPoolUUID, boot: "boot-one", root: t.TempDir(), disk: "sdb", feature: "disabled"}
	f.n = NativeStorage{disksINI: filepath.Join(f.root, "disks.ini"), procRoot: filepath.Join(f.root, "proc"), moverBoot: func() (string, error) { return f.boot, nil }}
	f.n.tool = f.tool
	f.n.poolLaunch = func(dir, program string, args ...string) error {
		f.writes = append(f.writes, append([]string{program}, args...))
		f.phase = "running"
		if err := os.MkdirAll(filepath.Join(f.n.procRoot, "123"), 0700); err != nil {
			return err
		}
		fixtureFile(t, filepath.Join(f.n.procRoot, "123", "cmdline"), strings.Join(append([]string{program}, args...), "\x00")+"\x00")
		fixtureFile(t, filepath.Join(dir, "pid"), "123")
		if f.fast {
			f.phase = "finished"
			fixtureFile(t, filepath.Join(dir, "terminal"), "finished")
			fixtureFile(t, filepath.Join(dir, "exit"), "0")
		}
		return nil
	}
	f.saveDisks()
	return f
}
func (f *poolFixture) saveDisks() {
	data := fmt.Sprintf("[cache]\ntype=Cache\nid=serial-a\ndevice=%s\nfsStatus=Mounted\nfsMountpoint=/mnt/cache\nfsType=%s\n", f.disk, f.fs)
	if f.second {
		data += "[cache2]\ntype=Cache\nid=serial-b\ndevice=sdc\n"
	}
	fixtureFile(f.t, f.n.disksINI, data)
}
func (f *poolFixture) zstatus() string {
	scan := ""
	switch f.phase {
	case "running":
		scan = "scan: scrub in progress since Mon Dec  7 12:00:00 2026"
	case "finished":
		scan = "scan: scrub repaired 0B in 00:00:02 with 0 errors on Mon Dec  7 12:00:02 2026"
	case "aborted":
		scan = "scan: scrub canceled on Mon Dec  7 12:00:01 2026"
	}
	members := "/dev/sdb1 ONLINE 0 0 0"
	if f.second {
		members += "\n/dev/sdc1 ONLINE 0 0 0"
	}
	advice := ""
	if f.feature == "disabled" {
		advice = "action: Enable all features using 'zpool upgrade'.\n"
	}
	return "pool: cache\nstate: ONLINE\n" + advice + scan + "\nconfig:\n NAME STATE READ WRITE CKSUM\n cache ONLINE 0 0 0\n " + members + "\nerrors: No known data errors"
}
func (f *poolFixture) tool(_ context.Context, program string, args ...string) (string, error) {
	key := strings.Join(append([]string{program}, args...), " ")
	switch key {
	case "/bin/findmnt --json --mountpoint /mnt/cache --output ID,TARGET,FSTYPE,SOURCE":
		if f.missingMount {
			return "", errTarget
		}
		source := "/dev/sdb1"
		if f.fs == "zfs" {
			source = "cache"
		}
		return fmt.Sprintf(`{"filesystems":[{"id":32,"target":"/mnt/cache","fstype":%q,"source":%q}]}`, f.fs, source), nil
	case "/bin/lsblk -s -n -r -o KNAME /dev/sdb1":
		return "sdb1\nsdb", nil
	case "/bin/lsblk -s -n -r -o KNAME /dev/sdc1":
		return "sdc1\nsdc", nil
	case "/sbin/btrfs filesystem show --raw /mnt/cache":
		devices := 1
		lines := "devid 1 size 65536 used 4096 path /dev/sdb1"
		if f.second {
			devices = 2
			lines += "\ndevid 2 size 65536 used 4096 path /dev/sdc1"
		}
		return fmt.Sprintf("Label: none uuid: %s\n Total devices %d FS bytes used 4096\n %s", f.uuid, devices, lines), nil
	case "/sbin/btrfs scrub status /mnt/cache":
		if f.phase == "idle" {
			return "UUID: " + f.uuid + "\n no stats available", nil
		}
		return "UUID: " + f.uuid + "\nScrub started: Mon Dec  7 12:00:00 2026\nStatus: " + f.phase + "\nRate: 2.00MiB/s", nil
	case "/sbin/btrfs balance status /mnt/cache":
		if f.phase == "running" {
			return "Balance on '/mnt/cache' is running\n0 out of about 1 chunks balanced", nil
		}
		return "No balance found on '/mnt/cache'", nil
	case "/usr/sbin/zpool get -Hp -o value guid cache":
		return "123456789", nil
	case "/usr/sbin/zpool status -P cache", "/usr/sbin/zpool status -LP cache":
		return f.zstatus(), nil
	case "/usr/sbin/zpool get -Hp -o property,value all cache":
		return "feature@async_destroy\tactive\nfeature@new\t" + f.feature, nil
	case "/sbin/btrfs scrub cancel /mnt/cache", "/sbin/btrfs balance cancel /mnt/cache", "/usr/sbin/zpool scrub -s cache":
		if !f.ignore {
			f.phase = "aborted"
		}
	case "/usr/sbin/zpool upgrade cache":
		if !f.ignore {
			f.feature = "enabled"
		}
	default:
		f.t.Fatalf("unexpected native call %q", key)
	}
	f.writes = append(f.writes, append([]string{program}, args...))
	return "", nil
}

func TestPoolNativeWorkflows(t *testing.T) {
	for _, tc := range []struct {
		action, fs, operation, want string
		args                        []string
	}{
		{"storage.disk.btrfs.scrub.start", "btrfs", "scrub", "running", []string{btrfsProgram, "scrub", "start", "-B", "/mnt/cache"}},
		{"storage.disk.btrfs.scrub.cancel", "btrfs", "scrub", "succeeded", []string{btrfsProgram, "scrub", "cancel", "/mnt/cache"}},
		{"storage.disk.btrfs.balance.start", "btrfs", "balance", "running", []string{btrfsProgram, "balance", "start", "--full-balance", "/mnt/cache"}},
		{"storage.disk.btrfs.balance.cancel", "btrfs", "balance", "succeeded", []string{btrfsProgram, "balance", "cancel", "/mnt/cache"}},
		{"storage.disk.zfs.scrub.start", "zfs", "scrub", "running", []string{zpoolProgram, "scrub", "-w", "cache"}},
		{"storage.disk.zfs.scrub.cancel", "zfs", "scrub", "succeeded", []string{zpoolProgram, "scrub", "-s", "cache"}},
		{"storage.disk.zfs.upgrade", "zfs", "upgrade", "succeeded", []string{zpoolProgram, "upgrade", "cache"}},
		{"storage.pool.maintenance.start", "btrfs", "scrub", "running", []string{btrfsProgram, "scrub", "start", "-B", "/mnt/cache"}},
		{"storage.pool.maintenance.stop", "zfs", "scrub", "succeeded", []string{zpoolProgram, "scrub", "-s", "cache"}},
	} {
		t.Run(tc.action, func(t *testing.T) {
			f := newPoolFixture(t, tc.fs)
			ctx := WithGrant(t.Context(), tc.action, []string{"disk:serial-a"})
			if strings.HasSuffix(tc.action, ".cancel") || strings.HasSuffix(tc.action, ".stop") {
				f.phase = "running"
			}
			version, e := f.n.PoolVersion(ctx, tc.action, "serial-a", "", tc.operation)
			if e != nil {
				t.Fatal(e)
			}
			runID := strings.Repeat("e", 64)
			status, ref, e := f.n.ChangePool(ctx, tc.action, "serial-a", "", tc.operation, f.root, runID, version)
			if e != nil || status != tc.want || ref.Ref != runID || len(f.writes) != 1 || !slices.Equal(f.writes[0], tc.args) {
				t.Fatalf("status=%s evidence=%+v writes=%v err=%v", status, ref, f.writes, e)
			}
			if status == "running" {
				f.phase = "finished"
				dir, _ := poolTaskDir(f.root, runID)
				if tc.operation == "balance" {
					fixtureFile(t, filepath.Join(dir, "terminal"), "balance-output")
					fixtureFile(t, filepath.Join(dir, "balance-output"), "Done, had to relocate 1 out of 2 chunks")
				} else {
					fixtureFile(t, filepath.Join(dir, "terminal"), "finished")
				}
				fixtureFile(t, filepath.Join(dir, "exit"), "0")
				status, ref, e = f.n.ObservePool(ctx, f.root, runID)
				if e != nil || status != "succeeded" || ref.Ref != runID || ref.Values["state"] != "finished" {
					t.Fatalf("terminal readback %s %+v %v", status, ref, e)
				}
			}
		})
	}
}
func TestPoolNativeBindings(t *testing.T) {
	f := newPoolFixture(t, "btrfs")
	const action = "storage.disk.btrfs.scrub.start"
	ctx := WithGrant(t.Context(), action, []string{"disk:serial-a"})
	run := strings.Repeat("a", 64)
	version, e := f.n.PoolVersion(ctx, action, "serial-a", "", "scrub")
	if e != nil {
		t.Fatal(e)
	}
	checkDenied := func(ctx context.Context) {
		t.Helper()
		status, _, err := f.n.ChangePool(ctx, action, "serial-a", "", "scrub", f.root, run, version)
		if !errors.Is(err, ErrNotApplied) || status != "failed" || len(f.writes) != 0 {
			t.Fatalf("invalid binding dispatched: %v", err)
		}
	}
	checkDenied(t.Context())
	checkDenied(WithGrant(t.Context(), action, []string{"disk:serial-b"}))
	f.uuid = "3b2fdef0-7d92-414f-9a1b-deadbeef0002"
	checkDenied(ctx)
	f.uuid = testPoolUUID
	f.missingMount = true
	checkDenied(ctx)
	f.missingMount = false
	f.second = true
	f.saveDisks()
	checkDenied(ctx)
	ctx = WithGrant(t.Context(), action, []string{"disk:serial-a", "pool:cache"})
	version, e = f.n.PoolVersion(ctx, action, "serial-a", "cache", "scrub")
	if e != nil {
		t.Fatal(e)
	}
	f.fast = true
	status, ref, e := f.n.ChangePool(ctx, action, "serial-a", "cache", "scrub", f.root, run, version)
	if e != nil || status != "succeeded" || ref.Ref != run {
		t.Fatalf("fast task %s %v", status, e)
	}
	f.boot = "boot-two"
	if status, _, _ := f.n.ObservePool(ctx, f.root, run); status != "unknown" {
		t.Fatal("reboot reused exit evidence")
	}
	f.boot = "boot-one"
	if status, _, _ := f.n.ObservePool(WithGrant(t.Context(), action, []string{"disk:serial-b"}), f.root, run); status != "unknown" {
		t.Fatal("reused another grant")
	}
}
func TestPoolNativeUnconfirmed(t *testing.T) {
	for _, action := range []string{"storage.disk.zfs.upgrade", "storage.disk.zfs.scrub.cancel"} {
		t.Run(action, func(t *testing.T) {
			f := newPoolFixture(t, "zfs")
			f.phase = "running"
			f.ignore = true
			ctx := WithGrant(t.Context(), action, []string{"disk:serial-a"})
			ver, e := f.n.PoolVersion(ctx, action, "serial-a", "", "")
			if e != nil {
				t.Fatal(e)
			}
			status, _, e := f.n.ChangePool(ctx, action, "serial-a", "", "", f.root, strings.Repeat("9", 64), ver)
			if status != "unknown" || e == nil || len(f.writes) != 1 {
				t.Fatalf("native exit alone confirmed change: %s", status)
			}
		})
	}
}

func TestPoolNativeSupervisor(t *testing.T) {
	for _, tc := range []struct {
		name            string
		args            []string
		reply, expected string
	}{
		{"zpool", []string{"scrub", "-w", "cache"}, "  scan: scrub repaired 0B in 00:00:01 with 0 errors on Mon Dec 7 12:00:00 2026", "finished"},
		{"zpool", []string{"scrub", "-w", "cache"}, "  scan: scrub canceled on Mon Dec 7 12:00:00 2026", "aborted"},
		{"btrfs", []string{"scrub", "start", "-B", "/mnt/cache"}, "Status:           finished", "finished"},
		{"btrfs", []string{"balance", "start", "-dconvert=raid1,soft", "-mconvert=raid1,soft", "/mnt/cache"}, "No balance found on '/mnt/cache'", "balance-output"},
		{"btrfs", []string{"balance", "start", "--full-balance", "/mnt/cache"}, "No balance found on '/mnt/cache'", "balance-output"},
	} {
		t.Run(tc.name+"-"+tc.args[0]+"-"+tc.expected, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, tc.name)
			script := `#!/bin/sh
case "$1:$2" in
 status:*|*:status) cat summary ;;
 filesystem:df) cat layout ;;
 balance:start) echo 'worker stdout'; echo 'balance canceled by user' >&2 ;;
esac
`
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			fixtureFile(t, filepath.Join(dir, "summary"), tc.reply+"\n")
			fixtureFile(t, filepath.Join(dir, "layout"), raid1ProfileOutput+"\n")
			if err := launchPoolCommand(dir, bin, tc.args...); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(20 * time.Second)
			for !pathExists(filepath.Join(dir, "exit")) && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			exit, err := file(filepath.Join(dir, "exit"))
			if err != nil || exit != "0" {
				t.Fatalf("supervisor exit=%q err=%v", exit, err)
			}
			got, err := file(filepath.Join(dir, "terminal"))
			if tc.args[0] == "balance" {
				output, err := file(filepath.Join(dir, "balance-output"))
				if err != nil || output != "worker stdout\nbalance canceled by user" {
					t.Fatalf("worker output=%q err=%v", output, err)
				}
			}
			if strings.Contains(strings.Join(tc.args, " "), "-dconvert=") {
				layout, e := file(filepath.Join(dir, "profiles"))
				if e != nil || layout != raid1ProfileOutput {
					t.Fatal("missing terminal conversion profiles", layout, e)
				}
			}
			if err != nil || got != tc.expected {
				t.Fatalf("terminal=%q err=%v", got, err)
			}
		})
	}
}

func TestPoolTerminalEvidenceIsPerInvocation(t *testing.T) {
	f := newPoolFixture(t, "zfs")
	const action = "storage.disk.zfs.scrub.start"
	ctx := WithGrant(t.Context(), action, []string{"disk:serial-a"})
	v, e := f.n.PoolVersion(ctx, action, "serial-a", "", "scrub")
	if e != nil {
		t.Fatal(e)
	}
	run := strings.Repeat("b", 64)
	status, _, e := f.n.ChangePool(ctx, action, "serial-a", "", "scrub", f.root, run, v)
	if status != "running" || e != nil {
		t.Fatalf("launch %s %v", status, e)
	}
	dir, _ := poolTaskDir(f.root, run)
	fixtureFile(t, filepath.Join(dir, "terminal"), "aborted")
	fixtureFile(t, filepath.Join(dir, "exit"), "0")
	f.phase = "finished" // A later administrator's scrub has already finished.
	status, ref, e := f.n.ObservePool(ctx, f.root, run)
	if status != "failed" || ref.Values["state"] != "aborted" || e != nil {
		t.Fatalf("overwrote original outcome: %s %v", status, e)
	}
}

func TestBalanceWorkerTerminalEvidence(t *testing.T) {
	f := newPoolFixture(t, "btrfs")
	const action = "storage.disk.btrfs.balance.start"
	ctx := WithGrant(t.Context(), action, []string{"disk:serial-a"})
	version, err := f.n.PoolVersion(ctx, action, "serial-a", "", "")
	if err != nil {
		t.Fatal(err)
	}
	run := strings.Repeat("a", 64)
	status, _, err := f.n.ChangePool(ctx, action, "serial-a", "", "", f.root, run, version)
	if err != nil || status != "running" {
		t.Fatalf("start: %s %v", status, err)
	}
	dir, err := poolTaskDir(f.root, run)
	if err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, filepath.Join(dir, "exit"), "0")
	f.phase = "idle"
	fixtureFile(t, filepath.Join(dir, "terminal"), "finished")
	if status, _, err := f.n.ObservePool(ctx, f.root, run); err != nil || status != "unknown" {
		t.Fatalf("legacy idle-only evidence: %s %v", status, err)
	}
	fixtureFile(t, filepath.Join(dir, "terminal"), "balance-output")
	for _, tc := range []struct{ output, want, state string }{
		{"Done, had to relocate 1 out of 2 chunks", "succeeded", "finished"},
		{"balance canceled by user", "failed", "aborted"},
		{"balance paused by user", "unknown", "paused"},
		{"No balance found on '/mnt/cache'", "unknown", ""},
		{"balance canceled by user\nDone, had to relocate 1 out of 2 chunks", "unknown", ""},
	} {
		fixtureFile(t, filepath.Join(dir, "balance-output"), tc.output)
		status, ref, err := f.n.ObservePool(ctx, f.root, run)
		if err != nil || status != tc.want || ref.Ref != run || ref.Values["state"] != tc.state || ref.Values["exit_code"] != "0" {
			t.Fatalf("observe %q: %s %+v %v", tc.output, status, ref, err)
		}
	}
}
