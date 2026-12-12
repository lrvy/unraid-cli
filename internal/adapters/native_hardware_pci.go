package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	pciVFIOAction  = "hardware.pci.vfio.update"
	pciSRIOVAction = "hardware.sriov.update"
	vfioConfig     = "/boot/config/vfio-pci.cfg"
	sriovConfig    = "/boot/config/sriov.cfg"
)

var pciVD = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{4}$`)

func fullBDF(value string) string {
	if len(value) == 7 {
		value = "0000:" + value
	}
	if hwBDF.MatchString(value) {
		return value
	}
	return ""
}
func rowVD(row map[string]string) string {
	return strings.TrimPrefix(row["vendor"], "0x") + ":" + strings.TrimPrefix(row["device"], "0x")
}

type pciSettings struct {
	file          powerFile
	key, addr, vd string
	entries       []string
	selected      int
}

func (s pciSettings) replace(want string) []byte {
	entries := slices.Clone(s.entries)
	if s.selected >= 0 {
		if want == "" {
			entries = slices.Delete(entries, s.selected, s.selected+1)
		} else {
			entries[s.selected] = want
		}
	} else if want != "" {
		entries = append(entries, want)
	}
	return []byte(s.key + "=" + strings.Join(entries, " ") + "\n")
}
func (n NativeHardware) pciConfig(name, key, addr, vd string) (pciSettings, error) {
	f, err := readPowerFile(n.hwPath(name), true)
	s := pciSettings{file: f, key: key, addr: addr, vd: vd, selected: -1}
	if err != nil {
		return s, err
	}
	raw := strings.TrimSpace(string(f.bytes))
	if raw == "" {
		return s, nil
	}
	raw, ok := strings.CutPrefix(raw, key+"=")
	if !ok || strings.ContainsAny(raw, "\r\n") {
		return s, errors.New("ambiguous PCI boot settings")
	}
	if len(raw) > 1 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		raw = raw[1 : len(raw)-1]
	}
	s.entries = strings.Fields(raw)
	for i, entry := range s.entries {
		parts := strings.Split(strings.ToLower(entry), "|")
		var address, identity string
		switch key {
		case "BIND":
			if len(parts) < 1 || len(parts) > 2 {
				return s, errTarget
			}
			for _, value := range parts {
				if b := fullBDF(value); b != "" && address == "" {
					address = b
				} else if pciVD.MatchString(value) && identity == "" {
					identity = value
				} else {
					return s, errTarget
				}
			}
			if address == "" && identity == vd {
				return s, errors.New("global PCI ID binding conflicts with scoped boot setting")
			}
		case "VFS":
			if len(parts) != 3 || fullBDF(parts[0]) == "" || !pciVD.MatchString(parts[1]) {
				return s, errTarget
			}
			cnt, err := strconv.Atoi(parts[2])
			if err != nil || cnt < 0 || cnt > 65535 {
				return s, errTarget
			}
			address, identity = fullBDF(parts[0]), parts[1]
		}
		if address == addr {
			if s.selected >= 0 || identity != "" && identity != vd {
				return s, errors.New("saved PCI entry is duplicated or names a different device")
			}
			s.selected = i
		}
	}
	return s, nil
}
func (n NativeHardware) PCIVersion(ctx context.Context, action, target string, args map[string]any) (string, error) {
	p, err := n.pciOperation(ctx, action, target, args)
	if err != nil {
		return "", errors.Join(ErrNotApplied, err)
	}
	data, err := json.Marshal(p.state)
	if err != nil {
		return "", err
	}
	return hash(string(data)), nil
}
func (n NativeHardware) UpdatePCI(ctx context.Context, action, target string, args map[string]any) (map[string]any, error) {
	if err := authorize(ctx, action, target); err != nil {
		return nil, err
	}
	p, err := n.pciOperation(ctx, action, target, args)
	if err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	return p.apply(ctx)
}
func (n NativeHardware) pciOperation(ctx context.Context, action, target string, args map[string]any) (powerOperation, error) {
	addr, ok := strings.CutPrefix(target, "pci:")
	if !ok || !hwBDF.MatchString(addr) || args["target"] != nil && args["target"] != addr {
		return powerOperation{}, errTarget
	}
	row, err := n.pciRow(addr)
	if err != nil {
		return powerOperation{}, err
	}
	if _, err = strconv.ParseUint(row["iommu_group"], 10, 32); err != nil {
		return powerOperation{}, errors.New("IOMMU group unavailable")
	}
	boot, err := file(n.hwPath("/proc/sys/kernel/random/boot_id"))
	if err != nil || boot == "" {
		return powerOperation{}, errTarget
	}
	switch action {
	case pciVFIOAction:
		enabled, ok := args["enabled"].(bool)
		if !ok {
			return powerOperation{}, errTarget
		}
		return n.prepareVFIO(ctx, boot, row, enabled)
	case pciSRIOVAction:
		count, ok := args["count"].(float64)
		if !ok || count < 0 || count > 65535 || math.Trunc(count) != count {
			return powerOperation{}, errTarget
		}
		return n.prepareVFs(ctx, boot, row, int(count))
	default:
		return powerOperation{}, errTarget
	}
}
func vfioEvidence(boot string, row map[string]string, desired, saved, atBoot bool) map[string]any {
	driver := row["driver"]
	satisfied := driver == "vfio-pci"
	return map[string]any{"address": row["address"], "vendor_device": rowVD(row), "enabled": desired, "saved": saved, "live_driver": driver, "boot_id": boot, "reboot_required": saved != desired || atBoot != desired || satisfied != desired}
}
func (n NativeHardware) vfioDeviceIdle(ctx context.Context, row map[string]string, enabled bool) error {
	addr, vd := row["address"], rowVD(row)
	base := n.hwPath("/sys/bus/pci/devices/" + addr)
	if pf, e := hwLink(base, "physfn"); e != nil || pf != "" {
		return errors.New("use SR-IOV settings to bind a virtual function created later in boot")
	}
	if enabled {
		num, e := file(filepath.Join(base, "sriov_numvfs"))
		if e == nil && num != "0" || e != nil && !errors.Is(e, os.ErrNotExist) {
			return errors.New("physical function has active or unknown virtual functions")
		}
		savedVFs, e := n.pciConfig(sriovConfig, "VFS", addr, vd)
		if e != nil || savedVFs.selected >= 0 {
			return errors.New("saved virtual functions require the physical driver")
		}
	}
	return n.checkPCIIdle(ctx, addr)
}
func (n NativeHardware) prepareVFIO(ctx context.Context, boot string, row map[string]string, enabled bool) (powerOperation, error) {
	addr, vd := row["address"], rowVD(row)
	if err := n.checkSingleEndpoint(addr); err != nil {
		return powerOperation{}, err
	}
	if err := n.vfioDeviceIdle(ctx, row, enabled); err != nil {
		return powerOperation{}, err
	}
	cfg, err := n.pciConfig(vfioConfig, "BIND", addr, vd)
	if err != nil {
		return powerOperation{}, err
	}
	bootConfig, err := n.pciConfig("/boot/config/vfio-pci.boot", "BIND", addr, vd)
	if err != nil {
		return powerOperation{}, err
	}
	value := ""
	if enabled {
		value = addr + "|" + vd
	}
	return powerOperation{[]any{boot, row, hash(string(cfg.file.bytes)), hash(string(bootConfig.file.bytes))}, func(context.Context) (map[string]any, error) {
		if (cfg.selected >= 0) != enabled || enabled && cfg.entries[cfg.selected] != value {
			if err := cfg.file.write(cfg.replace(value)); err != nil {
				return nil, err
			}
		}
		saved, err := n.pciConfig(vfioConfig, "BIND", addr, vd)
		if err != nil || (saved.selected >= 0) != enabled {
			return nil, errors.New("VFIO boot settings differ")
		}
		actual, err := n.pciRow(addr)
		if err != nil || rowVD(actual) != vd || actual["iommu_group"] != row["iommu_group"] {
			return nil, errors.New("PCI device changed")
		}
		return vfioEvidence(boot, actual, enabled, saved.selected >= 0, bootConfig.selected >= 0), nil
	}}, nil
}
func (n NativeHardware) VerifyVFIOBoot(ctx context.Context, target string, prior map[string]any) (map[string]any, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	addr, ok := strings.CutPrefix(target, "pci:")
	if !ok || !hwBDF.MatchString(addr) || prior["address"] != addr {
		return nil, false, errTarget
	}
	enabled, ok := prior["enabled"].(bool)
	oldBoot, bok := prior["boot_id"].(string)
	if !ok || !bok || oldBoot == "" {
		return nil, false, errTarget
	}
	boot, err := file(n.hwPath("/proc/sys/kernel/random/boot_id"))
	if err != nil || boot == "" {
		return nil, false, errTarget
	}
	row, err := n.pciRow(addr)
	if err != nil || prior["vendor_device"] != rowVD(row) {
		return nil, false, errors.New("PCI identity changed")
	}
	saved, err := n.pciConfig(vfioConfig, "BIND", addr, rowVD(row))
	if err != nil {
		return nil, false, err
	}
	atBoot, err := n.pciConfig("/boot/config/vfio-pci.boot", "BIND", addr, rowVD(row))
	if err != nil {
		return nil, false, err
	}
	ev := vfioEvidence(boot, row, enabled, saved.selected >= 0, atBoot.selected >= 0)
	if raw, ok := prior["group_identity"]; ok {
		signature, ok := raw.(string)
		if !ok || signature == "" {
			return nil, false, errTarget
		}
		topology, e := n.vfioTopology(addr)
		if e != nil || topology.signature != signature {
			return nil, false, errors.New("affected PCI group membership or device identity changed")
		}
		ev["group_identity"] = signature
	}
	return ev, boot != oldBoot && ev["reboot_required"] == false, nil
}

type sriovFunction struct {
	Index   int    `json:"index"`
	Address string `json:"address"`
	Driver  string `json:"driver,omitempty"`
	MAC     string `json:"mac,omitempty"`
}

func (n NativeHardware) vfList(ctx context.Context, pf string) ([]sriovFunction, error) {
	dir := n.hwPath("/sys/bus/pci/devices/" + pf)
	paths, err := filepath.Glob(filepath.Join(dir, "virtfn*"))
	if err != nil {
		return nil, err
	}
	out := make([]sriovFunction, 0, len(paths))
	for _, p := range paths {
		idx, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(p), "virtfn"))
		if err != nil || idx < 0 {
			return nil, errTarget
		}
		link, err := os.Readlink(p)
		if err != nil {
			return nil, err
		}
		bdf := filepath.Base(link)
		row, err := n.pciRow(bdf)
		if err != nil {
			return nil, err
		}
		owner, err := hwLink(n.hwPath("/sys/bus/pci/devices/"+bdf), "physfn")
		if err != nil || owner != pf {
			return nil, errors.New("VF does not belong to selected PF")
		}
		out = append(out, sriovFunction{Index: idx, Address: bdf, Driver: row["driver"]})
	}
	slices.SortFunc(out, func(a, b sriovFunction) int { return a.Index - b.Index })
	for i, f := range out {
		if i != f.Index {
			return nil, errors.New("invalid VF indexes")
		}
	}
	if len(out) == 0 {
		return out, nil
	}
	ifaces, err := os.ReadDir(filepath.Join(dir, "net"))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, iface := range ifaces {
		if !safe(iface.Name()) {
			return nil, errTarget
		}
		data, err := n.tool.run(ctx, "/sbin/ip", "-j", "-d", "link", "show", "dev", iface.Name())
		if err != nil {
			return nil, err
		}
		var links []struct {
			Name string `json:"ifname"`
			VFs  []struct {
				Index *int   `json:"vf"`
				MAC   string `json:"address"`
			} `json:"vfinfo_list"`
		}
		if err = json.Unmarshal([]byte(data), &links); err != nil || len(links) != 1 || links[0].Name != iface.Name() {
			return nil, errTarget
		}
		for _, vf := range links[0].VFs {
			if vf.Index == nil || *vf.Index < 0 || *vf.Index >= len(out) || !pciVFMac.MatchString(strings.ToLower(vf.MAC)) || out[*vf.Index].MAC != "" {
				return nil, errTarget
			}
			out[*vf.Index].MAC = strings.ToLower(vf.MAC)
		}
	}
	return out, nil
}
func (n NativeHardware) vfCounts(addr string) (int, int, error) {
	base := n.hwPath("/sys/bus/pci/devices/" + addr)
	var values []int
	for _, key := range []string{"sriov_totalvfs", "sriov_numvfs"} {
		s, err := file(filepath.Join(base, key))
		if err != nil {
			return 0, 0, errors.New("SR-IOV physical function unavailable")
		}
		v, err := strconv.ParseUint(s, 10, 16)
		if err != nil {
			return 0, 0, errTarget
		}
		values = append(values, int(v))
	}
	if values[0] < 1 || values[1] > values[0] {
		return 0, 0, errTarget
	}
	return values[0], values[1], nil
}
func (n NativeHardware) prepareVFs(ctx context.Context, boot string, row map[string]string, want int) (powerOperation, error) {
	addr, vd := row["address"], rowVD(row)
	if want > 0 {
		bootVFIO, e := n.pciConfig(vfioConfig, "BIND", addr, vd)
		if e != nil || bootVFIO.selected >= 0 || row["driver"] == "" || row["driver"] == "vfio-pci" {
			return powerOperation{}, errors.New("physical function requires its native driver at boot")
		}
	}
	max, current, err := n.vfCounts(addr)
	if err != nil || want > max {
		return powerOperation{}, errors.Join(errTarget, err)
	}
	if _, err := os.Lstat(n.hwPath("/boot/config/sriov_disabled")); !errors.Is(err, os.ErrNotExist) {
		return powerOperation{}, errors.New("SR-IOV boot processing disabled or unknown")
	}
	cfg, err := n.pciConfig(sriovConfig, "VFS", addr, vd)
	if err != nil {
		return powerOperation{}, err
	}
	settings, err := readPowerFile(n.hwPath("/boot/config/sriovvfs.cfg"), true)
	if err != nil {
		return powerOperation{}, err
	}
	defaults, err := parseVFDefaults(settings.bytes)
	if err != nil {
		return powerOperation{}, err
	}
	vfs, err := n.vfList(ctx, addr)
	if err != nil || len(vfs) != current {
		return powerOperation{}, errors.New("VF count and sysfs relationships disagree")
	}
	if want != current {
		for _, vf := range vfs {
			if err := n.checkPCIIdle(ctx, vf.Address); err != nil {
				return powerOperation{}, err
			}
		}
	}
	return powerOperation{[]any{boot, row, max, current, vfs, hash(string(cfg.file.bytes)), hash(string(settings.bytes))}, func(ctx context.Context) (map[string]any, error) {
		if want != current {
			// The kernel requires number changes to pass through zero. Apply
			// defaults only to verified child VFs after observing their new BDFs.
			counts := []int{want}
			if current != 0 && want != 0 {
				counts = []int{0, want}
			}
			for _, count := range counts {
				if _, err := n.tool.run(ctx, "/usr/local/sbin/sriov-setvfs.sh", addr, vd, strconv.Itoa(count)); err != nil {
					return nil, err
				}
				_, observed, err := n.vfCounts(addr)
				if err != nil || observed != count {
					return nil, errors.New("VF reset/count read-back differs")
				}
			}

		}
		_, count, err := n.vfCounts(addr)
		if err != nil || count != want {
			return nil, errors.New("live VF count differs")
		}
		actual, err := n.vfList(ctx, addr)
		if err != nil || len(actual) != count {
			return nil, errors.New("VF read-back incomplete")
		}
		if want != current && len(defaults) > 0 {
			if err = n.restoreVFDefaults(ctx, addr, actual, defaults); err != nil {
				return nil, err
			}
			actual, err = n.vfList(ctx, addr)
			if err != nil {
				return nil, err
			}
			for _, vf := range actual {
				if def, ok := defaults[vf.Address]; ok {
					if def.vfio == "1" && vf.Driver != "vfio-pci" || def.mac != "00:00:00:00:00:00" && def.class == "0x02" && !strings.EqualFold(vf.MAC, def.mac) {
						return nil, errors.New("VF defaults read-back differs")
					}
				}
			}
		}
		value := ""
		if want > 0 {
			value = fmt.Sprintf("%s|%s|%d", addr, vd, want)
		}
		if cfg.selected >= 0 || want != 0 {
			if err := cfg.file.write(cfg.replace(value)); err != nil {
				return nil, err
			}
		}
		fresh, err := n.pciConfig(sriovConfig, "VFS", addr, vd)
		if err != nil || (fresh.selected >= 0) != (want > 0) || want > 0 && fresh.entries[fresh.selected] != value {
			return nil, errors.New("saved VF count differs")
		}
		return map[string]any{"address": addr, "vendor_device": vd, "saved_count": want, "live_count": count, "virtual_functions": actual}, nil
	}}, nil
}
