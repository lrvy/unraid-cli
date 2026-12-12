package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type pciFixture struct{ powerFixture }

func newPCIFixture(t *testing.T) pciFixture {
	f := pciFixture{newPowerFixture(t)}
	for _, dir := range []string{"/sys/class/block", "/sys/class/net", "/boot/config"} {
		if err := os.MkdirAll(filepath.Join(f.root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.put("/proc/self/mountinfo", "1 0 0:1 / / rw - rootfs rootfs rw")
	f.put("/var/local/emhttp/network.ini", "[eth0]\n")
	f.put("/var/local/emhttp/disks.ini", "[flash]\n")
	return f
}
func (f pciFixture) link(name, target string) {
	f.t.Helper()
	path := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		f.t.Fatal(err)
	}
}
func (f pciFixture) dev(addr, group, driver string) {
	f.t.Helper()
	base := "/sys/bus/pci/devices/" + addr
	f.put(base+"/config", strings.Repeat("\x00", 64))
	f.put(base+"/class", "0x020000")
	f.put(base+"/vendor", "0x8086")
	f.put(base+"/device", "0x1234")
	groupDir := "/sys/kernel/iommu_groups/" + group
	f.link(base+"/iommu_group", filepath.Join(f.root, groupDir))
	f.link(groupDir+"/devices/"+addr, filepath.Join(f.root, base))
	if driver != "" {
		f.link(base+"/driver", filepath.Join(f.root, "sys/bus/pci/drivers", driver))
	}
}
func TestNativePCIVFIOBoot(t *testing.T) {
	f := newPCIFixture(t)
	addr := "0000:07:00.0"
	target := "pci:" + addr
	f.dev(addr, "17", "igb")
	ctx := powerGrant(t, pciVFIOAction, target)
	n := NativeHardware{root: f.root}
	args := map[string]any{"enabled": true, "target": addr}
	old := "BIND=03:00.0|1234:abcd\n"
	f.put(vfioConfig, old)
	if _, err := n.UpdatePCI(powerGrant(t, pciVFIOAction, "host"), pciVFIOAction, target, args); err == nil || f.get(vfioConfig) != old {
		t.Fatal("unscoped PCI write")
	}
	version, err := n.PCIVersion(ctx, pciVFIOAction, target, args)
	if err != nil || version == "" {
		t.Fatal("preflight", err)
	}
	ev, err := n.UpdatePCI(ctx, pciVFIOAction, target, args)
	if err != nil || ev["reboot_required"] != true || ev["live_driver"] != "igb" {
		t.Fatal("receipt", ev, err)
	}
	want := "BIND=03:00.0|1234:abcd " + addr + "|8086:1234\n"
	if f.get(vfioConfig) != want {
		t.Fatal("sibling boot settings changed", f.get(vfioConfig))
	}
	pendingBoot := f.get(vfioConfig)
	f.put("/boot/config/vfio-pci.boot", pendingBoot)
	dir := filepath.Join(f.root, "sys/bus/pci/devices", addr, "driver")
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	f.link("/sys/bus/pci/devices/"+addr+"/driver", "/sys/bus/pci/drivers/vfio-pci")
	if _, done, err := n.VerifyVFIOBoot(ctx, target, ev); err != nil || done {
		t.Fatal("confirmed same boot")
	}
	f.put("/proc/sys/kernel/random/boot_id", "1d047c3b-a903-46d4-b161-aebbb71877ad")
	after, done, err := n.VerifyVFIOBoot(ctx, target, ev)
	if err != nil || !done || after["live_driver"] != "vfio-pci" {
		t.Fatal("real driver not confirmed", after, err)
	}
	f.put("/sys/bus/pci/devices/"+addr+"/device", "0x1235")
	if _, done, err := n.VerifyVFIOBoot(ctx, target, ev); err == nil || done {
		t.Fatal("replacement hardware accepted")
	}
}
func TestNativePCIRefusesOccupiedOrSharedGroup(t *testing.T) {
	for _, kind := range []string{"endpoint", "network", "storage", "vm"} {
		t.Run(kind, func(t *testing.T) {
			f := newPCIFixture(t)
			addr := "0000:08:00.0"
			f.dev(addr, "9", "igb")
			base := "/sys/bus/pci/devices/" + addr
			n := NativeHardware{root: f.root}
			switch kind {
			case "endpoint":
				f.dev("0000:08:00.1", "9", "audio")
			case "network":
				nic := base + "/net/eth4"
				f.put(nic+"/flags", "0x1003")
				f.link("/sys/class/net/eth4", filepath.Join(f.root, nic))
			case "storage":
				disk := base + "/blk/sdb"
				f.put(disk+"/dev", "8:16")
				f.link("/sys/class/block/sdb", filepath.Join(f.root, disk))
				f.put("/var/local/emhttp/disks.ini", "[disk1]\ndevice=\"sdb\"")
			case "vm":
				f.put("/var/run/libvirt/libvirt-sock", "")
				id := "1d047c3b-a903-46d4-b161-aebbb71877ad"
				n.tool = func(_ context.Context, cmd string, a ...string) (string, error) {
					if cmd != virsh {
						t.Fatal("unexpected tool")
					}
					if slices.Equal(a, []string{"list", "--uuid"}) {
						return id, nil
					}
					if !slices.Equal(a, []string{"dumpxml", id}) {
						t.Fatal("unexpected domain read")
					}
					return "<domain><uuid>" + id + "</uuid><devices><hostdev type='pci'><source><address domain='0x0000' bus='0x08' slot='0x00' function='0x0'/></source></hostdev></devices></domain>", nil
				}
			}
			target := "pci:" + addr
			args := map[string]any{"enabled": true}
			if _, err := n.UpdatePCI(powerGrant(t, pciVFIOAction, target), pciVFIOAction, target, args); !errors.Is(err, ErrNotApplied) {
				t.Fatal("used endpoint changed", err)
			}
			if _, err := os.Stat(filepath.Join(f.root, vfioConfig)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("changed boot settings")
			}
		})
	}
}
func TestNativePCISRCount(t *testing.T) {
	f := newPCIFixture(t)
	addr := "0000:06:00.0"
	base := "/sys/bus/pci/devices/" + addr
	target := "pci:" + addr
	f.dev(addr, "11", "igb")
	f.put(base+"/sriov_totalvfs", "4")
	f.put(base+"/sriov_numvfs", "0")
	f.put(base+"/net/ethPF/.fixture", "")
	ctx := powerGrant(t, pciSRIOVAction, target)
	calls := 0
	n := NativeHardware{root: f.root, tool: func(_ context.Context, cmd string, a ...string) (string, error) {
		if cmd == "/sbin/ip" && slices.Equal(a, []string{"-j", "-d", "link", "show", "dev", "ethPF"}) {
			return `[{"ifname":"ethPF","vfinfo_list":[{"vf":0,"address":"02:00:00:00:00:01"},{"vf":1,"address":"02:00:00:00:00:02"}]}]`, nil
		}
		if cmd != "/usr/local/sbin/sriov-setvfs.sh" || len(a) != 3 || a[0] != addr || a[1] != "8086:1234" {
			t.Fatalf("unexpected VF change: %s %v", cmd, a)
		}
		calls++
		if a[2] == "2" {
			for i := 0; i < 2; i++ {
				vf := fmt.Sprintf("0000:07:00.%d", i)
				f.dev(vf, strconv.Itoa(12+i), "igbvf")
				f.link(base+"/virtfn"+strconv.Itoa(i), "../"+vf)
				f.link("/sys/bus/pci/devices/"+vf+"/physfn", "../"+addr)
			}
		} else if a[2] == "0" {
			for i := 0; i < 2; i++ {
				if err := os.Remove(filepath.Join(f.root, base, "virtfn"+strconv.Itoa(i))); err != nil {
					t.Fatal(err)
				}
			}
		} else {
			return "", errors.New("simulated kernel refusal")
		}
		f.put(base+"/sriov_numvfs", a[2])
		return "", nil
	}}
	if _, err := n.PowerVersion(ctx, hwIsolation, target, map[string]any{"cpus": "1"}); !errors.Is(err, ErrNotApplied) {
		t.Fatal("wrong action scope accepted")
	}
	for _, bad := range []any{float64(-1), float64(8), 0.5, "1"} {
		if _, err := n.PCIVersion(ctx, pciSRIOVAction, target, map[string]any{"count": bad}); !errors.Is(err, ErrNotApplied) {
			t.Fatal("invalid VF count", bad, err)
		}
	}
	f.put(sriovConfig, "VFS=0000:05:00.0|1234:abcd|1\n")
	out, err := n.UpdatePCI(ctx, pciSRIOVAction, target, map[string]any{"count": float64(2)})
	if err != nil || out["live_count"] != 2 || out["saved_count"] != 2 || len(out["virtual_functions"].([]sriovFunction)) != 2 || out["virtual_functions"].([]sriovFunction)[1].MAC != "02:00:00:00:00:02" || calls != 1 {
		t.Fatal("creation", err, out)
	}
	if !strings.Contains(f.get(sriovConfig), "0000:05:00.0|1234:abcd|1") {
		t.Fatal("unrelated PF lost")
	}
	vfNIC := "/sys/bus/pci/devices/0000:07:00.0/net/ethVF"
	f.put(vfNIC+"/flags", "0x1")
	f.link("/sys/class/net/ethVF", filepath.Join(f.root, vfNIC))
	if _, err = n.UpdatePCI(ctx, pciSRIOVAction, target, map[string]any{"count": float64(0)}); !errors.Is(err, ErrNotApplied) || calls != 1 {
		t.Fatal("removed active VF", err)
	}
	f.put(vfNIC+"/flags", "0x0")
	if _, err = n.UpdatePCI(ctx, pciSRIOVAction, target, map[string]any{"count": float64(3)}); err == nil || errors.Is(err, ErrNotApplied) || calls != 3 {
		t.Fatal("partial VF resize claimed safe to retry", err, calls)
	}
	if !strings.Contains(f.get(sriovConfig), addr+"|8086:1234|2") {
		t.Fatal("failed live resize published to boot config")
	}
	f.put(base+"/sriov_totalvfs", "")
	if _, err := n.PCIVersion(ctx, pciSRIOVAction, target, map[string]any{"count": float64(1)}); !errors.Is(err, ErrNotApplied) {
		t.Fatal("absent capability treated as available")
	}
}
