package adapters

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

type pciVFDefault struct{ vd, class, vfio, mac string }

var pciClassByte = regexp.MustCompile(`^0x[0-9a-f]{2}$`)
var pciVFMac = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)

func parseVFDefaults(data []byte) (map[string]pciVFDefault, error) {
	records := map[string]pciVFDefault{}
	raw := strings.ToLower(strings.TrimSpace(string(data)))
	if raw == "" {
		return records, nil
	}
	body, ok := strings.CutPrefix(raw, "vfsettings=")
	if !ok || strings.ContainsAny(body, "\n\r") {
		return nil, errTarget
	}
	if len(body) >= 2 && body[0] == '"' && body[len(body)-1] == '"' {
		body = body[1 : len(body)-1]
	}
	for _, entry := range strings.Fields(body) {
		parts := strings.Split(entry, "|")
		if len(parts) != 5 || !hwBDF.MatchString(parts[0]) || !pciVD.MatchString(parts[1]) || !pciClassByte.MatchString(parts[2]) || parts[3] != "0" && parts[3] != "1" || !pciVFMac.MatchString(parts[4]) {
			return nil, errors.New("unsupported saved VF settings")
		}
		if _, found := records[parts[0]]; found {
			return nil, errTarget
		}
		records[parts[0]] = pciVFDefault{parts[1], parts[2], parts[3], parts[4]}
	}
	return records, nil
}
func (n NativeHardware) restoreVFDefaults(ctx context.Context, pf string, vfs []sriovFunction, defaults map[string]pciVFDefault) error {
	for _, vf := range vfs {
		def, ok := defaults[vf.Address]
		if !ok || def.vfio == "0" && def.mac == "00:00:00:00:00:00" {
			continue
		}
		row, err := n.pciRow(vf.Address)
		if err != nil || rowVD(row) != def.vd || !strings.HasPrefix(row["class"], def.class) {
			return errors.New("saved VF identity no longer matches")
		}
		parent, err := hwLink(n.hwPath("/sys/bus/pci/devices/"+vf.Address), "physfn")
		if err != nil || parent != pf {
			return errTarget
		}
		if err := n.checkPCIIdle(ctx, vf.Address); err != nil {
			return err
		}
		if def.vfio == "1" {
			if err := n.checkSingleEndpoint(vf.Address); err != nil {
				return err
			}
		}
		if _, err = n.tool.run(ctx, "/usr/local/sbin/sriov-vfsettings.sh", vf.Address, def.vd, def.class, def.vfio, def.mac); err != nil {
			return err
		}
	}
	return nil
}
