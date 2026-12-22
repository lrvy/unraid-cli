package adapters

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const qemuImg = "/usr/bin/qemu-img"

type vmDiskSource struct {
	File string `xml:"file,attr"`
	Dev  string `xml:"dev,attr"`
}
type vmBacking struct {
	Source  vmDiskSource `xml:"source"`
	Backing *vmBacking   `xml:"backingStore"`
}
type vmDiskDescription struct {
	Device string       `xml:"device,attr"`
	Type   string       `xml:"type,attr"`
	Source vmDiskSource `xml:"source"`
	Driver struct {
		Type string `xml:"type,attr"`
	} `xml:"driver"`
	Target struct {
		Dev string `xml:"dev,attr"`
	} `xml:"target"`
	Backing *vmBacking `xml:"backingStore"`
}

func vmDisks(raw string) (map[string]vmDiskDescription, error) {
	var cfg struct {
		Disks []vmDiskDescription `xml:"devices>disk"`
	}
	if e := xml.Unmarshal([]byte(raw), &cfg); e != nil {
		return nil, e
	}
	out := map[string]vmDiskDescription{}
	for _, d := range cfg.Disks {
		_, exists := out[d.Target.Dev]
		if exists || !safe(d.Target.Dev) {
			return nil, errTarget
		}
		out[d.Target.Dev] = d
	}
	return out, nil
}
func (n NativeVMs) DiskConfiguration(ctx context.Context, id string) (Fields, error) {
	_, raw, e := n.readXML(ctx, id, "--inactive")
	if e != nil {
		return Fields{}, e
	}
	disks, e := vmDisks(raw)
	if e != nil {
		return Fields{}, e
	}
	values := map[string]string{"uuid": id, "saved_digest": hash(raw)}
	for drive, d := range disks {
		values[drive+".device"] = d.Device
		values[drive+".format"] = d.Driver.Type
		if d.Source.File != "" {
			values[drive+".image"] = filepath.Base(d.Source.File)
		}
		depth := 0
		for b := d.Backing; b != nil; b = b.Backing {
			path := b.Source.File
			if path == "" {
				path = b.Source.Dev
			}
			if path == "" {
				if b.Backing != nil {
					return Fields{}, errTarget
				}
				break
			}
			values[drive+".backing."+strconv.Itoa(depth)] = filepath.Base(path)
			depth++
		}
		values[drive+".backing_depth"] = strconv.Itoa(depth)
	}
	return Fields{Values: values}, nil
}

type vmDiskPlan struct {
	dir, local, source, kind, drive, version string
	capacity                                 int64
}

