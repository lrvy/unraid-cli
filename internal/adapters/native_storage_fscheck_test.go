package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type fsFixtureProcess struct {
	ended bool
	stop  func()
}

func (p *fsFixtureProcess) terminate() error      { p.ended = true; p.stop(); return nil }
func (p *fsFixtureProcess) exited() (bool, error) { return p.ended, nil }
func (*fsFixtureProcess) close()                  {}

func TestDiskFSCheckNative(t *testing.T) {
	f := newStorageLayout(t)
	f.state["startMode"], f.state["fsState"], f.state["mdState"] = "Maintenance", "Started", "STARTED"
	f.state["diskId.1"] = "disk-a"
	f.rows["disk1"]["deviceSb"] = "md1p1"
	f.save()
	f.n.moverBoot = func() (string, error) { return "fixture-boot", nil }
	ticks := uint64(100)
	f.write("/sbin/xfs_repair", "fixture executable identity")
	dir := f.n.adminPath("/proc/242")
	worker := func(flags string) {
		fields := make([]string, 20)
		for i := range fields {
			fields[i] = "0"
		}
		fields[0], fields[1], fields[19] = "S", "241", strconv.FormatUint(ticks, 10)
		f.write("/proc/242/stat", "242 (xfs_repair) "+strings.Join(fields, " "))
		f.write("/proc/242/cmdline", strings.Join([]string{"/sbin/xfs_repair", flags, "/dev/md1p1", ""}, "\x00"))
		f.write("/proc/241/cmdline", strings.Join([]string{"/bin/bash", fsScripts + "xfs_check", "start", "/dev/md1p1", "disk-a", flags, ""}, "\x00"))
		if _, e := os.Lstat(filepath.Join(dir, "exe")); errors.Is(e, os.ErrNotExist) {
			if e = os.Symlink(f.n.adminPath("/sbin/xfs_repair"), filepath.Join(dir, "exe")); e != nil {
				t.Fatal(e)
			}
		}
	}
	done := func(code string) {
		for _, pid := range []string{"241", "242"} {
			if e := os.RemoveAll(f.n.adminPath("/proc/" + pid)); e != nil {
				t.Fatal(e)
			}
		}
		f.write("/var/lib/check/check.status.disk-a.exit", code+"\n")
	}
	flags := "-n"
	launches := 0
	f.n.tool = func(ctx context.Context, p string, args ...string) (string, error) {
		switch p {
		case mdcmd:
			return f.run(ctx, p, args...)
		case "/bin/lsblk":
			if !slices.Equal(args, []string{"--json", "--paths", "--output", "NAME,PKNAME,MAJ:MIN,FSTYPE,UUID,MOUNTPOINTS", "/dev/md1p1"}) {
				t.Fatal(args)
			}
			return `{"blockdevices":[{"name":"/dev/md1p1","pkname":"/dev/md1","maj:min":"9:1","fstype":"xfs","uuid":"disk-a-uuid","mountpoints":[null]}]}`, nil
		case fsScripts + "xfs_check":
			if !slices.Equal(args, []string{"start", "/dev/md1p1", "disk-a", flags}) {
				t.Fatal(args)
			}
			launches++
			log := f.n.checkLog("disk-a")
			_ = os.Remove(log)
			_ = os.Remove(log + ".exit")
			f.write("/var/lib/check/check.status.disk-a", "phase 1\n")
			worker(flags)
			return "", nil
		default:
			t.Fatal(p, args)
			return "", nil
		}
	}
	state := t.TempDir()
	run1 := strings.Repeat("1", 64)
	start := WithGrant(t.Context(), fsCheckStart, []string{"disk:disk-a"})
	stop := WithGrant(t.Context(), fsCheckCancel, []string{"disk:disk-a"})
	version := func(ctx context.Context, action, mode string) string {
		v, e := f.n.FSCheckVersion(ctx, action, "disk-a", mode)
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	if _, e := f.n.FSCheckVersion(start, fsCheckStart, "disk-a", "repair"); e == nil {
		t.Fatal("repair without prior native diagnosis")
	}
	if _, e := f.n.FSCheckVersion(start, fsCheckStart, "parity-id", ""); e == nil {
		t.Fatal("accepted parity target")
	}
	v := version(start, fsCheckStart, "")
	f.state["startMode"] = "Normal"
	f.save()
	if _, _, e := f.n.ChangeFSCheck(start, fsCheckStart, "disk-a", "", state, run1, v); !errors.Is(e, ErrNotApplied) {
		t.Fatal(e)
	}
	f.state["startMode"] = "Maintenance"
	f.save()
	f.write("/proc/self/mountinfo", "89 1 9:1 / /mnt/test rw - xfs /dev/md1p1 rw\n")
	if _, e := f.n.FSCheckVersion(start, fsCheckStart, "disk-a", ""); e == nil {
		t.Fatal("accepted mounted device")
	}
	f.write("/proc/self/mountinfo", "1 0 0:1 / / rw - rootfs rootfs rw\n")
	if _, _, e := f.n.ChangeFSCheck(t.Context(), fsCheckStart, "disk-a", "", state, run1, v); !errors.Is(e, ErrNotApplied) || launches != 0 {
		t.Fatal("dispatched before grant")
	}
	status, ref, e := f.n.ChangeFSCheck(start, fsCheckStart, "disk-a", "", state, run1, v)
	if e != nil || status != "running" || ref.Ref != run1 || ref.Values["mode"] != "check" {
		t.Fatal(status, ref, e)
	}
	if _, e := f.n.FSCheckVersion(start, fsCheckStart, "disk-a", ""); e == nil {
		t.Fatal("duplicate checker")
	}
	done("1")
	status, ref, e = f.n.ObserveFSCheck(start, state, run1)
	if e != nil || status != "failed" || ref.Values["exit_code"] != "1" || ref.Values["log_bytes"] != "8" || len(ref.Values["log_tail_sha256"]) != 64 {
		t.Fatal(status, ref, e)
	}
	if _, e := f.n.FSCheckVersion(start, fsCheckStart, "disk-a", "zero_log"); e == nil {
		t.Fatal("zero-log without XFS dirty-log diagnosis")
	}
	flags = "-e"
	run2 := strings.Repeat("2", 64)
	status, _, e = f.n.ChangeFSCheck(start, fsCheckStart, "disk-a", "repair", state, run2, version(start, fsCheckStart, "repair"))
	if status != "running" || e != nil {
		t.Fatal(status, e)
	}
	if status, prior, _ := f.n.ObserveFSCheck(start, state, run1); status != "failed" || prior.Values["exit_code"] != "1" {
		t.Fatal("lost earlier completion after next check started")
	}
	v = version(stop, fsCheckCancel, "")
	proc := &fsFixtureProcess{stop: func() { done("143") }}
	f.n.fsCheckOpen = func(pid int) (shareJobProcess, error) {
		if pid != 242 {
			t.Fatal(pid)
		}
		ticks++
		worker(flags)
		return proc, nil
	}
	if _, _, e = f.n.ChangeFSCheck(stop, fsCheckCancel, "disk-a", "", state, strings.Repeat("3", 64), v); !errors.Is(e, ErrNotApplied) || proc.ended {
		t.Fatal("signaled reused PID", e)
	}
	f.n.fsCheckOpen = func(int) (shareJobProcess, error) { return proc, nil }
	status, ref, e = f.n.ChangeFSCheck(stop, fsCheckCancel, "disk-a", "", state, strings.Repeat("4", 64), version(stop, fsCheckCancel, ""))
	if status != "succeeded" || e != nil || !proc.ended || ref.Values["state"] != "cancelled" || ref.Values["exit_code"] != "143" {
		t.Fatal(status, ref, e)
	}
	status, ref, e = f.n.ObserveFSCheck(start, state, run2)
	if status != "failed" || e != nil || ref.Values["exit_code"] != "143" {
		t.Fatal(status, ref, e)
	}
	f.state["diskId.1"] = "replacement"
	f.save()
	if _, e := f.n.FSCheckVersion(start, fsCheckStart, "disk-a", ""); e == nil {
		t.Fatal("accepted reassigned emhttp slot")
	}
}

func TestDiskFSCheckFixedModes(t *testing.T) {
	for fs, flags := range map[string]string{"xfs": "-n", "ext2": "-v -n", "ext3": "-v -n", "ext4": "-v -n", "exfat": "-v -n", "ntfs": "-n", "btrfs": "--readonly", "reiserfs": "--check"} {
		if got, ok := checkFlags(fs, ""); !ok || got != flags {
			t.Fatal(fs, got, ok)
		}
		if _, ok := checkFlags(fs, "--custom"); ok {
			t.Fatal(fs)
		}
		if _, ok := checkFlags(fs, "zero_log"); ok != (fs == "xfs") {
			t.Fatal(fs)
		}
	}
}
