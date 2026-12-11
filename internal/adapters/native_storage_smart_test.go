package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
)

const smartDiskID = "Unit_Model_SER123"

func smartFixture(t *testing.T) (powerFixture, NativeStorage) {
	f := newPowerFixture(t)
	f.put("/var/local/emhttp/disks.ini", "[disk1]\nid=\""+smartDiskID+"\"\ndevice=\"sdb\"\ntype=\"Data\"\nspindownDelay=\"0\"\n")
	f.put("/var/local/emhttp/var.ini", "fsState=\"Started\"\nmdState=\"STARTED\"\nspindownDelay=\"0\"\n")
	return f, NativeStorage{diskAdminRoot: f.root, disksINI: f.root + "/var/local/emhttp/disks.ini", arrayINI: f.root + "/var/local/emhttp/var.ini"}
}
func smartSample(t *testing.T, protocol, serial string, active, aborted bool, epoch int) string {
	t.Helper()
	type obj = map[string]any
	code := func(v int) obj { return obj{"value": v} }
	out := obj{"serial_number": serial, "device": obj{"protocol": protocol}}
	status := 0
	if aborted {
		status = 1
	}
	switch protocol {
	case "ATA":
		current := 0
		if active {
			current = 249
		}
		out["ata_smart_data"] = obj{"self_test": obj{"status": code(current)}, "capabilities": obj{"self_tests_supported": true}}
		out["ata_smart_self_test_log"] = obj{"standard": obj{"table": []obj{{"type": code(1), "status": code(status << 4), "lifetime_hours": epoch}}}}
	case "NVMe":
		current := 0
		if active {
			current = 1
		}
		out["nvme_self_test_log"] = obj{"current_self_test_operation": code(current), "table": []obj{{"self_test_code": code(1), "self_test_result": code(status), "power_on_hours": epoch}}}
	case "SCSI":
		if active {
			status = 15
		}
		out["scsi_self_test_0"] = obj{"code": code(1), "result": code(status), "self_test_in_progress": active, "power_on_time": obj{"hours": epoch}}
	}
	b, e := json.Marshal(out)
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}
func TestNativeDiskSMARTTransitions(t *testing.T) {
	for _, proto := range []string{"ATA", "NVMe", "SCSI"} {
		t.Run(proto, func(t *testing.T) {
			f, n := smartFixture(t)
			disk := "/dev/sdb"
			if proto == "NVMe" {
				f.put("/var/local/emhttp/disks.ini", strings.Replace(f.get("/var/local/emhttp/disks.ini"), "sdb", "nvme3n1", 1))
				disk = "/dev/nvme3"
			}
			active, aborted := false, false
			epoch := 45
			calls := 0
			n.tool = func(_ context.Context, path string, args ...string) (string, error) {
				if path != nativeSmartctl {
					t.Fatal(path)
				}
				switch {
				case slices.Equal(args, []string{"--json=o", "-i", "-c", "-l", "selftest", disk}):
					return smartSample(t, proto, "SER123", active, aborted, epoch), nil
				case slices.Equal(args, []string{"-t", "short", disk}):
					calls++
					active = true
					return "ack", nil
				case slices.Equal(args, []string{"-X", disk}):
					calls++
					active = false
					aborted = true
					epoch++
					return "ack", nil
				default:
					t.Fatalf("wrong disk or command: %v", args)
					return "", nil
				}
			}
			target := "disk:" + smartDiskID
			args := map[string]any{"test": "short"}
			ctx := powerGrant(t, smartStart, target)
			if _, err := n.ChangeDiskAdmin(powerGrant(t, smartStart, "host"), smartStart, target, args); !errors.Is(err, ErrNotApplied) || calls != 0 {
				t.Fatal("missing grant permitted", err)
			}
			if _, err := n.DiskAdminVersion(ctx, smartAbort, target, nil); !errors.Is(err, ErrNotApplied) {
				t.Fatal("planned an abort without running test")
			}
			before, err := n.DiskAdminVersion(ctx, smartStart, target, args)
			if err != nil || before == "" {
				t.Fatal("preflight", err)
			}
			out, err := n.ChangeDiskAdmin(ctx, smartStart, target, args)
			if err != nil || out.Values["state"] != "running" || out.Values["disk_id"] != smartDiskID {
				t.Fatal("start", out, err)
			}
			if _, err = n.ChangeDiskAdmin(ctx, smartStart, target, args); !errors.Is(err, ErrNotApplied) || calls != 1 {
				t.Fatal("restarted active test")
			}
			out, err = n.ChangeDiskAdmin(powerGrant(t, smartAbort, target), smartAbort, target, nil)
			if err != nil || out.Values["state"] != "aborted" || calls != 2 {
				t.Fatal("abort", out, err)
			}
		})
	}
}
func TestNativeDiskSMARTRejectsMismatchAndOldLog(t *testing.T) {
	f, n := smartFixture(t)
	target := "disk:" + smartDiskID
	serial := "sibling"
	active := true
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n.tool = func(_ context.Context, _ string, a ...string) (string, error) {
		if a[0] == "-X" {
			active = false
			cancel()
			return "ok", nil
		}
		return smartSample(t, "ATA", serial, active, true, 42), nil
	}
	if _, err := n.DiskAdminVersion(ctx, smartAbort, target, nil); !errors.Is(err, ErrNotApplied) {
		t.Fatal("sibling's SMART serial accepted")
	}
	serial = "SER123"
	if _, err := n.ChangeDiskAdmin(WithGrant(ctx, smartAbort, []string{target}), smartAbort, target, nil); err == nil || errors.Is(err, ErrNotApplied) {
		t.Fatal("reported previous abort as current receipt", err)
	}
	f.put("/var/local/emhttp/disks.ini", strings.Replace(f.get("/var/local/emhttp/disks.ini"), "spindownDelay=\"0\"", "spindownDelay=\"15\"", 1))
	if _, err := n.DiskAdminVersion(t.Context(), smartStart, target, map[string]any{"test": "long"}); !errors.Is(err, ErrNotApplied) {
		t.Fatal("long test with enabled spindown")
	}
}
func TestNativeDiskSMARTSettingsAndTarget(t *testing.T) {
	f, n := smartFixture(t)
	cfg := "[neighbor]\nhotTemp=\"41\"\n[" + smartDiskID + "]\nhotTemp=\"43\"\nother=\"keep\"\n"
	f.put(smartOne, cfg)
	target := "disk:" + smartDiskID
	ctx := powerGrant(t, smartSettings, target)
	args := map[string]any{"hotTemp": "47", "maxTemp": "52"}
	if _, err := n.ChangeDiskAdmin(powerGrant(t, smartSettings, "host"), smartSettings, target, args); !errors.Is(err, ErrNotApplied) || f.get(smartOne) != cfg {
		t.Fatal("crossed disk grants")
	}
	ver, err := n.DiskAdminVersion(ctx, smartSettings, target, args)
	if err != nil {
		t.Fatal(err)
	}
	r, err := n.ChangeDiskAdmin(ctx, smartSettings, target, args)
	if err != nil || r.Values["hotTemp"] != "47" || r.Values["maxTemp"] != "52" {
		t.Fatal("thresholds", r, err)
	}
	if s := f.get(smartOne); !strings.Contains(s, "other=\"keep\"") || !strings.Contains(s, "[neighbor]\nhotTemp=\"41\"") {
		t.Fatal("unrelated settings were not preserved", s)
	}
	if next, err := n.DiskAdminVersion(ctx, smartSettings, target, args); err != nil || ver == next {
		t.Fatal("unchanged disk settings generation")
	}
	if _, err = n.ChangeDiskAdmin(ctx, smartSettings, target, map[string]any{"maxTemp": "30"}); !errors.Is(err, ErrNotApplied) {
		t.Fatal("critical below warning")
	}
	r, err = n.ChangeDiskAdmin(ctx, smartSettings, target, map[string]any{"hotTemp": ""})
	if err != nil || r.Values["hotTemp"] != "" {
		t.Fatal("failed to restore inheritance", err)
	}
	if _, err = n.ChangeDiskAdmin(powerGrant(t, smartSettings, "host"), smartSettings, "host", map[string]any{"hotTemp": "50"}); !errors.Is(err, ErrNotApplied) {
		t.Fatal("per-disk field accepted globally")
	}
	n.tool = func(_ context.Context, _ string, a ...string) (string, error) {
		if !slices.Equal(a, []string{"-j", "-i", "/dev/sdc"}) {
			t.Fatal(a)
		}
		return `{"serial_number":"SIBLING"}`, nil
	}
	if _, err = n.ChangeDiskAdmin(ctx, smartSettings, target, map[string]any{"smDevice": "sdc"}); !errors.Is(err, ErrNotApplied) {
		t.Fatal("unrelated disk route accepted")
	}
	r, err = n.ChangeDiskAdmin(powerGrant(t, smartSettings, "host"), smartSettings, "host", map[string]any{"smEvents": "5|9|197", "smType": "-d sat"})
	if err != nil || r.Values["smEvents"] != "5|9|197" || r.Values["smIndex"] != "3" {
		t.Fatal("global SMART settings", r, err)
	}
	r, err = n.ChangeDiskAdmin(powerGrant(t, smartSettings, "host"), smartSettings, "host", map[string]any{"smCustom": "190,195"})
	if err != nil || r.Values["smEvents"] != "5|197|190|195" || r.Values["smCustom"] != "190,195" {
		t.Fatal("custom attributes did not reach the monitor's event list", r, err)
	}
}
func TestNativeGlobalDiskSettings(t *testing.T) {
	f, n := smartFixture(t)
	ctx := powerGrant(t, globalDiskSettings, "host")
	const ini = "fsState=\"Started\"\nmdState=\"STARTED\"\nspindownDelay=\"0\"\n"
	f.put("/var/local/emhttp/var.ini", ini)
	f.put(globalDiskCfg, "spindownDelay=\"0\"\n")
	f.put(dynamixPowerConfig, "[display]\nunit=\"C\"\nhot=\"41\"\n")
	f.put(globalZFSConfig, "options zfs other=2 zfs_arc_max=123\n")
	f.put("/proc/meminfo", "MemTotal:       8388608 kB")
	f.put(zfsARCParameter, "123")
	calls := 0
	n.tool = func(_ context.Context, path string, a ...string) (string, error) {
		if path != emcmd || len(a) != 1 {
			t.Fatal("unexpected native tool")
		}
		v, e := url.ParseQuery(a[0])
		if e != nil || len(v) != 2 || v.Get("changeDisk") != "apply" || v.Get("spindownDelay") != "30" {
			t.Fatal("wrong emhttp command", v)
		}
		calls++
		f.put(globalDiskCfg, "spindownDelay=\"30\"\n")
		f.put("/var/local/emhttp/var.ini", strings.Replace(ini, "\"0\"", "\"30\"", 1))
		return "", nil
	}
	input := map[string]any{"spindownDelay": "30", "display_hot": "45", "zfs_arc_max": "1024"}
	before, err := n.DiskAdminVersion(ctx, globalDiskSettings, "host", input)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := n.ChangeDiskAdmin(ctx, globalDiskSettings, "host", input)
	if err != nil || calls != 1 || ref.Values["spindownDelay"] != "30" || ref.Values["display_hot"] != "45" || ref.Values["zfs_arc_max_runtime"] != "1024" {
		t.Fatal("disk setting read-back", ref, err)
	}
	if !strings.Contains(f.get(globalZFSConfig), "other=2") || !strings.Contains(f.get(dynamixPowerConfig), "unit=\"C\"") {
		t.Fatal("other config lost")
	}
	next, err := n.DiskAdminVersion(ctx, globalDiskSettings, "host", input)
	if err != nil || before == next {
		t.Fatal("stale global version")
	}
	if _, err = n.ChangeDiskAdmin(ctx, globalDiskSettings, "host", input); err != nil || calls != 1 {
		t.Fatal("idempotent request changed emhttp", err)
	}
	for k, v := range map[string]string{"defaultFsType": "bad", "display_warning": "101", "zfs_arc_max": "99999999999999", "poll_attributes": "1&cmdStart=Start", "unrelated": "true"} {
		if _, err = n.ChangeDiskAdmin(ctx, globalDiskSettings, "host", map[string]any{k: v}); !errors.Is(err, ErrNotApplied) || calls != 1 {
			t.Fatal("invalid option dispatched", k, err)
		}
	}
}

