package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func hwFixtureLink(t *testing.T, n NativeHardware, name, value string) {
	t.Helper()
	dest := n.hwPath(name)
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(value, dest); err != nil {
		t.Fatal(err)
	}
}
func TestNativeHardwareReports(t *testing.T) {
	f := newPowerFixture(t)
	n := NativeHardware{root: f.root}
	ctx := t.Context()
	for _, read := range []func(context.Context) (Fields, error){n.Sensors, n.USB} {
		v, err := read(ctx)
		if err != nil || len(v.Values) != 0 {
			t.Fatal(v, err)
		}
	}
	missing, err := n.pciReport()
	if err != nil || missing.Available || missing.Reason == "" {
		t.Fatal(missing, err)
	}
	f.put("/sys/class/hwmon/hwmon0/temp1_input", "41111")
	f.put("/sys/bus/usb/devices/2-1/idVendor", "1234")
	f.put("/sys/bus/usb/devices/2-1/idProduct", "5678")
	v, err := n.Sensors(ctx)
	if err != nil || v.Values["hwmon0/temp1_input"] != "41111" {
		t.Fatal(v, err)
	}
	v, err = n.USB(ctx)
	if err != nil || v.Values["2-1"] != "1234:5678" {
		t.Fatal(v, err)
	}
	const pci = "/sys/bus/pci/devices/0000:02:01.0/"
	for k, val := range map[string]string{"vendor": "0x1234", "device": "0x5678", "class": "0x020000"} {
		f.put(pci+k, val)
	}
	hwFixtureLink(t, n, pci+"driver", "../../../drivers/netdriver")
	hwFixtureLink(t, n, pci+"iommu_group", "../../../../kernel/iommu_groups/18")
	report, err := n.HardwareReport(ctx, "hardware.pci.devices.get")
	if err != nil || len(report.Items) != 1 || report.Items[0]["driver"] != "netdriver" || report.Items[0]["iommu_group"] != "18" {
		t.Fatal(report, err)
	}
	f.put("/proc/20/status", "Name:\tfixture\nPid:\t20\nState:\tS (sleeping)\n")
	f.put("/proc/20/cmdline", "private-argument")
	report, err = n.HardwareReport(ctx, "hardware.processes.get")
	raw, _ := json.Marshal(report)
	if err != nil || len(report.Items) != 1 || report.Items[0]["name"] != "fixture" || strings.Contains(string(raw), "private-argument") {
		t.Fatal(report, err)
	}
	n.tool = mockTool(t, toolReply{[]string{"/usr/sbin/lshw", "-xml", "-sanitize", "-quiet"}, "<list><node id='cpu'/></list>", nil}, toolReply{[]string{"/usr/sbin/lshw", "-xml", "-sanitize", "-quiet"}, "<list><node>", nil})
	report, err = n.HardwareReport(ctx, "hardware.hardware_profile.get")
	if err != nil || !report.Available || !strings.Contains(report.ProfileXML, "cpu") {
		t.Fatal(report, err)
	}
	if _, err = n.HardwareReport(ctx, "hardware.hardware_profile.get"); err == nil {
		t.Fatal("truncated lshw document accepted")
	}
}
func TestNativeHardwareAPCFallback(t *testing.T) {
	f := newPowerFixture(t)
	f.put("/var/run/apcupsd.pid", "23")
	f.put("/proc/23/comm", "apcupsd")
	n := NativeHardware{root: f.root, tool: mockTool(t, toolReply{[]string{"/usr/bin/upsc", "-l", "localhost"}, "", errors.New("NUT absent")}, toolReply{[]string{"/sbin/apcaccess", "status"}, "STATUS   : ONLINE\nBCHARGE  : 100.0 Percent\nSERIALNO : private", nil})}
	u, err := n.UPS(t.Context())
	if err != nil || !u.Available || len(u.Values) != 2 || u.Values["STATUS"] != "ONLINE" {
		t.Fatal(u, err)
	}
}
func TestNativeHardwareDriverIndex(t *testing.T) {
	f := newPowerFixture(t)
	n := NativeHardware{root: f.root}
	f.put("/proc/sys/kernel/osrelease", "6.12.0")
	f.put("/proc/modules", "net_mod 16384 0 - Live 0x00")
	f.put("/lib/modules/6.12.0/modules.order", "kernel/drivers/net-mod.ko.xz\nkernel/drivers/audio-mod.ko.zst")
	f.put("/lib/modules/6.12.0/modules.builtin", "kernel/drivers/builtin_mod.ko")
	f.put(driverIndex, `{"stale":{"modname":"stale","state":"Available"}}`)
	r, err := n.HardwareReport(t.Context(), "hardware.drivers.get")
	if err != nil || len(r.Items) != 3 || r.Items[0]["state"] != "available" || r.Items[1]["state"] != "builtin" || r.Items[2]["state"] != "loaded" {
		t.Fatal(r, err)
	}
	ctx := powerGrant(t, "hardware.drivers.rebuild", "host")
	const action = "hardware.drivers.rebuild"
	n.tool = func(context.Context, string, ...string) (string, error) {
		t.Fatal("unexpected dispatch")
		return "", nil
	}
	if _, err = n.ChangeHardware(t.Context(), action, "host", nil); !errors.Is(err, ErrNotApplied) {
		t.Fatal("missing native grant")
	}
	old, err := n.HardwareVersion(ctx, action, "host", nil)
	if err != nil {
		t.Fatal(err)
	}
	call := 0
	n.tool = func(_ context.Context, path string, args ...string) (string, error) {
		if path != driverBuilder || len(args) != 0 {
			t.Fatal(path, args)
		}
		call++
		if call == 1 {
			return "", nil
		}
		f.put(driverIndex, `{"":{"modname":null,"state":null},"net_mod":{"modname":"net_mod","state":"Inuse"}}`)
		stamp := time.Now().Add(time.Second)
		if err := os.Chtimes(n.hwPath(driverIndex), stamp, stamp); err != nil {
			t.Fatal(err)
		}
		return "", nil
	}
	if _, err = n.ChangeHardware(ctx, action, "host", nil); err == nil {
		t.Fatal("existing stale index confirmed rebuild")
	}
	ev, err := n.ChangeHardware(ctx, action, "host", nil)
	if err != nil || ev["module_count"] != 1 {
		t.Fatal(ev, err)
	}
	now, err := n.HardwareVersion(ctx, action, "host", nil)
	if err != nil || old == now {
		t.Fatal("unchanged index generation")
	}
	if err = os.Remove(n.hwPath(driverIndex)); err != nil {
		t.Fatal(err)
	}
	hwFixtureLink(t, n, driverIndex, "other")
	if _, err = n.ChangeHardware(ctx, action, "host", nil); err == nil || call != 2 {
		t.Fatal("linked cache path accepted")
	}
}
func TestNativeHardwareVFSettings(t *testing.T) {
	f := newPowerFixture(t)
	n := NativeHardware{root: f.root}
	ctx := t.Context()
	const addr = "0000:03:00.1"
	const pf = "0000:03:00.0"
	const root = "/sys/bus/pci/devices/"
	for k, v := range map[string]string{"vendor": "0x1234", "device": "0x5678", "class": "0x020000"} {
		f.put(root+addr+"/"+k, v)
	}
	hwFixtureLink(t, n, root+addr+"/physfn", "../"+pf)
	hwFixtureLink(t, n, root+addr+"/driver", "../../drivers/testnet")
	hwFixtureLink(t, n, root+pf+"/virtfn0", "../"+addr)
	for _, dir := range []string{root + pf + "/net/eth3", "/sys/class/block", "/sys/class/net"} {
		if err := os.MkdirAll(n.hwPath(dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	const sibling = "0000:03:00.2|1234:5678|0x02|0|02:00:00:00:00:02"
	f.put(vfDefaults, "VFSETTINGS="+sibling+"\n")
	f.put("/proc/self/mountinfo", "")
	f.put("/var/local/emhttp/network.ini", "")
	f.put("/var/local/emhttp/disks.ini", "")
	live := "02:00:00:00:00:01"
	calls := 0
	applyMAC := false
	n.tool = func(_ context.Context, path string, args ...string) (string, error) {
		if path == "/sbin/ip" && slices.Equal(args, []string{"-j", "-d", "link", "show", "dev", "eth3"}) {
			return `[{"ifname":"eth3","vfinfo_list":[{"vf":0,"address":"` + live + `"}]}]`, nil
		}
		if path == "/usr/bin/php" && slices.Equal(args, []string{"-d", "short_open_tag=1", "-r", applyVFSettings, "--", addr, "original", "02:00:00:00:00:03"}) {
			calls++
			if applyMAC {
				live = "02:00:00:00:00:03"
			}
			return "", nil
		}
		t.Fatal(path, args)
		return "", nil
	}
	const action = "hardware.sriov.update"
	key := "pci:" + addr
	args := map[string]any{"target": addr, "vfio": false, "mac": "02:00:00:00:00:03"}
	if _, err := n.HardwareVersion(ctx, action, key, args); err != nil {
		t.Fatal(err)
	}
	if _, err := n.ChangeHardware(powerGrant(t, action, "pci:"+pf), action, key, args); !errors.Is(err, ErrNotApplied) {
		t.Fatal("grant mismatch allowed")
	}
	ctx = powerGrant(t, action, key)
	if _, err := n.ChangeHardware(ctx, action, key, args); err == nil || calls != 1 {
		t.Fatal("acknowledgement without MAC readback accepted", err)
	}
	applyMAC = true
	ev, err := n.ChangeHardware(ctx, action, key, args)
	if err != nil || ev["driver"] != "testnet" || ev["mac"] != live || !strings.Contains(f.get(vfDefaults), sibling) || calls != 2 {
		t.Fatal(ev, err)
	}
}
