package adapters

import (
	"bufio"
	"context"
	"path/filepath"
	"strings"
)

type NativeHardware struct {
	tool nativeTool
	root string // Empty on Unraid. Tests use a private filesystem tree.
}

func (n NativeHardware) hwPath(path string) string { return filepath.Join(n.root, path) }

func (n NativeHardware) Sensors(context.Context) (Fields, error) {
	out := Fields{map[string]string{}}
	paths, e := filepath.Glob(n.hwPath("/sys/class/hwmon/hwmon*/*_input"))
	for _, p := range paths {
		v, e := file(p)
		if e != nil {
			// A hwmon input can answer EAGAIN/EIO while the chip is idle; that
			// is a missing reading, not a failed action.
			continue
		}
		out.Values[filepath.Base(filepath.Dir(p))+"/"+filepath.Base(p)] = v
	}
	return out, e
}
func (n NativeHardware) USB(context.Context) (Fields, error) {
	out := Fields{map[string]string{}}
	paths, e := filepath.Glob(n.hwPath("/sys/bus/usb/devices/*/idVendor"))
	for _, p := range paths {
		v, e := file(p)
		if e != nil {
			return out, e
		}
		d := filepath.Dir(p)
		product, e := file(filepath.Join(d, "idProduct"))
		if e != nil {
			return out, e
		}
		out.Values[filepath.Base(d)] = v + ":" + product
	}
	return out, e
}
func (n NativeHardware) UPS(ctx context.Context) (UPS, error) {
	s, e := n.tool.run(ctx, "/usr/bin/upsc", "-l", "localhost")
	names := strings.Fields(s)
	if e != nil || len(names) == 0 || !safe(names[0]) {
		return n.readAPC(ctx)
	}
	s, e = n.tool.run(ctx, "/usr/bin/upsc", names[0]+"@localhost")
	if e != nil {
		return n.readAPC(ctx)
	}
	values := map[string]string{}
	scan := bufio.NewScanner(strings.NewReader(s))
	for scan.Scan() {
		k, v, ok := strings.Cut(scan.Text(), ": ")
		if ok {
			values[k] = v
		}
	}
	if err := scan.Err(); err != nil {
		return UPS{}, err
	}
	if values["ups.status"] == "" {
		return UPS{Reason: "missing NUT UPS status"}, nil
	}
	return UPS{Available: true, Values: values}, nil
}

// The built-in APC UPS service is independent of optional NUT installations.
func (n NativeHardware) readAPC(ctx context.Context) (UPS, error) {
	pid, err := n.apcProcess()
	if err != nil || pid == "" {
		return UPS{Reason: "no responding local NUT or APC UPS"}, nil
	}
	raw, err := n.tool.run(ctx, "/sbin/apcaccess", "status")
	if err != nil {
		return UPS{Reason: "APC UPS unavailable"}, nil
	}
	values := map[string]string{}
	for line := range strings.SplitSeq(raw, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch key := strings.TrimSpace(k); key {
		case "STATUS", "BCHARGE", "TIMELEFT", "LOADPCT", "LINEV", "MODEL":
			values[key] = strings.TrimSpace(v)
		}
	}
	if values["STATUS"] == "" || strings.Contains(values["STATUS"], "COMMLOST") {
		return UPS{Reason: "APC UPS communication unavailable"}, nil
	}
	return UPS{Available: true, Values: values}, nil
}
