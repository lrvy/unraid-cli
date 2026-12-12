package adapters

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// Clone offline file-backed guests. A backing chain, external data file, host
// device, shared firmware state or a device with unmapped host storage requires
// a distinct copy procedure. Stop before reserving the destination in that case.
type cloneDisk struct{ source, dest, format, version, drive string }
type cloneSpec struct {
	xml, dir, generation, storage string
	disks                         []cloneDisk
	emptyCD                       []string
}

func checkedCloneXML(raw string) error {
	dec := xml.NewDecoder(strings.NewReader(raw))
	var stack []string
	for {
		tok, e := dec.Token()
		if e == io.EOF {
			return nil
		}
		if e != nil {
			return e
		}
		switch v := tok.(type) {
		case xml.StartElement:
			path := strings.Join(stack, "/")
			k := v.Name.Local
			knownMetadata := path == "domain/metadata" && k == "vmtemplate" && (v.Name.Space == "http://unraid" || v.Name.Space == "unraid")
			if v.Name.Space != "" && !knownMetadata {
				return errTarget
			}
			switch path {
			case "domain":
				if !slices.Contains(strings.Fields("name uuid genid description title metadata memory currentMemory vcpu resource os cpu features clock pm on_poweroff on_reboot on_crash devices seclabel"), k) {
					return errTarget
				}
			case "domain/metadata":
				if !knownMetadata {
					return errTarget
				}
			case "domain/metadata/vmtemplate", "domain/seclabel", "domain/devices/audio":
				return errTarget
			case "domain/devices/channel", "domain/devices/serial", "domain/devices/console":
				if !slices.Contains(strings.Fields("target address alias"), k) {
					return errTarget
				}
			case "domain/os":
				if !slices.Contains(strings.Fields("type boot bootmenu bios"), k) {
					return errTarget
				}
			case "domain/devices":
				if !slices.Contains(strings.Fields("emulator disk controller input video memballoon interface graphics audio channel console serial"), k) {
					return errTarget
				}
			case "domain/devices/disk":
				if !slices.Contains(strings.Fields("driver source target address boot serial readonly alias backingStore"), k) {
					return errTarget
				}
			case "domain/devices/disk/source", "domain/devices/disk/backingStore":
				return errTarget
			case "domain/devices/interface":
				if !slices.Contains(strings.Fields("mac source model address alias link boot"), k) {
					return errTarget
				}
			}
			attrs := map[string]string{}
			for _, a := range v.Attr {
				attrs[a.Name.Local] = a.Value
			}
			switch path + "/" + k {
			case "domain/os":
				if attrs["firmware"] != "" {
					return errTarget
				}
			case "domain/seclabel":
				if attrs["type"] != "dynamic" && attrs["type"] != "none" {
					return errTarget
				}
			case "domain/devices/audio":
				if attrs["type"] != "none" && attrs["type"] != "spice" {
					return errTarget
				}
			case "domain/devices/channel":
				if attrs["type"] != "unix" && attrs["type"] != "spicevmc" {
					return errTarget
				}
			case "domain/devices/console", "domain/devices/serial":
				if attrs["type"] != "pty" {
					return errTarget
				}
			case "domain/devices/interface":
				if attrs["type"] != "bridge" && attrs["type"] != "network" {
					return errTarget
				}
			case "domain/devices/graphics":
				if attrs["autoport"] != "yes" || attrs["socket"] != "" || attrs["websocket"] != "" && attrs["websocket"] != "-1" {
					return errTarget
				}
			case "domain/devices/graphics/listen":
				if attrs["type"] != "address" {
					return errTarget
				}
			case "domain/devices/input":
				if attrs["type"] != "mouse" && attrs["type"] != "keyboard" && attrs["type"] != "tablet" {
					return errTarget
				}
			case "domain/devices/disk":
				if attrs["type"] != "file" || (attrs["device"] != "disk" && attrs["device"] != "cdrom") {
					return errTarget
				}
			case "domain/devices/disk/source":
				if len(attrs) > 1 || len(attrs) == 1 && attrs["file"] == "" {
					return errTarget
				}
			}
			stack = append(stack, k)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		}
	}
}

