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
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

type vmMemory struct {
	Unit string `xml:"unit,attr"`
	KiB  int64  `xml:",chardata"`
}

type managedVMXML struct {
	Instance   string `xml:"id,attr"`
	Hypervisor string `xml:"type,attr"`
	Graphics   []struct {
		Protocol  string `xml:"type,attr"`
		Port      int    `xml:"port,attr"`
		Websocket int    `xml:"websocket,attr"`
	} `xml:"devices>graphics"`
	XMLName       xml.Name `xml:"domain"`
	UUID          string   `xml:"uuid"`
	Name          string   `xml:"name"`
	Memory        vmMemory `xml:"memory"`
	CurrentMemory vmMemory `xml:"currentMemory"`
	CPU           struct {
		Max     int `xml:",chardata"`
		Current int `xml:"current,attr"`
	} `xml:"vcpu"`
	Boot []struct {
		Dev string `xml:"dev,attr"`
	} `xml:"os>boot"`
	Disks []struct {
		Device string `xml:"device,attr"`
		Source struct {
			File string `xml:"file,attr"`
			Dev  string `xml:"dev,attr"`
		} `xml:"source"`
		Target struct {
			Dev string `xml:"dev,attr"`
		} `xml:"target"`
	} `xml:"devices>disk"`
}

func (n NativeVMs) vmPath(path string) string {
	if n.root == "" {
		return path
	}
	return filepath.Join(n.root, path)
}

func (n NativeVMs) readXML(ctx context.Context, id string, args ...string) (managedVMXML, string, error) {
	var def managedVMXML
	if !(catalog.Action{Target: "vm"}).ValidScope("vm:" + id) {
		return def, "", errTarget
	}
	raw, err := n.tool.run(ctx, virsh, append([]string{"dumpxml", id}, args...)...)
	if err != nil {
		return def, "", err
	}
	if xml.Unmarshal([]byte(raw), &def) != nil || def.UUID != id || def.Name == "" || def.Memory.Unit != "KiB" || def.Memory.KiB <= 0 || def.CPU.Max <= 0 {
		return managedVMXML{}, "", errTarget
	}
	return def, raw, nil
}

func (d managedVMXML) values(prefix, raw string, values map[string]string) {
	values[prefix+"memory_kib"] = strconv.FormatInt(d.Memory.KiB, 10)
	values[prefix+"vcpus"] = strconv.Itoa(d.CPU.Max)
	current := d.CPU.Current
	if current == 0 {
		current = d.CPU.Max
	}
	values[prefix+"current_vcpus"] = strconv.Itoa(current)
	if d.CurrentMemory.Unit == "KiB" {
		values[prefix+"current_memory_kib"] = strconv.FormatInt(d.CurrentMemory.KiB, 10)
	}
	values[prefix+"digest"] = hash(raw)
	values[prefix+"hypervisor"] = d.Hypervisor
	if len(d.Graphics) == 1 {
		values[prefix+"graphics"] = d.Graphics[0].Protocol
	}
	for _, disk := range d.Disks {
		if disk.Device == "cdrom" {
			values[prefix+"cdrom_"+disk.Target.Dev] = "present"
		}
	}
	var order []string
	for _, b := range d.Boot {
		order = append(order, b.Dev)
	}
	values[prefix+"boot_order"] = strings.Join(order, ",")
}

func (n NativeVMs) Configuration(ctx context.Context, id string) (Fields, error) {
	d, raw, e := n.readXML(ctx, id, "--inactive")
	if e != nil {
		return Fields{}, e
	}
	return n.configurationValues(ctx, id, d, raw)
}

func (n NativeVMs) configurationValues(ctx context.Context, id string, d managedVMXML, raw string) (Fields, error) {
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil || state == "" {
		return Fields{}, errTarget
	}
	v := map[string]string{"uuid": id, "name": d.Name, "state": state}
	d.values("saved_", raw, v)
	if state != "shut off" {
		live, raw, e := n.readXML(ctx, id)
		if e != nil {
			return Fields{}, e
		}
		live.values("live_", raw, v)
	}
	return Fields{Values: v}, nil
}

