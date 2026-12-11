package adapters

import (
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type vmUSB struct {
	port, vendor, product, serial string
	bus, device                   int
}

func (n NativeVMs) usbDevice(port string) (vmUSB, error) {
	dev := vmUSB{port: port}
	dir := n.vmPath("/sys/bus/usb/devices/" + port)
	read := func(field string) (string, error) {
		b, e := os.ReadFile(filepath.Join(dir, field))
		return strings.TrimSpace(string(b)), e
	}
	var e error
	if dev.vendor, e = read("idVendor"); e != nil {
		return dev, e
	}
	if dev.product, e = read("idProduct"); e != nil {
		return dev, e
	}
	valid := regexp.MustCompile("^[0-9a-f]{4}$")
	if !valid.MatchString(dev.vendor) || !valid.MatchString(dev.product) {
		return dev, errTarget
	}
	dev.serial, e = read("serial")
	if e != nil && !os.IsNotExist(e) {
		return dev, e
	}
	number := func(field string) (int, error) {
		v, e := read(field)
		if e != nil {
			return 0, e
		}
		i, e := strconv.Atoi(v)
		if e != nil || i < 1 || i > 255 {
			return 0, errTarget
		}
		return i, nil
	}
	if dev.bus, e = number("busnum"); e != nil {
		return dev, e
	}
	if dev.device, e = number("devnum"); e != nil {
		return dev, e
	}
	// USB mass-storage interfaces can include the Unraid boot device or array
	// disks. They require the storage workflow to check claims before passthrough.
	interfaces, e := filepath.Glob(n.vmPath("/sys/bus/usb/devices/" + port + ":*/bInterfaceClass"))
	if e != nil || len(interfaces) == 0 {
		return dev, errTarget
	}
	for _, p := range interfaces {
		class, e := file(p)
		if e != nil || class == "08" || class == "09" {
			return dev, errTarget
		}
	}
	return dev, nil
}

func (d vmUSB) present(raw string) (bool, error) {
	type ident struct {
		ID string `xml:"id,attr"`
	}
	type device struct {
		Type   string `xml:"type,attr"`
		Source struct {
			Vendor  ident `xml:"vendor"`
			Product ident `xml:"product"`
			Address struct {
				Bus    int `xml:"bus,attr"`
				Device int `xml:"device,attr"`
			} `xml:"address"`
		} `xml:"source"`
	}
	var cfg struct {
		Devices []device `xml:"devices>hostdev"`
	}
	if e := xml.Unmarshal([]byte(raw), &cfg); e != nil {
		return false, e
	}
	for _, v := range cfg.Devices {
		if v.Type != "usb" {
			continue
		}
		s := v.Source
		if s.Address.Bus == d.bus && s.Address.Device == d.device {
			if s.Vendor.ID != "" && s.Vendor.ID != "0x"+d.vendor || s.Product.ID != "" && s.Product.ID != "0x"+d.product {
				return false, errTarget
			}
			return true, nil
		}
		if s.Vendor.ID == "0x"+d.vendor && s.Product.ID == "0x"+d.product && s.Address.Device == 0 {
			return false, errTarget
		}
	}
	return false, nil
}
func (n NativeVMs) prepareUSB(ctx context.Context, id string, in map[string]any) (vmUSB, string, error) {
	d, e := n.usbDevice(in["port"].(string))
	if e != nil {
		return d, "", e
	}
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil || state != "running" {
		return d, "", errTarget
	}
	_, raw, e := n.readXML(ctx, id)
	if e != nil {
		return d, "", e
	}
	present, e := d.present(raw)
	if e != nil || present == in["attach"].(bool) {
		return d, "", errTarget
	}
	return d, hash(fmt.Sprintf("%q\x00%q\x00%q\x00%q\x00%d:%d\x00%s", d.port, d.vendor, d.product, d.serial, d.bus, d.device, raw)), nil
}
func (n NativeVMs) usbVersion(ctx context.Context, id string, in map[string]any) (string, error) {
	_, gen, e := n.prepareUSB(ctx, id, in)
	return gen, e
}

func (n NativeVMs) changeUSB(ctx context.Context, id string, in map[string]any) (Reference, error) {
	d, _, e := n.prepareUSB(ctx, id, in)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	wanted := in["attach"].(bool)
	cmd := "detach-device"
	if wanted {
		cmd = "attach-device"
	}
	raw := fmt.Sprintf("<hostdev mode='subsystem' type='usb'><source><vendor id='0x%s'/><product id='0x%s'/><address bus='%d' device='%d'/></source></hostdev>", d.vendor, d.product, d.bus, d.device)
	if e = vmXMLCommand(ctx, n, raw, func(path string) []string { return []string{cmd, id, path, "--live"} }); e != nil {
		return Reference{}, e
	}
	_, raw, e = n.readXML(ctx, id)
	if e != nil {
		return Reference{}, e
	}
	present, e := d.present(raw)
	if e != nil || present != wanted {
		return Reference{}, errTarget
	}
	now, e := n.usbDevice(d.port)
	if e != nil || now != d {
		return Reference{}, errTarget
	}
	return vmReceipt(id, map[string]string{"port": d.port, "vendor": d.vendor, "product": d.product, "live_attached": strconv.FormatBool(present)}), nil
}