func (n NativeVMs) imageCapacity(ctx context.Context, p vmDiskPlan) (int64, error) {
	raw, e := n.tool.run(ctx, qemuImg, "info", "--output=json", "-f", p.kind, p.local)
	if e != nil {
		return 0, e
	}
	var info struct {
		Format  string
		Size    int64  `json:"virtual-size"`
		Backing string `json:"backing-filename"`
	}
	if json.Unmarshal([]byte(raw), &info) != nil || info.Format != p.kind || info.Size <= 0 || info.Backing != "" {
		return 0, errTarget
	}
	return info.Size, nil
}
func (n NativeVMs) prepareDisk(ctx context.Context, action, id string, in map[string]any) (vmDiskPlan, error) {
	p := vmDiskPlan{drive: in["drive"].(string)}
	_, raw, e := n.readXML(ctx, id, "--inactive", "--security-info")
	if e != nil {
		return p, e
	}
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil || state != "shut off" {
		return p, errTarget
	}
	all, e := vmDisks(raw)
	if e != nil {
		return p, e
	}
	config, e := regular(n.vmPath("/boot/config/domain.cfg"))
	if e != nil {
		return p, e
	}
	dir := strings.TrimSuffix(parseINI(string(config))[""]["DOMAINDIR"], "/")
	if filepath.Clean(dir) != dir || !strings.HasPrefix(dir, "/mnt/") {
		return p, errTarget
	}
	root := n.vmPath(dir)
	real, e := filepath.EvalSymlinks(root)
	if e != nil || real != root {
		return p, errTarget
	}
	p.dir = filepath.Join(root, id)
	d, exists := all[p.drive]
	if action == "vm.disk.create" {
		if exists {
			return p, errTarget
		}
		p.kind = in["format"].(string)
	} else {
		if !exists || d.Device != "disk" || d.Type != "file" || d.Backing != nil && d.Backing.Source.File != "" {
			return p, errTarget
		}
		p.kind = d.Driver.Type
	}
	if p.kind != "raw" && p.kind != "qcow2" {
		return p, errTarget
	}
	p.source = filepath.Join(dir, id, p.drive+"."+p.kind)
	p.local = n.vmPath(p.source)
	real, e = filepath.EvalSymlinks(p.dir)
	if e != nil && (!errors.Is(e, os.ErrNotExist) || action != "vm.disk.create") {
		return p, e
	}
	if e == nil && real != p.dir {
		return p, errTarget
	}
	gen := raw + "\x00" + p.source
	if action == "vm.disk.create" {
		if _, e = os.Lstat(p.local); !errors.Is(e, os.ErrNotExist) {
			return p, errTarget
		}
	} else {
		// Writes affect only images provisioned at this UUID and drive's fixed
		// path. Retain arbitrary existing disks and backing chains for listing.
		if d.Source.File != p.source {
			return p, errTarget
		}
		st, e := os.Lstat(p.local)
		if e != nil || !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1 {
			return p, errTarget
		}
		f, e := os.Open(p.local)
		if e != nil {
			return p, e
		}
		version, e := cloneFileVersion(f, p.kind)
		f.Close()
		if e != nil {
			return p, e
		}
		gen += "\x00" + version
		p.capacity, e = n.imageCapacity(ctx, p)
		if e != nil {
			return p, e
		}
		if action == "vm.disk.resize" && p.capacity >= int64(in["size_mib"].(float64))<<20 {
			return p, errTarget
		}
	}
	p.version = hash(gen)
	return p, nil
}
func (n NativeVMs) changeDisk(ctx context.Context, action, id string, in map[string]any) (Reference, error) {
	p, e := n.prepareDisk(ctx, action, id, in)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	size := int64(0)
	if s, ok := in["size_mib"].(float64); ok {
		size = int64(s) << 20
	}
	commit := false
	switch action {
	case "vm.disk.create":
		dirExisted := true
		if _, st := os.Stat(p.dir); errors.Is(st, os.ErrNotExist) {
			dirExisted = false
		}
		attached := false
		// Undo what this call created, newest first: detach the disk from the
		// domain, remove the image file, then drop the directory if we made it.
		undo := func() {
			if attached {
				_, _ = n.tool.run(ctx, virsh, "detach-disk", id, p.drive, "--config")
			}
			_ = os.Remove(p.local)
			if !dirExisted {
				_ = os.Remove(p.dir)
			}
		}
		if e = os.Mkdir(p.dir, 0700); e != nil && !errors.Is(e, os.ErrExist) {
			return Reference{}, ErrNotApplied
		}
		real, e := filepath.EvalSymlinks(p.dir)
		if e != nil || real != p.dir {
			undo()
			return Reference{}, ErrNotApplied
		}
		f, e := os.OpenFile(p.local, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			undo()
			return Reference{}, ErrNotApplied
		}
		if e = f.Close(); e != nil {
			undo()
			return Reference{}, e
		}
		if _, e = n.tool.run(ctx, qemuImg, "create", "-q", "-f", p.kind, p.local, strconv.FormatInt(size, 10)); e != nil {
			undo()
			return Reference{}, e
		}
		if cap, e := n.imageCapacity(ctx, p); e != nil || cap != size {
			undo()
			return Reference{}, errTarget
		}
		_, e = n.tool.run(ctx, virsh, "attach-disk", id, p.source, p.drive, "--sourcetype", "file", "--targetbus", "virtio", "--subdriver", p.kind, "--config")
		if e != nil {
			undo()
			return Reference{}, e
		}
		attached = true
		// The readback below must not leave a half-created disk behind either.
		defer func() {
			if !commit && attached {
				undo()
			}
		}()
	case "vm.disk.resize":
		if _, e = n.tool.run(ctx, qemuImg, "resize", "-q", "-f", p.kind, p.local, strconv.FormatInt(size, 10)); e != nil {
			return Reference{}, e
		}
	case "vm.disk.detach":
		if _, e = n.tool.run(ctx, virsh, "detach-disk", id, p.drive, "--config"); e != nil {
			return Reference{}, e
		}
	}
	_, xml, e := n.readXML(ctx, id, "--inactive")
	if e != nil {
		return Reference{}, e
	}
	all, e := vmDisks(xml)
	if e != nil {
		return Reference{}, e
	}
	d, exists := all[p.drive]
	if exists != (action != "vm.disk.detach") || exists && (d.Source.File != p.source || d.Driver.Type != p.kind) {
		return Reference{}, errTarget
	}
	cap, e := n.imageCapacity(ctx, p)
	if e != nil || (size != 0 && cap != size) || (size == 0 && cap != p.capacity) {
		return Reference{}, errTarget
	}
	commit = true
	return vmReceipt(id, map[string]string{"drive": p.drive, "format": p.kind, "capacity_bytes": fmt.Sprint(cap), "attached": strconv.FormatBool(exists), "saved_digest": hash(xml)}), nil
}