func vmRequest(action string, in map[string]any) (string, []string, error) {
	workflow, _, ok := strings.CutLast(action, ".")
	if !ok {
		return "", nil, errTarget
	}
	a, ok := catalog.Find(workflow, action)
	if !ok || !catalog.ExtraVMAction(action) {
		return "", nil, errTarget
	}
	keys, err := a.Targets(in)
	if err != nil {
		return "", nil, err
	}
	if a.Target == "host" {
		return "host", keys, nil
	}
	return in["target"].(string), keys, nil
}

// A successful full enumeration is required to establish absence. A connection
// error or a failed lookup is never evidence that a UUID is available.
func (n NativeVMs) absent(ctx context.Context, id string) error {
	// Inspect the raw UUID list: Domains(id) requires the id to be present,
	// so an absent id would fail there instead of proving absence.
	raw, e := n.tool.run(ctx, virsh, "list", "--all", "--uuid")
	if e != nil {
		return e
	}
	for v := range strings.FieldsSeq(raw) {
		if !(catalog.Action{Target: "vm"}).ValidScope("vm:"+v) || v == id {
			return errTarget
		}
	}
	return nil
}

// ExternalSnapshotGeneration inspects the complete selected VM, drive set and
// named checkpoints together. All authorization keys bind the same observation.
func (n NativeVMs) ExternalSnapshotGeneration(ctx context.Context, action string, in map[string]any) (string, error) {
	id, _, e := vmRequest(action, in)
	if e != nil {
		return "", e
	}
	if in["method"] == "ZFS" {
		p, err := n.prepareZFSSnapshot(ctx, action, id, in)
		return p.version, err
	}
	if in["method"] == "BTRFS" {
		return n.btrfsSnapshotVersion(ctx, action, id, in)
	}
	p, e := n.prepareExternal(ctx, action, id, in)
	return p.generation, e
}

func (n NativeVMs) ManageVersion(ctx context.Context, action, key string, in map[string]any) (string, error) {
	id, keys, e := vmRequest(action, in)
	if e != nil || !slices.Contains(keys, key) {
		return "", errTarget
	}
	switch action {
	case "vm.console.open":
		_, version, err := n.console(ctx, id, in["webui_host"].(string))
		return version, err
	case "vm.external_snapshot.create", "vm.external_snapshot.revert", "vm.external_snapshot.remove":
		return n.ExternalSnapshotGeneration(ctx, action, in)
	case "vm.virtio.download", "vm.virtio.cancel":
		p, e := n.driverPlan(action, id, in)
		return p.generation, e
	case "vm.virtio.remove":
		d, e := n.unusedDriver(ctx, id, in["sha256"].(string))
		return d.generation, e
	case "vm.virtio.select":
		d, e := n.driverImage(id)
		if e != nil || d.digest != in["sha256"] {
			return "", errTarget
		}
		return d.generation, nil
	case "vm.disk.create", "vm.disk.resize", "vm.disk.detach":
		prepared, e := n.prepareDisk(ctx, action, id, in)
		return prepared.version, e
	case "vm.settings.update":
		return n.settingsGeneration(ctx, in)
	case "vm.template.import", "vm.template.save", "vm.template.delete":
		return n.templateGeneration(ctx, action, id, in)
	case "vm.clone":
		return n.cloneVersion(ctx, id, in)
	case "vm.usb.hotplug":
		return n.usbVersion(ctx, id, in)
	}
	if action == "vm.create" {
		if e = n.absent(ctx, id); e != nil {
			return "", e
		}
		return hash("absent:" + id), nil
	}
	d, raw, e := n.readXML(ctx, id, "--inactive", "--security-info")
	if e != nil {
		return "", e
	}
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil {
		return "", e
	}
	gen := raw + "\x00" + state
	switch action {
	case "vm.delete", "vm.update", "vm.boot_order.update":
		if state != "shut off" {
			return "", errTarget
		}
	case "vm.lifecycle.managed_save", "vm.lifecycle.managed_restore":
		mustExist := action == "vm.lifecycle.managed_restore"
		if mustExist && state != "shut off" || !mustExist && state != "running" {
			return "", errTarget
		}
		image, err := n.managedImage(ctx, id, mustExist)
		if err != nil {
			return "", err
		}
		gen += "\x00" + image
	case "vm.lifecycle.wakeup":
		if state != "pmsuspended" {
			return "", errTarget
		}
	case "vm.lifecycle.reset", "vm.lifecycle.restart", "vm.lifecycle.hibernate":
		if state != "running" {
			return "", errTarget
		}
	case "vm.cdrom.change":
		if _, e := d.media(in["drive"].(string)); e != nil {
			return "", e
		}
		path, stamp, e := n.mediaPath(in)
		if e != nil {
			return "", e
		}
		gen += "\x00" + path + "\x00" + stamp
		if state != "shut off" {
			live, raw, e := n.readXML(ctx, id)
			if e != nil {
				return "", e
			}
			if _, e := live.media(in["drive"].(string)); e != nil {
				return "", e
			}
			gen += "\x00" + raw
		}
	}
	return hash(gen), nil
}

