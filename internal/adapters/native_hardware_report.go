package adapters

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type HardwareReport struct {
	Available  bool                `json:"available"`
	Reason     string              `json:"reason,omitempty"`
	Items      []map[string]string `json:"items,omitempty"`
	ProfileXML string              `json:"profile_xml,omitempty"`
}

func hwItems(items []map[string]string, missing string) HardwareReport {
	if len(items) == 0 {
		return HardwareReport{Reason: missing}
	}
	return HardwareReport{Available: true, Items: items}
}

var hwBDF = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{2}:[01][0-9a-f]\.[0-7]$`)
var hwID = regexp.MustCompile(`^0x[0-9a-f]{4}$`)

func hwLink(base, attr string) (string, error) {
	p, err := os.Readlink(filepath.Join(base, attr))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return filepath.Base(p), nil
}
func (n NativeHardware) pciRow(addr string) (map[string]string, error) {
	if !hwBDF.MatchString(addr) {
		return nil, errTarget
	}
	dir := n.hwPath("/sys/bus/pci/devices/" + addr)
	row := map[string]string{"address": addr}
	for _, k := range []string{"vendor", "device", "class"} {
		val, err := file(filepath.Join(dir, k))
		if err != nil {
			return nil, err
		}
		if k != "class" && !hwID.MatchString(val) {
			return nil, errTarget
		}
		row[k] = val
	}
	for _, k := range []string{"driver", "iommu_group"} {
		val, err := hwLink(dir, k)
		if err != nil {
			return nil, err
		}
		row[k] = val
	}
	return row, nil
}
func (n NativeHardware) pciReport() (HardwareReport, error) {
	entries, err := os.ReadDir(n.hwPath("/sys/bus/pci/devices"))
	if errors.Is(err, os.ErrNotExist) {
		return HardwareReport{Reason: "PCI bus unavailable"}, nil
	}
	if err != nil {
		return HardwareReport{}, err
	}
	var rows []map[string]string
	for _, entry := range entries {
		if !hwBDF.MatchString(entry.Name()) {
			continue
		}
		row, err := n.pciRow(entry.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return HardwareReport{}, err
		}
		rows = append(rows, row)
	}
	return hwItems(rows, "no PCI devices present"), nil
}

func (n NativeHardware) processReport() (HardwareReport, error) {
	entries, err := os.ReadDir(n.hwPath("/proc"))
	if err != nil {
		return HardwareReport{}, err
	}
	var rows []map[string]string
	for _, entry := range entries {
		id, err := strconv.ParseUint(entry.Name(), 10, 32)
		if err != nil || id == 0 {
			continue
		}
		status, err := file(n.hwPath("/proc/" + entry.Name() + "/status"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return HardwareReport{}, err
		}
		data := map[string]string{}
		for line := range strings.SplitSeq(status, "\n") {
			k, v, ok := strings.Cut(line, ":")
			if ok && (k == "Name" || k == "Pid" || k == "State") {
				data[k] = strings.TrimSpace(v)
			}
		}
		if data["Pid"] != entry.Name() || data["Name"] == "" || data["State"] == "" {
			continue
		}
		rows = append(rows, map[string]string{"pid": entry.Name(), "name": data["Name"], "state": data["State"]})
	}
	return hwItems(rows, "no process status records available"), nil
}

func (n NativeHardware) driverReport() (HardwareReport, error) {
	kernel, err := file(n.hwPath("/proc/sys/kernel/osrelease"))
	if err != nil {
		return HardwareReport{}, err
	}
	if !safe(kernel) {
		return HardwareReport{}, errTarget
	}
	entries := map[string]string{}
	for _, f := range []struct{ name, state string }{{"modules.order", "available"}, {"modules.builtin", "builtin"}} {
		data, err := file(n.hwPath("/lib/modules/" + kernel + "/" + f.name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return HardwareReport{}, err
		}
		for p := range strings.SplitSeq(data, "\n") {
			p = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(p), ".xz"), ".zst"), ".gz")
			name, ok := strings.CutSuffix(filepath.Base(p), ".ko")
			if ok && safe(name) {
				entries[strings.ReplaceAll(name, "-", "_")] = f.state
			}
		}
	}
	loaded, err := file(n.hwPath("/proc/modules"))
	if err != nil {
		return HardwareReport{}, err
	}
	for line := range strings.SplitSeq(loaded, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && safe(fields[0]) {
			entries[fields[0]] = "loaded"
		}
	}
	var names []string
	for key := range entries {
		names = append(names, key)
	}
	slices.Sort(names)
	var rows []map[string]string
	for _, key := range names {
		rows = append(rows, map[string]string{"name": key, "state": entries[key]})
	}
	return hwItems(rows, "kernel module metadata unavailable"), nil
}

func (n NativeHardware) HardwareReport(ctx context.Context, action string) (HardwareReport, error) {
	switch action {
	case "hardware.pci.devices.get":
		return n.pciReport()
	case "hardware.processes.get":
		return n.processReport()
	case "hardware.drivers.get":
		return n.driverReport()
	case "hardware.hardware_profile.get":
		// HardwareCollect.php runs sanitized lshw; the WebUI's upload also
		// loads license material. This local report only invokes lshw.
		data, err := n.tool.run(ctx, "/usr/sbin/lshw", "-xml", "-sanitize", "-quiet")
		if err != nil {
			return HardwareReport{Reason: "sanitized hardware profile unavailable"}, nil
		}
		dec := xml.NewDecoder(strings.NewReader(data))
		nodes := 0
		roots := 0
		depth := 0
		for {
			tok, err := dec.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return HardwareReport{}, err
			}
			switch x := tok.(type) {
			case xml.StartElement:
				if depth == 0 {
					roots++
				}
				if roots > 1 {
					return HardwareReport{}, errTarget
				}
				if depth == 0 && x.Name.Local != "list" && x.Name.Local != "node" {
					return HardwareReport{}, errTarget
				}
				depth++
				if x.Name.Local == "node" {
					nodes++
				}
			case xml.EndElement:
				depth--
			}
		}
		if nodes == 0 {
			return HardwareReport{Reason: "empty sanitized hardware profile"}, nil
		}
		return HardwareReport{Available: true, ProfileXML: data}, nil
	}
	return HardwareReport{}, errTarget
}