func TestNativeDiskListInternalBootAndUnassigned(t *testing.T) {
	f, n := smartFixture(t)
	const bootID = "QEMU_NVMe_Ctrl_TESTBOOT"
	boot := "[boot]\ntype=Cache\nbootPool=dedicated\nid=" + bootID + "\ndevice=nvme0n1\n"
	flash := "[flash]\ntype=Boot\nid=" + bootID + "\ndevice=nvme0n1\n"
	f.put("/var/local/emhttp/disks.ini", boot+flash)
	f.put("/var/local/emhttp/devs.ini", "[dev1]\nid="+smartDiskID+"\ndevice=sdb\n")
	f.put(smartOne, "["+smartDiskID+"]\nsmType=\"-d sat\"\n")
	bootRead := toolReply{[]string{nativeSmartctl, "-j", "-n", "standby,0", "-a", "/dev/nvme0"}, `{"serial_number":"TESTBOOT"}`, nil}
	ataRead := toolReply{[]string{nativeSmartctl, "-j", "-n", "standby,0", "-a", "-d", "sat", "/dev/sdb"}, `{"serial_number":"SER123"}`, nil}
	n.tool = mockTool(t, bootRead, ataRead, ataRead)
	list, err := n.Disks(t.Context(), "")
	if err != nil || len(list.Items) != 2 || list.Items[0].ID != bootID || list.Items[1].ID != smartDiskID {
		t.Fatalf("physical inventory: %+v, %v", list, err)
	}
	list, err = n.Disks(t.Context(), smartDiskID)
	if err != nil || len(list.Items) != 1 || list.Items[0].ID != smartDiskID {
		t.Fatalf("scoped inventory: %+v, %v", list, err)
	}
	if _, err = n.smartDisk(bootID); err == nil {
		t.Fatal("ambiguous protected boot target accepted for SMART writes")
	}
	n.tool = mockTool(t)
	f.put("/var/local/emhttp/disks.ini", boot+strings.Replace(flash, "nvme0n1", "nvme1n1", 1))
	if _, err = n.Disks(t.Context(), bootID); err == nil {
		t.Fatal("same ID on different devices accepted")
	}
	for _, report := range []string{`{"serial_number":"OTHER_DISK"}`, `{"smart_status":{"passed":true}}`} {
		wrong := ataRead
		wrong.reply = report
		n.tool = mockTool(t, wrong)
		if _, err = n.Disks(t.Context(), smartDiskID); err == nil {
			t.Fatal("unauthenticated drive identity returned through custom route")
		}
	}
}