func vmXMLCommand(ctx context.Context, n NativeVMs, raw string, args func(string) []string) error {
	f, err := os.CreateTemp("", "unraid-vm-*.xml")
	if err != nil {
		return errors.Join(ErrNotApplied, err)
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(raw)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return errors.Join(ErrNotApplied, err, closeErr)
	}
	_, err = n.tool.run(ctx, virsh, args(f.Name())...)
	return err
}

func (n NativeVMs) define(ctx context.Context, raw string) error {
	return vmXMLCommand(ctx, n, raw, func(p string) []string { return []string{"define", p, "--validate"} })
}

func vmReceipt(id string, v map[string]string) Reference {
	return Reference{Ref: id, Values: v}
}

func (n NativeVMs) Manage(ctx context.Context, action string, in map[string]any, expected ...string) (Reference, error) {
	id, keys, e := vmRequest(action, in)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	if e = authorize(ctx, action, keys...); e != nil {
		return Reference{}, e
	}
	if action == "vm.console.open" {
		handoff, version, err := n.console(ctx, id, in["webui_host"].(string))
		if err != nil || len(expected) > 0 && version != expected[0] {
			return Reference{}, errors.Join(ErrNotApplied, err)
		}
		return handoff, nil
	}
	generation, e := n.ManageVersion(ctx, action, keys[0], in)
	if e != nil || len(expected) > 0 && generation != expected[0] {
		return Reference{}, errors.Join(ErrNotApplied, e)
	}
	switch action {
	case "vm.external_snapshot.create", "vm.external_snapshot.revert", "vm.external_snapshot.remove":
		if in["method"] == "ZFS" {
			return n.changeZFSSnapshot(ctx, action, id, in, generation)
		}
		if in["method"] == "BTRFS" {
			return n.changeBtrfsSnapshot(ctx, action, id, in, generation)
		}
		return n.changeExternal(ctx, action, id, in, generation)
	case "vm.virtio.download", "vm.virtio.cancel":
		return n.transferDriver(ctx, action, id, in, generation)
	case "vm.virtio.remove":
		return n.removeDriver(ctx, id, in["sha256"].(string), generation)
	case "vm.virtio.select":
		return n.selectDriver(id, in["sha256"].(string), generation)
	case "vm.disk.create", "vm.disk.resize", "vm.disk.detach":
		return n.changeDisk(ctx, action, id, in)
	case "vm.settings.update":
		return n.changeSettings(ctx, in)
	case "vm.template.import", "vm.template.save", "vm.template.delete":
		return n.changeTemplate(ctx, action, id, in)
	case "vm.usb.hotplug":
		return n.changeUSB(ctx, id, in)
	case "vm.clone":
		return n.clone(ctx, id, in)
	case "vm.delete":
		if _, e = n.tool.run(ctx, virsh, "undefine", id); e != nil {
			return Reference{}, e
		}
		if e = n.absent(ctx, id); e != nil {
			return Reference{}, e
		}
		return vmReceipt(id, map[string]string{"definition": "absent"}), nil
	case "vm.lifecycle.managed_save", "vm.lifecycle.managed_restore", "vm.lifecycle.wakeup":
		return n.changeManagedPower(ctx, id, action)
	case "vm.lifecycle.reset", "vm.lifecycle.restart", "vm.lifecycle.hibernate":
		return n.managePower(ctx, id, action)
	case "vm.cdrom.change":
		return n.changeMedia(ctx, id, in)
	case "vm.create", "vm.update", "vm.boot_order.update":
		return n.manageDefinition(ctx, id, action, in)
	}
	return Reference{}, ErrNotApplied
}