func (n NativeVMs) prepareClone(ctx context.Context, id string, in map[string]any) (cloneSpec, error) {
	var spec cloneSpec
	dst := in["new_uuid"].(string)
	if e := n.absent(ctx, dst); e != nil {
		return spec, e
	}
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil || state != "shut off" {
		return spec, errTarget
	}
	_, raw, e := n.readXML(ctx, id, "--inactive", "--security-info")
	if e != nil {
		return spec, e
	}
	if e = checkedCloneXML(raw); e != nil {
		return spec, e
	}
	config, e := regular(n.vmPath("/boot/config/domain.cfg"))
	if e != nil {
		return spec, e
	}
	dir := strings.TrimSuffix(parseINI(string(config))[""]["DOMAINDIR"], "/")
	if filepath.Clean(dir) != dir || !strings.HasPrefix(dir, "/mnt/") {
		return spec, errTarget
	}
	root := n.vmPath(dir)
	real, e := filepath.EvalSymlinks(root)
	if e != nil || real != root {
		return spec, errTarget
	}
	spec.dir = filepath.Join(root, dst)
	spec.storage = dir
	if _, e = os.Lstat(spec.dir); !errors.Is(e, os.ErrNotExist) {
		return spec, errTarget
	}
	const diskPath = "domain/devices/disk"
	const source = diskPath + "/source"
	nodes, e := powerXML([]byte(raw), "domain/name", "domain/uuid", "domain/devices/interface/mac", "domain/genid", diskPath, source, diskPath+"/driver")
	if e != nil || len(nodes["domain/name"]) != 1 || len(nodes["domain/uuid"]) != 1 {
		return spec, errTarget
	}
	node := nodes["domain/name"][0]
	edits := []powerXMLEdit{{node.body, node.closing, in["name"].(string)}}
	node = nodes["domain/uuid"][0]
	edits = append(edits, powerXMLEdit{node.body, node.closing, dst})
	for _, v := range nodes["domain/devices/interface/mac"] {
		edits = append(edits, powerXMLEdit{v.start, v.end, ""})
	}
	for _, v := range nodes["domain/genid"] {
		edits = append(edits, powerXMLEdit{v.start, v.end, "<genid/>"})
	}
	gen := raw + "\x00" + dir
	for _, diskNode := range nodes[diskPath] {
		var desc vmDiskDescription
		if xml.Unmarshal([]byte(raw[diskNode.start:diskNode.end]), &desc) != nil || !safe(desc.Target.Dev) {
			return spec, errTarget
		}
		if desc.Device == "cdrom" {
			if desc.Source.File != "" || desc.Source.Dev != "" {
				return spec, errTarget
			}
			spec.emptyCD = append(spec.emptyCD, desc.Target.Dev)
			continue
		}
		var node *powerXMLNode
		for j := range nodes[source] {
			v := &nodes[source][j]
			if v.start >= diskNode.start && v.end <= diskNode.end {
				if node != nil {
					return spec, errTarget
				}
				node = v
			}
		}
		if node == nil || len(node.attrs) != 1 {
			return spec, errTarget
		}
		kind := desc.Driver.Type
		if kind != "raw" && kind != "qcow2" {
			return spec, errTarget
		}
		file := node.attrs[0].Value
		if !strings.HasPrefix(file, dir+"/") || filepath.Clean(file) != file {
			return spec, errTarget
		}
		local := n.vmPath(file)
		real, e := filepath.EvalSymlinks(local)
		if e != nil || real != local {
			return spec, errTarget
		}
		f, e := os.Open(local)
		if e != nil {
			return spec, e
		}
		version, e := cloneFileVersion(f, kind)
		f.Close()
		if e != nil {
			return spec, e
		}
		filename := "vdisk" + strconv.Itoa(len(spec.disks)+1) + "." + kind
		target := filepath.Join(dir, dst, filename)
		var escaped bytes.Buffer
		xml.EscapeText(&escaped, []byte(target))
		edits = append(edits, powerXMLEdit{node.start, node.end, "<source file=\"" + escaped.String() + "\"/>"})
		spec.disks = append(spec.disks, cloneDisk{local, n.vmPath(target), kind, version, desc.Target.Dev})
		gen += "\x00" + version
	}
	updated, e := powerXMLChanges([]byte(raw), edits)
	if e != nil {
		return spec, e
	}
	spec.xml = string(updated)
	spec.generation = hash(gen)
	return spec, nil
}

func cloneFileVersion(f *os.File, kind string) (string, error) {
	s, e := f.Stat()
	if e != nil || !s.Mode().IsRegular() || s.Size() == 0 {
		return "", errTarget
	}
	if kind == "qcow2" {
		var header [104]byte
		if _, e = f.ReadAt(header[:], 0); e != nil {
			return "", e
		}
		version := binary.BigEndian.Uint32(header[4:])
		if string(header[:4]) != "QFI\xfb" || (version != 2 && version != 3) || binary.BigEndian.Uint64(header[8:]) != 0 || binary.BigEndian.Uint32(header[16:]) != 0 || version == 3 && binary.BigEndian.Uint64(header[72:]) != 0 {
			return "", errTarget
		}
	}
	st := s.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d:%d:%d", st.Dev, st.Ino, s.Size(), s.ModTime().UnixNano()), nil
}
func (n NativeVMs) cloneVersion(ctx context.Context, id string, in map[string]any) (string, error) {
	s, e := n.prepareClone(ctx, id, in)
	return s.generation, e
}

