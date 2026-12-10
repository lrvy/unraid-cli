package adapters

import (
	"bufio"
	"context"
	"path/filepath"
	"strings"
)

type NativeHardware struct{ tool nativeTool }

func (NativeHardware) Sensors(context.Context) (Fields, error) {
	out := Fields{map[string]string{}}
	paths, e := filepath.Glob("/sys/class/hwmon/hwmon*/*_input")
	for _, p := range paths {
		v, e := file(p)
		if e != nil {
			return out, e
		}
		out.Values[filepath.Base(filepath.Dir(p))+"/"+filepath.Base(p)] = v
	}
	return out, e
}
func (NativeHardware) USB(context.Context) (Fields, error) {
	out := Fields{map[string]string{}}
	paths, e := filepath.Glob("/sys/bus/usb/devices/*/idVendor")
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
		return UPS{Reason: "NUT or local UPS unavailable"}, nil
	}
	s, e = n.tool.run(ctx, "/usr/bin/upsc", names[0]+"@localhost")
	if e != nil {
		return UPS{Reason: "UPS not responding"}, nil
	}
	values := map[string]string{}
	scan := bufio.NewScanner(strings.NewReader(s))
	for scan.Scan() {
		k, v, ok := strings.Cut(scan.Text(), ": ")
		if ok {
			values[k] = v
		}
	}
	return UPS{Available: true, Values: values}, scan.Err()
}
