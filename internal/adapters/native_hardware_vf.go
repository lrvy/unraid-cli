package adapters

import (
	"context"
	"encoding/json"
	"errors"

	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const vfDefaults = "/boot/config/sriovvfs.cfg"

// The helper and script are fixed. Values are separate argv entries, never PHP source.
const applyVFSettings = `
$docroot = '/usr/local/emhttp';
require_once "$docroot/webGui/include/Helpers.php";
require_once "$docroot/webGui/include/Wrappers.php";
require_once "$docroot/webGui/include/SriovHelpers.php";
require_once "$docroot/webGui/include/Translations.php";
[$script, $vf, $driver, $mac] = $argv;
$devices = json_decode(getSriovInfoJson(true), true, flags: JSON_THROW_ON_ERROR);
$result = $mac === ''
    ? rebindVfDriver($vf, $devices, $driver)
    : setVfMacAddress($vf, $devices, $mac, $driver);
exit(($result['success'] ?? false) ? 0 : 1);
`

type vfState struct {
	row            map[string]string
	pf, index, mac string
	saved          powerFile
	next           []byte
}

func validVFMac(raw string) bool {
	m, err := net.ParseMAC(raw)
	return err == nil && len(m) == 6 && m[0]&1 == 0 && m.String() == raw
}

// Preserve all sibling records verbatim. A boot record is matched by both
// its PCI address and vendor/product identity.
func updateVFDefaults(data []byte, row map[string]string, vfio bool, mac string) ([]byte, error) {
	records, err := parseVFDefaults(data)
	if err != nil {
		return nil, err
	}
	vid := rowVD(row)
	if len(row["class"]) != 8 || !strings.HasPrefix(row["class"], "0x") {
		return nil, errTarget
	}
	class := row["class"][:4]
	savedMAC := "00:00:00:00:00:00"
	if record, ok := records[row["address"]]; ok {
		if record.vd != vid || record.class != class || !validVFMac(record.mac) {
			return nil, errTarget
		}
		savedMAC = record.mac
	}
	var result []string
	_, raw, _ := strings.Cut(strings.TrimSpace(string(data)), "=")
	for entry := range strings.FieldsSeq(strings.Trim(raw, `"`)) {
		addr, _, _ := strings.Cut(entry, "|")
		if !strings.EqualFold(addr, row["address"]) {
			result = append(result, entry)
		}
	}
	if mac != "" {
		savedMAC = mac
	}
	if vfio || savedMAC != "00:00:00:00:00:00" {
		flag := "0"
		if vfio {
			flag = "1"
		}
		result = append(result, strings.Join([]string{row["address"], vid, class, flag, savedMAC}, "|"))
	}
	return []byte("VFSETTINGS=" + strings.Join(result, " ") + "\n"), nil
}

func (n NativeHardware) vfState(ctx context.Context, target string, args map[string]any) (vfState, error) {
	var s vfState
	addr, ok := strings.CutPrefix(target, "pci:")
	vfio, vok := args["vfio"].(bool)
	mac := ""
	if val, present := args["mac"]; present {
		mac, ok = val.(string)
		if !ok || !validVFMac(mac) {
			return s, errTarget
		}
	}
	if !ok || !vok || !hwBDF.MatchString(addr) || args["target"] != addr || args["count"] != nil {
		return s, errTarget
	}
	var err error
	s.row, err = n.pciRow(addr)
	if err != nil {
		return s, err
	}
	s.pf, err = hwLink(n.hwPath("/sys/bus/pci/devices/"+addr), "physfn")
	if err != nil || !hwBDF.MatchString(s.pf) {
		return s, errTarget
	}
	pfpath := n.hwPath("/sys/bus/pci/devices/" + s.pf)
	children, err := filepath.Glob(filepath.Join(pfpath, "virtfn*"))
	if err != nil {
		return s, err
	}
	for _, child := range children {
		v, err := os.Readlink(child)
		if err != nil {
			return s, err
		}
		if filepath.Base(v) == addr {
			if s.index != "" {
				return s, errTarget
			}
			s.index = strings.TrimPrefix(filepath.Base(child), "virtfn")
		}
	}
	index, err := strconv.Atoi(s.index)
	if err != nil || index < 0 || strconv.Itoa(index) != s.index {
		return s, errTarget
	}
	switch {
	case strings.HasPrefix(s.row["class"], "0x02"):
		ifaces, err := os.ReadDir(filepath.Join(pfpath, "net"))
		if err != nil || len(ifaces) != 1 || !safe(ifaces[0].Name()) {
			return s, errors.New("physical NIC unavailable")
		}
		raw, err := n.tool.run(ctx, "/sbin/ip", "-j", "-d", "link", "show", "dev", ifaces[0].Name())
		if err != nil {
			return s, err
		}
		var links []struct {
			Name string `json:"ifname"`
			VFs  []struct {
				Index *int   `json:"vf"`
				MAC   string `json:"address"`
			} `json:"vfinfo_list"`
		}
		if json.Unmarshal([]byte(raw), &links) != nil || len(links) != 1 || links[0].Name != ifaces[0].Name() {
			return s, errTarget
		}
		for _, vf := range links[0].VFs {
			if vf.Index != nil && *vf.Index == index {
				if s.mac != "" {
					return s, errTarget
				}
				s.mac = strings.ToLower(vf.MAC)
			}
		}
		if !validVFMac(s.mac) {
			return s, errors.New("VF MAC unavailable")
		}
	case strings.HasPrefix(s.row["class"], "0x03"):
		if mac != "" {
			return s, errTarget
		}
	default:
		return s, errors.New("unsupported SR-IOV device class")
	}
	s.saved, err = readPowerFile(n.hwPath(vfDefaults), true)
	if err != nil {
		return s, err
	}
	s.next, err = updateVFDefaults(s.saved.bytes, s.row, vfio, mac)
	return s, err
}

func (n NativeHardware) vfVersion(ctx context.Context, target string, args map[string]any) (string, error) {
	s, err := n.vfState(ctx, target, args)
	if err != nil {
		return "", err
	}
	if args["vfio"] == true {
		if err = n.checkSingleEndpoint(s.row["address"]); err != nil {
			return "", err
		}
	}
	if err = n.checkPCIIdle(ctx, s.row["address"]); err != nil {
		return "", err
	}
	boot, err := file(n.hwPath("/proc/sys/kernel/random/boot_id"))
	if err != nil || boot == "" {
		return "", errTarget
	}
	raw, _ := json.Marshal([]any{boot, s.row, s.pf, s.index, s.mac, hash(string(s.saved.bytes))})
	return hash(string(raw)), nil
}
func (n NativeHardware) updateVF(ctx context.Context, target string, args map[string]any) (map[string]any, error) {
	const action = "hardware.sriov.update"
	if err := authorize(ctx, action, target); err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	s, err := n.vfState(ctx, target, args)
	if err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	addr := s.row["address"]
	if args["vfio"] == true {
		if err = n.checkSingleEndpoint(addr); err != nil {
			return nil, errors.Join(ErrNotApplied, err)
		}
	}
	if err = n.checkPCIIdle(ctx, addr); err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	if err = s.saved.write(s.next); err != nil {
		return nil, err
	}
	vfio := args["vfio"].(bool)
	mac, _ := args["mac"].(string)
	driver := "original"
	if vfio {
		driver = "vfio-pci"
	}
	if (s.row["driver"] == "vfio-pci") != vfio || s.row["driver"] == "" || (mac != "" && mac != s.mac) {
		if mac == s.mac {
			mac = ""
		}
		_, err = n.tool.run(ctx, "/usr/bin/php", "-d", "short_open_tag=1", "-r", applyVFSettings, "--", addr, driver, mac)
		if err != nil {
			return nil, err
		}
	}
	after, err := n.vfState(ctx, target, args)
	if err != nil {
		return nil, err
	}
	if after.pf != s.pf || after.index != s.index || after.row["vendor"] != s.row["vendor"] || after.row["device"] != s.row["device"] || after.row["driver"] == "" || (after.row["driver"] == "vfio-pci") != vfio || string(after.saved.bytes) != string(s.next) {
		return nil, errors.New("virtual function settings mismatch")
	}
	if requested, ok := args["mac"].(string); ok && requested != after.mac {
		return nil, errors.New("virtual function MAC differs from request")
	}
	return map[string]any{"vf": addr, "pf": after.pf, "index": after.index, "driver": after.row["driver"], "mac": after.mac, "saved_digest": hash(string(after.saved.bytes))}, nil
}