func copyCloneDisk(ctx context.Context, d cloneDisk, dest *os.File) (string, error) {
	source, e := os.Open(d.source)
	if e != nil {
		return "", e
	}
	defer source.Close()
	version, e := cloneFileVersion(source, d.format)
	if e != nil || version != d.version {
		return "", errTarget
	}
	buf := make([]byte, 1<<20)
	zeros := make([]byte, len(buf))
	digest := sha256.New()
	var size int64
	for {
		if e = ctx.Err(); e != nil {
			return "", e
		}
		n, readErr := source.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			digest.Write(chunk)
			size += int64(n)
			if bytes.Equal(chunk, zeros[:n]) {
				_, e = dest.Seek(int64(n), io.SeekCurrent)
			} else {
				_, e = dest.Write(chunk)
			}
			if e != nil {
				return "", e
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", readErr
		}
	}
	if e = dest.Truncate(size); e != nil {
		return "", e
	}
	if e = dest.Sync(); e != nil {
		return "", e
	}
	if _, e = dest.Seek(0, io.SeekStart); e != nil {
		return "", e
	}
	confirmed := sha256.New()
	if _, e = io.Copy(confirmed, dest); e != nil || !bytes.Equal(digest.Sum(nil), confirmed.Sum(nil)) {
		return "", errTarget
	}
	if after, e := cloneFileVersion(source, d.format); e != nil || after != version {
		return "", errTarget
	}
	return hex.EncodeToString(confirmed.Sum(nil)), nil
}

func (n NativeVMs) clone(ctx context.Context, id string, in map[string]any) (Reference, error) {
	s, e := n.prepareClone(ctx, id, in)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	if e = os.Mkdir(s.dir, 0700); e != nil {
		return Reference{}, ErrNotApplied
	}
	// Remove only files this operation reserved before attempting define. Once
	// libvirt may have referenced the disks, retain them for reconciliation.
	attempted := false
	owned := map[string]os.FileInfo{}
	defer func() {
		if !attempted {
			for path, original := range owned {
				if current, e := os.Lstat(path); e == nil && os.SameFile(original, current) {
					os.Remove(path)
				}
			}
			os.Remove(s.dir)
		}
	}()
	values := map[string]string{"source_uuid": id, "disks": strconv.Itoa(len(s.disks))}
	for i, d := range s.disks {
		dest, e := os.OpenFile(d.dest, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return Reference{}, e
		}
		st, e := dest.Stat()
		if e != nil {
			dest.Close()
			return Reference{}, e
		}
		owned[d.dest] = st
		digest, e := copyCloneDisk(ctx, d, dest)
		if closeErr := dest.Close(); e == nil {
			e = closeErr
		}
		if e != nil {
			return Reference{}, e
		}
		values["disk_"+strconv.Itoa(i+1)+"_sha256"] = digest
	}
	dst := in["new_uuid"].(string)
	if e = n.absent(ctx, dst); e != nil {
		return Reference{}, e
	}
	_, raw, e := n.readXML(ctx, id, "--inactive", "--security-info")
	if e != nil {
		return Reference{}, e
	}
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil || state != "shut off" {
		return Reference{}, errTarget
	}
	gen := raw + "\x00" + s.storage
	for _, d := range s.disks {
		f, e := os.Open(d.source)
		if e != nil {
			return Reference{}, e
		}
		version, e := cloneFileVersion(f, d.format)
		f.Close()
		if e != nil {
			return Reference{}, e
		}
		gen += "\x00" + version
	}
	if hash(gen) != s.generation {
		return Reference{}, errTarget
	}
	attempted = true
	if e = n.define(ctx, s.xml); e != nil {
		return Reference{}, e
	}
	after, raw, e := n.readXML(ctx, dst, "--inactive")
	if e != nil || after.Name != in["name"] || len(after.Disks) != len(s.disks)+len(s.emptyCD) {
		return Reference{}, errTarget
	}
	observed, e := vmDisks(raw)
	if e != nil {
		return Reference{}, e
	}
	for _, d := range s.disks {
		if n.vmPath(observed[d.drive].Source.File) != d.dest || observed[d.drive].Driver.Type != d.format {
			return Reference{}, errTarget
		}
	}
	for _, drive := range s.emptyCD {
		if path, e := after.media(drive); e != nil || path != "" {
			return Reference{}, errTarget
		}
	}
	state, e = n.tool.run(ctx, virsh, "domstate", dst)
	if e != nil || state != "shut off" {
		return Reference{}, errTarget
	}
	values["state"] = state
	values["saved_digest"] = hash(raw)
	return vmReceipt(dst, values), nil
}
