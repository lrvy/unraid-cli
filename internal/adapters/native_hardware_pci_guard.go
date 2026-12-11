package adapters

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

// The boot helper binds every endpoint (header type 0) in a group. A grant
// for one BDF cannot authorize any sibling endpoint.
func (n NativeHardware) checkSingleEndpoint(addr string) error {
	endpoints, err := n.vfioEndpoints(addr)
	if err != nil {
		return err
	}
	if len(endpoints) != 1 {
		return errors.New("VFIO boot helper also binds a sibling endpoint outside this grant")
	}
	return nil
}
func (n NativeHardware) vfioEndpoints(addr string) ([]string, error) {
	if !hwBDF.MatchString(addr) {
		return nil, errTarget
	}
	dir := n.hwPath("/sys/bus/pci/devices/" + addr)
	entries, err := os.ReadDir(filepath.Join(dir, "iommu_group/devices"))
	if err != nil {
		return nil, err
	}
	var endpoints []string
	for _, entry := range entries {
		id := entry.Name()
		if !hwBDF.MatchString(id) {
			return nil, errTarget
		}
		f, err := os.Open(n.hwPath("/sys/bus/pci/devices/" + id + "/config"))
		if err != nil {
			return nil, err
		}
		var b [1]byte
		_, err = f.ReadAt(b[:], 0x0e)
		f.Close()
		if err != nil {
			return nil, err
		}
		if b[0]&0x7f == 0 {
			endpoints = append(endpoints, id)
		}
	}
	if !slices.Contains(endpoints, addr) {
		return nil, errors.New("PCI endpoint missing from IOMMU group")
	}
	return endpoints, nil
}
func (n NativeHardware) checkPCIIdle(ctx context.Context, addr string) error {
	if !hwBDF.MatchString(addr) {
		return errTarget
	}
	disks, err := file(n.hwPath("/var/local/emhttp/disks.ini"))
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for _, row := range parseINI(disks) {
		if row["device"] != "" {
			used[row["device"]] = true
		}
	}
	mounts, err := file(n.hwPath("/proc/self/mountinfo"))
	if err != nil {
		return err
	}
	mounted := map[string]bool{}
	for _, line := range strings.Split(mounts, "\n") {
		f := strings.Fields(line)
		if len(f) >= 6 {
			mounted[f[2]] = true
		}
	}
	drives, err := os.ReadDir(n.hwPath("/sys/class/block"))
	if err != nil {
		return err
	}
	for _, d := range drives {
		p := n.hwPath("/sys/class/block/" + d.Name())
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			return err
		}
		if !slices.Contains(strings.Split(resolved, string(filepath.Separator)), addr) {
			continue
		}
		dev, err := file(filepath.Join(p, "dev"))
		if err != nil {
			return err
		}
		if used[d.Name()] || mounted[dev] {
			return errors.New("PCI device backs host storage")
		}
	}
	network, err := file(n.hwPath("/var/local/emhttp/network.ini"))
	if err != nil {
		return err
	}
	configured := map[string]bool{}
	for _, row := range parseINI(network) {
		for _, key := range []string{"BONDNICS", "BRNICS"} {
			for _, nic := range strings.Split(row[key], ",") {
				configured[strings.TrimSpace(nic)] = true
			}
		}
	}
	nics, err := os.ReadDir(n.hwPath("/sys/class/net"))
	if err != nil {
		return err
	}
	for _, nic := range nics {
		p := n.hwPath("/sys/class/net/" + nic.Name())
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			return err
		}
		if !slices.Contains(strings.Split(resolved, string(filepath.Separator)), addr) {
			continue
		}
		flags, err := file(filepath.Join(p, "flags"))
		if err != nil {
			return err
		}
		v, err := strconv.ParseUint(flags, 0, 32)
		if err != nil {
			return err
		}
		if configured[nic.Name()] || v&1 != 0 {
			return errors.New("PCI interface is in use by host networking")
		}
	}
	if err := n.checkOpenVFIO(addr); err != nil {
		return err
	}
	// An active VM may own a PCI device without a Linux network or block node.
	if _, err := os.Stat(n.hwPath("/var/run/libvirt/libvirt-sock")); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	active, err := n.tool.run(ctx, virsh, "list", "--uuid")
	if err != nil {
		return err
	}
	type pciAddressXML struct {
		Domain   string `xml:"domain,attr"`
		Bus      string `xml:"bus,attr"`
		Slot     string `xml:"slot,attr"`
		Function string `xml:"function,attr"`
	}
	for _, id := range strings.Fields(active) {
		if !(catalog.Action{Target: "vm"}).ValidScope("vm:" + id) {
			return errTarget
		}
		raw, err := n.tool.run(ctx, virsh, "dumpxml", id)
		if err != nil {
			return err
		}
		var domain struct {
			UUID    string `xml:"uuid"`
			Devices struct {
				Host []struct {
					Type string        `xml:"type,attr"`
					Addr pciAddressXML `xml:"source>address"`
				} `xml:"hostdev"`
				NIC []struct {
					Type string        `xml:"type,attr"`
					Addr pciAddressXML `xml:"source>address"`
				} `xml:"interface"`
			} `xml:"devices"`
		}
		if err = xml.Unmarshal([]byte(raw), &domain); err != nil || domain.UUID != id {
			return errTarget
		}
		var addrs []pciAddressXML
		for _, h := range domain.Devices.Host {
			if h.Type == "pci" {
				addrs = append(addrs, h.Addr)
			}
		}
		for _, h := range domain.Devices.NIC {
			if h.Type == "hostdev" {
				addrs = append(addrs, h.Addr)
			}
		}
		for _, a := range addrs {
			var v []uint64
			for _, field := range []string{a.Domain, a.Bus, a.Slot, a.Function} {
				i, err := strconv.ParseUint(field, 0, 16)
				if err != nil {
					return errTarget
				}
				v = append(v, i)
			}
			if fmt.Sprintf("%04x:%02x:%02x.%x", v[0], v[1], v[2], v[3]) == addr {
				return errors.New("PCI device is assigned to an active VM")
			}
		}
	}
	return nil
}

// Device assignment is also possible outside libvirt. A live VFIO group
// descriptor or VFIO cdev keeps userspace ownership across network changes.
func (n NativeHardware) checkOpenVFIO(addr string) error {
	row, err := n.pciRow(addr)
	if err != nil {
		return err
	}
	if row["driver"] != "vfio-pci" {
		return nil
	}
	paths := map[string]bool{"/dev/vfio/" + row["iommu_group"]: true}
	devs, err := filepath.Glob(n.hwPath("/sys/bus/pci/devices/" + addr + "/vfio-dev/vfio*"))
	if err != nil {
		return err
	}
	for _, dev := range devs {
		paths["/dev/vfio/devices/"+filepath.Base(dev)] = true
	}
	processes, err := os.ReadDir(n.hwPath("/proc"))
	if err != nil {
		return err
	}
	for _, proc := range processes {
		if _, e := strconv.ParseUint(proc.Name(), 10, 32); e != nil {
			continue
		}
		dir := n.hwPath("/proc/" + proc.Name() + "/fd")
		fds, e := os.ReadDir(dir)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return e
		}
		for _, fd := range fds {
			device, e := os.Readlink(filepath.Join(dir, fd.Name()))
			if errors.Is(e, os.ErrNotExist) {
				continue
			}
			if e != nil {
				return e
			}
			if paths[device] {
				return errors.New("PCI device has an open VFIO descriptor")
			}
		}
	}
	return nil
}