func (n NativeVMs) manageDefinition(ctx context.Context, id, action string, in map[string]any) (Reference, error) {
	var raw, wantOrder, old string
	var e error
	if action == "vm.create" {
		// name has already passed the catalog's XML-safe component pattern.
		hypervisor, _ := in["hypervisor"].(string)
		if hypervisor == "" {
			hypervisor = "kvm"
		}
		var devices strings.Builder
		if in["cdrom"] == true {
			devices.WriteString("<disk type='file' device='cdrom'><driver name='qemu' type='raw'/><target dev='sda' bus='sata'/><readonly/></disk>")
		}
		switch in["graphics"] {
		case "vnc":
			devices.WriteString("<graphics type='vnc' autoport='yes' port='-1' websocket='-1' listen='127.0.0.1'/>")
		case "spice":
			devices.WriteString("<graphics type='spice' autoport='yes' port='-1' listen='127.0.0.1'/>")
		}
		raw = fmt.Sprintf("<domain type='%s'><name>%s</name><uuid>%s</uuid><memory unit='KiB'>%d</memory><vcpu>%d</vcpu><os><type arch='x86_64'>hvm</type><boot dev='hd'/></os><devices>%s</devices></domain>", hypervisor, in["name"], id, int64(in["memory_mib"].(float64))*1024, int(in["vcpus"].(float64)), devices.String())
	} else {
		_, old, e = n.readXML(ctx, id, "--inactive", "--security-info")
		if e != nil {
			return Reference{}, ErrNotApplied
		}
		raw, wantOrder, e = editVMDefinition(old, action, in)
		if e != nil {
			return Reference{}, errors.Join(ErrNotApplied, e)
		}
	}
	if e := n.define(ctx, raw); e != nil {
		return Reference{}, e
	}
	// A verified definition is what this operation returns. A failed readback
	// or value check must not leave the new XML behind: put the previous
	// definition back and report the failure. A create has nothing to restore.
	restore := func() error {
		if old == "" {
			return nil
		}
		rc, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return n.define(rc, old)
	}
	observed, e := n.Configuration(ctx, id)
	if e != nil {
		return Reference{}, errors.Join(e, restore())
	}
	v := observed.Values
	if v["state"] != "shut off" {
		return Reference{}, errors.Join(errTarget, restore())
	}
	if action == "vm.boot_order.update" {
		if v["saved_boot_order"] != wantOrder {
			return Reference{}, errors.Join(errTarget, restore())
		}
	} else {
		if action == "vm.create" {
			expected, _ := in["hypervisor"].(string)
			if expected == "" {
				expected = "kvm"
			}
			protocol, _ := in["graphics"].(string)
			if protocol == "none" {
				protocol = ""
			}
			if v["name"] != in["name"] || v["saved_hypervisor"] != expected || v["saved_graphics"] != protocol || (in["cdrom"] == true) != (v["saved_cdrom_sda"] == "present") {
				return Reference{}, errors.Join(errTarget, restore())
			}
		}
		if v["saved_memory_kib"] != strconv.FormatInt(int64(in["memory_mib"].(float64))*1024, 10) || v["saved_vcpus"] != strconv.Itoa(int(in["vcpus"].(float64))) {
			return Reference{}, errors.Join(errTarget, restore())
		}
	}
	return vmReceipt(id, v), nil
}

