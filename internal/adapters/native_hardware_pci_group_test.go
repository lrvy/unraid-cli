package adapters

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativePCIGroupScopeAndReconciliation(t *testing.T) {
	f := newPCIFixture(t)
	n := NativeHardware{root: f.root}
	gpu, audio, bridge := "0000:08:00.0", "0000:08:00.1", "0000:00:1c.0"
	f.dev(gpu, "16", "gpu")
	f.dev(audio, "16", "snd")
	f.dev(bridge, "16", "pcieport")
	header := make([]byte, 64)
	header[0x0e] = 1
	f.put("/sys/bus/pci/devices/"+bridge+"/config", string(header))
	f.put("/sys/bus/pci/devices/"+audio+"/device", "0xabcd")
	legacy := "BIND=0000:05:00.0|0086:12ff\n"
	f.put(vfioConfig, legacy)
	args := map[string]any{"target": gpu, "enabled": true, "members": []any{audio, gpu}}
	keys := []string{"pci:" + gpu, "pci:" + audio}
	grant := WithGrant(t.Context(), pciVFIOAction, keys)
	for _, members := range [][]any{{gpu}, {audio}, {gpu, gpu}, {gpu, audio, bridge}, {gpu, audio, "0000:01:00.0"}} {
		bad := map[string]any{"target": gpu, "enabled": true, "members": members}
		if _, err := n.VFIOGroupVersion(t.Context(), keys[0], bad); !errors.Is(err, ErrNotApplied) {
			t.Fatal("accepted inaccurate endpoint list", members, err)
		}
	}
	for _, scopes := range [][]string{{keys[0]}, {"host"}, {keys[1], keys[0]}} {
		if _, err := n.ChangeVFIOGroup(WithGrant(t.Context(), pciVFIOAction, scopes), args); !errors.Is(err, ErrNotApplied) || f.get(vfioConfig) != legacy {
			t.Fatal("grant changed the wrong group", scopes, err)
		}
	}
	version, err := n.VFIOGroupVersion(t.Context(), keys[0], args)
	if err != nil {
		t.Fatal(err)
	}
	f.put("/sys/bus/pci/devices/"+audio+"/class", "0x040300")
	next, err := n.VFIOGroupVersion(t.Context(), keys[0], args)
	if err != nil || next == version {
		t.Fatal("primary version ignored sibling identity")
	}
	// An in-use sibling blocks the entire write before any settings are published.
	block := "/sys/bus/pci/devices/" + audio + "/block/disk"
	f.put(block+"/dev", "8:0")
	f.link("/sys/class/block/disk", filepath.Join(f.root, block))
	f.put("/var/local/emhttp/disks.ini", "[disk1]\ndevice=disk\n")
	if _, err := n.ChangeVFIOGroup(grant, args); !errors.Is(err, ErrNotApplied) || f.get(vfioConfig) != legacy {
		t.Fatal("partially changed occupied group", err)
	}
	f.put("/var/local/emhttp/disks.ini", "[flash]\n")
	out, err := n.ChangeVFIOGroup(grant, args)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[keys[0]]["group_identity"] == "" || out[keys[0]]["group_identity"] != out[keys[1]]["group_identity"] {
		t.Fatal("incomplete group receipts", out)
	}
	for _, key := range keys {
		if out[key]["reboot_required"] != true || out[key]["saved"] != true {
			t.Fatal("false live status", out[key])
		}
	}
	after := f.get(vfioConfig)
	if !strings.Contains(after, strings.TrimSpace(legacy)) || !strings.Contains(after, gpu+"|8086:1234") || !strings.Contains(after, audio+"|8086:abcd") || strings.Contains(after, bridge) {
		t.Fatal("unrelated bridge or entry modified", after)
	}
	f.put("/boot/config/vfio-pci.boot", after)
	f.put("/proc/sys/kernel/random/boot_id", "0d955657-4dd1-4161-ab20-27e22a49c029")
	for _, addr := range []string{gpu, audio} {
		driver := "/sys/bus/pci/devices/" + addr + "/driver"
		if err := os.Remove(filepath.Join(f.root, driver)); err != nil {
			t.Fatal(err)
		}
		f.link(driver, "/sys/bus/pci/drivers/vfio-pci")
	}
	for _, key := range keys {
		ev, done, err := n.VerifyVFIOBoot(t.Context(), key, out[key])
		if err != nil || !done || ev["group_identity"] != out[key]["group_identity"] {
			t.Fatal("missed later boot group", ev, done, err)
		}
	}
	f.dev("0000:08:00.2", "16", "third")
	if _, done, err := n.VerifyVFIOBoot(t.Context(), keys[0], out[keys[0]]); err == nil || done {
		t.Fatal("confirmed changed group")
	}
	args["enabled"] = false
	if _, err := n.ChangeVFIOGroup(grant, args); !errors.Is(err, ErrNotApplied) || f.get(vfioConfig) != after {
		t.Fatal("group membership drift did not block unbind", err)
	}
	if err := os.Remove(filepath.Join(f.root, "sys/kernel/iommu_groups/16/devices/0000:08:00.2")); err != nil {
		t.Fatal(err)
	}
	off, err := n.ChangeVFIOGroup(grant, args)
	if err != nil || f.get(vfioConfig) != legacy {
		t.Fatal("group unbind lost sibling settings", err, f.get(vfioConfig))
	}
	for _, key := range keys {
		if off[key]["saved"] != false || off[key]["reboot_required"] != true {
			t.Fatal("reported live unbind during the original boot", off[key])
		}
	}
}