func editVMDefinition(raw, action string, in map[string]any) (string, string, error) {
	const osTag = "domain/os"
	const boot = osTag + "/boot"
	const mem = "domain/memory"
	const current = "domain/currentMemory"
	const cpus = "domain/vcpu"
	nodes, e := powerXML([]byte(raw), osTag, boot, mem, current, cpus)
	if e != nil {
		return "", "", e
	}
	var edits []powerXMLEdit
	var order string
	if action == "vm.boot_order.update" {
		// Device-specific boot order cannot coexist with OS boot classes;
		// libvirt validates this before it replaces the persistent definition.
		if len(nodes[osTag]) != 1 {
			return "", "", errTarget
		}
		var parts []string
		var tags strings.Builder
		for _, v := range in["order"].([]any) {
			dev := v.(string)
			parts = append(parts, dev)
			fmt.Fprintf(&tags, "<boot dev='%s'/>", dev)
		}
		for _, node := range nodes[boot] {
			edits = append(edits, powerXMLEdit{node.start, node.end, ""})
		}
		i := nodes[osTag][0].closing
		edits = append(edits, powerXMLEdit{i, i, tags.String()})
		order = strings.Join(parts, ",")
	} else {
		if len(nodes[mem]) != 1 || len(nodes[cpus]) != 1 || len(nodes[current]) > 1 {
			return "", "", errTarget
		}
		for _, k := range []string{mem, current, cpus} {
			for _, node := range nodes[k] {
				value := strconv.FormatInt(int64(in["memory_mib"].(float64))*1024, 10)
				if k == cpus {
					value = strconv.Itoa(int(in["vcpus"].(float64)))
					for _, a := range node.attrs {
						if a.Name.Local == "current" {
							v, e := strconv.Atoi(a.Value)
							if e != nil || v > int(in["vcpus"].(float64)) {
								return "", "", errTarget
							}
						}
					}
				} else {
					valid := false
					for _, a := range node.attrs {
						if a.Name.Local == "unit" && a.Value == "KiB" {
							valid = true
						}
					}
					if !valid {
						return "", "", errTarget
					}
				}
				edits = append(edits, powerXMLEdit{node.body, node.closing, value})
			}
		}
	}
	out, e := powerXMLChanges([]byte(raw), edits)
	return string(out), order, e
}

func (n NativeVMs) managePower(ctx context.Context, id, action string) (Reference, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if action == "vm.lifecycle.restart" || action == "vm.lifecycle.reset" {
		name, e := n.tool.run(ctx, virsh, "domname", id)
		if e != nil || !safe(name) {
			return Reference{}, ErrNotApplied
		}
		type eventResult struct {
			data string
			err  error
		}
		events := make(chan eventResult, 1)
		go func() {
			s, e := n.tool.run(ctx, virsh, "event", "--domain", id, "--event", "reboot", "--timeout", "25")
			events <- eventResult{s, e}
		}()
		command := "reboot"
		if action == "vm.lifecycle.reset" {
			command = "reset"
		}
		if _, e = n.tool.run(ctx, virsh, command, id); e != nil {
			return Reference{}, e
		}
		r := <-events
		if r.err != nil || !slices.Contains(strings.Split(r.data, "\n"), "event 'reboot' for domain '"+name+"'") {
			return Reference{}, errTarget
		}
		state, e := n.tool.run(ctx, virsh, "domstate", id)
		if e != nil || state != "running" {
			return Reference{}, errTarget
		}
		return vmReceipt(id, map[string]string{"event": "reboot", "state": state}), nil
	}
	if _, e := n.tool.run(ctx, virsh, "dompmsuspend", id, "disk"); e != nil {
		return Reference{}, e
	}
	for {
		state, e := n.tool.run(ctx, virsh, "domstate", id)
		if e != nil {
			return Reference{}, e
		}
		if state == "pmsuspended" || state == "shut off" {
			return vmReceipt(id, map[string]string{"suspend_target": "disk", "state": state}), nil
		}
		select {
		case <-ctx.Done():
			return Reference{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
