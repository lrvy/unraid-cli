package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

// Unraid stores external snapshots in its per-domain JSON database and removes
// libvirt's copy of their metadata. The two inventories are independent.
type externalDisk struct {
	Attr   map[string]string `json:"@attributes"`
	Source struct {
		Attr map[string]string `json:"@attributes"`
	} `json:"source"`
	Driver struct {
		Attr map[string]string `json:"@attributes"`
	} `json:"driver"`
}
type externalRecord struct {
	UUID             string                       `json:"domain_uuid,omitempty"`
	Name             string                       `json:"name"`
	State            string                       `json:"state"`
	Method           string                       `json:"method"`
	Parent           string                       `json:"parent"`
	Created          string                       `json:"creationtime"`
	Primary          string                       `json:"primarypath"`
	Disks            []externalDisk               `json:"disks"`
	Backing          map[string][]string          `json:"backing"`
	Memory           map[string]map[string]string `json:"memory"`
	MemoryIdentity   string                       `json:"memory_identity,omitempty"`
	ParentIdentities map[string][]string          `json:"parent_identities,omitempty"`
}
type externalImageLayer struct{ path, kind, stamp string }
type externalVolume struct {
	drive, dir, stem, overlay string
	active, checkpoint        []externalImageLayer
}
type externalPlan struct {
	dbPath, name, xml, generation string
	original                      []byte
	records                       map[string]json.RawMessage
	volumes                       []externalVolume
	skip                          []string
	removeImages                  bool
	branch                        string
	live, memory                  bool
	liveXML, memoryIdentity       string
}

var externalName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)

func (n NativeVMs) externalDB(vmName string) (string, map[string]json.RawMessage, []byte, error) {
	if !safe(vmName) {
		return "", nil, nil, errTarget
	}
	root := n.vmPath("/etc/libvirt/qemu/snapshotdb")
	parent := filepath.Join(root, vmName)
	path := filepath.Join(parent, "snapshots.db")
	for _, dir := range []string{root, parent} {
		s, e := os.Lstat(dir)
		if errors.Is(e, os.ErrNotExist) {
			real, e := filepath.EvalSymlinks(filepath.Dir(dir))
			if e != nil || real != filepath.Dir(dir) {
				return "", nil, nil, errTarget
			}
			return path, map[string]json.RawMessage{}, nil, nil
		}
		real, x := filepath.EvalSymlinks(dir)
		if e != nil || x != nil || real != dir || !s.IsDir() {
			return "", nil, nil, errTarget
		}
	}
	s, e := os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		return path, map[string]json.RawMessage{}, nil, nil
	}
	if e != nil || !s.Mode().IsRegular() || s.Size() > 8<<20 {
		return "", nil, nil, errTarget
	}
	b, e := regular(path)
	if e != nil {
		return "", nil, nil, e
	}
	rows := map[string]json.RawMessage{}
	if !bytes.Equal(bytes.TrimSpace(b), []byte("[]")) {
		if json.Unmarshal(b, &rows) != nil || rows == nil {
			return "", nil, nil, errTarget
		}
	}
	return path, rows, b, nil
}
func (n NativeVMs) ExternalSnapshots(ctx context.Context, id string) (Fields, error) {
	d, _, e := n.readXML(ctx, id, "--inactive")
	if e != nil {
		return Fields{}, e
	}
	_, rows, raw, e := n.externalDB(d.Name)
	if e != nil {
		return Fields{}, e
	}
	v := map[string]string{"uuid": id, "count": strconv.Itoa(len(rows)), "registry_digest": hash(string(raw))}
	for name, b := range rows {
		var read struct {
			Name, State, Method, XML string
			UUID                     string `json:"domain_uuid"`
		}
		if json.Unmarshal(b, &read) != nil || name != read.Name || !safe(name) {
			return Fields{}, errTarget
		}
		var image struct {
			UUID string `xml:"uuid"`
		}
		if read.UUID != id {
			if read.UUID != "" {
				return Fields{}, errTarget
			}
			if xml.Unmarshal([]byte(read.XML), &image) != nil || image.UUID != id {
				var r externalRecord
				if json.Unmarshal(b, &r) != nil || !n.legacySnapshotOwned(ctx, id, d, r) {
					return Fields{}, errTarget
				}
			}
		}
		v[name+".method"] = read.Method
		v[name+".state"] = read.State
	}
	return Fields{Values: v}, nil
}

// Preserve tuning, labels and all other attributes or children. Only the file
// and image format change when a stopped VM pivots back to its parent.
func vmAttributeEdit(raw string, node powerXMLNode, tag, key, old, value string) (powerXMLEdit, error) {
	attrs := node.attrs
	found := false
	for i := range attrs {
		if attrs[i].Name.Space != "" {
			return powerXMLEdit{}, errTarget
		}
		if attrs[i].Name.Local == key {
			if found || attrs[i].Value != old {
				return powerXMLEdit{}, errTarget
			}
			attrs[i].Value = value
			found = true
		}
	}
	if !found {
		return powerXMLEdit{}, errTarget
	}
	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	if e := enc.EncodeToken(xml.StartElement{Name: xml.Name{Local: tag}, Attr: attrs}); e != nil {
		return powerXMLEdit{}, e
	}
	if e := enc.Flush(); e != nil {
		return powerXMLEdit{}, e
	}
	replacement := buf.String()
	if strings.HasSuffix(raw[node.start:node.body], "/>") {
		replacement = strings.TrimSuffix(replacement, ">") + "/>"
	}
	return powerXMLEdit{node.start, node.body, replacement}, nil
}

func (n NativeVMs) prepareExternal(ctx context.Context, action, id string, in map[string]any) (externalPlan, error) {
	p := externalPlan{name: in["name"].(string), removeImages: in["delete_images"] == true}
	p.branch, _ = in["branch"].(string)
	p.memory, _ = in["memory"].(bool)
	def, raw, e := n.readXML(ctx, id, "--inactive", "--security-info")
	if e != nil {
		return p, e
	}
	p.xml = raw
	var extras struct {
		TPM []struct{} `xml:"devices>tpm"`
		OS  struct {
			Firmware string     `xml:"firmware,attr"`
			NVRAM    []struct{} `xml:"nvram"`
		} `xml:"os"`
	}
	if xml.Unmarshal([]byte(raw), &extras) != nil || len(extras.TPM)+len(extras.OS.NVRAM) > 0 || extras.OS.Firmware != "" {
		return p, errTarget
	}
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil {
		return p, e
	}
	if state != "shut off" {
		if state != "running" || action != "vm.external_snapshot.create" {
			return p, errTarget
		}
		if _, explicit := in["memory"]; !explicit {
			return p, errTarget
		}
		p.live = true
		p.liveXML, e = n.liveExternalSources(ctx, id, raw)
		if e != nil {
			return p, e
		}
	} else if action == "vm.external_snapshot.create" && p.memory {
		return p, errTarget
	}
	if _, e = n.managedImage(ctx, id, false); e != nil {
		return p, e
	}
	internal, e := n.snapshotNames(ctx, id)
	if e != nil || len(internal.Items) != 0 {
		return p, errTarget
	}
	cfg, e := regular(n.vmPath("/boot/config/domain.cfg"))
	if e != nil {
		return p, e
	}
	root := strings.TrimSuffix(parseINI(string(cfg))[""]["DOMAINDIR"], "/")
	if !strings.HasPrefix(root, "/mnt/") || filepath.Clean(root) != root {
		return p, errTarget
	}
	p.dbPath, p.records, p.original, e = n.externalDB(def.Name)
	if e != nil {
		return p, e
	}
	row, exists := p.records[p.name]
	create := action == "vm.external_snapshot.create"
	if p.branch != "" {
		if _, exists := p.records[p.branch]; exists || !externalName.MatchString(p.branch) || action != "vm.external_snapshot.revert" {
			return p, errTarget
		}
	}
	if create == exists {
		return p, errTarget
	}
	var snap externalRecord
	if !create && (json.Unmarshal(row, &snap) != nil || !offlineRecord(snap, id, p.name)) {
		return p, errTarget
	}
	if !create && snap.UUID == "" && !n.legacySnapshotOwned(ctx, id, def, snap) {
		return p, errTarget
	}
	selected, e := catalog.VMExternalDrives(in)
	if e != nil {
		return p, e
	}
	disks, e := vmDisks(raw)
	if e != nil {
		return p, e
	}
	for drive, d := range disks {
		if d.Device == "cdrom" {
			p.skip = append(p.skip, drive)
			continue
		}
		if !slices.Contains(selected, drive) || d.Device != "disk" || d.Type != "file" {
			return p, errTarget
		}
	}
	slices.Sort(p.skip)
	if len(disks) != len(selected)+len(p.skip) {
		return p, errTarget
	}
	if !create {
		seen := map[string]bool{}
		for _, entry := range snap.Disks {
			name, mode := entry.Attr["name"], entry.Attr["snapshot"]
			if seen[name] || !(mode == "external" && slices.Contains(selected, name) || mode == "no" && slices.Contains(p.skip, name)) {
				return p, errTarget
			}
			seen[name] = true
		}
		for _, name := range selected {
			if !seen[name] {
				return p, errTarget
			}
		}
	}
	var newer []string
	if rows, ok := in["newer"].([]any); ok {
		for _, x := range rows {
			newer = append(newer, x.(string))
		}
	}
	unique := map[string]bool{}
	gen := raw + "\x00" + string(p.original) + "\x00" + root + "\x00" + p.liveXML
	for _, drive := range selected {
		d := disks[drive]
		if d.Device != "disk" || d.Type != "file" {
			return p, errTarget
		}
		v := externalVolume{drive: drive, dir: filepath.Dir(d.Source.File)}
		if v.dir != filepath.Join(root, id) && (!safe(def.Name) || v.dir != filepath.Join(root, def.Name)) {
			return p, errTarget
		}
		v.stem = strings.TrimSuffix(filepath.Base(d.Source.File), filepath.Ext(d.Source.File))
		if !safe(v.stem) || unique[v.dir+"/"+v.stem] {
			return p, errTarget
		}
		unique[v.dir+"/"+v.stem] = true
		v.overlay = filepath.Join(v.dir, v.stem+"."+p.name+"qcow2")
		v.active, e = n.externalChainMode(ctx, v, d.Source.File, d.Driver.Type, p.live)
		if e != nil {
			return p, e
		}
		// Every active overlay is tied to the VM's native snapshot database.
		for i, layer := range v.active[:len(v.active)-1] {
			name := v.snapshotAt(layer.path)
			var record externalRecord
			if json.Unmarshal(p.records[name], &record) != nil || !offlineRecord(record, id, name) || !volumeRecorded(record, v.drive, imagePaths(v.active[i:])) {
				return p, errTarget
			}
		}
		if create {
			if _, e = os.Lstat(n.vmPath(v.overlay)); !errors.Is(e, os.ErrNotExist) {
				return p, errTarget
			}
			v.checkpoint = append([]externalImageLayer{{path: v.overlay, kind: "qcow2"}}, v.active...)
		} else {
			v.checkpoint, e = n.externalChain(ctx, v, v.overlay, "qcow2")
			if e != nil || len(v.checkpoint) < 2 || (!volumeRecorded(snap, drive, imagePaths(v.checkpoint)) || snap.Parent != parentName(v)) {
				return p, errTarget
			}
			i := slices.Index(imagePaths(v.active), v.overlay)
			if action == "vm.external_snapshot.revert" {
				if p.branch != "" {
					if !branchSelection(v, p.name, newer, n.checkpointParentIdentities(v, snap)) {
						return p, errTarget
					}
					next := filepath.Join(v.dir, v.stem+"."+p.branch+"qcow2")
					if _, err := os.Lstat(n.vmPath(next)); !errors.Is(err, os.ErrNotExist) {
						return p, errTarget
					}
				} else if i < 0 || len(newer) != i {
					return p, errTarget
				}
				for index, name := range newer {
					if p.branch == "" && v.snapshotAt(v.active[index].path) != name {
						return p, errTarget
					}
				}
			} else if i >= 0 {
				return p, errTarget
			}
		}
		for _, c := range [][]externalImageLayer{v.active, v.checkpoint} {
			for _, l := range c {
				gen += "\x00" + l.path + "\x00" + l.stamp
			}
		}
		if len(p.volumes) > 0 && create && parentName(p.volumes[0]) != parentName(v) {
			return p, errTarget
		}
		p.volumes = append(p.volumes, v)
	}
	if p.live && p.memory {
		if err := n.checkMemoryPaths(p); err != nil {
			return p, err
		}
	}
	if !create && snap.State == "running" {
		mem, _ := p.memoryFiles()
		if snap.Memory["@attributes"]["file"] != mem || snap.MemoryIdentity == "" && (snap.UUID != "" || snap.ParentIdentities != nil) {
			return p, errTarget
		}
		p.memoryIdentity, e = n.savedExternalMemory(ctx, id, p)
		if e != nil || snap.MemoryIdentity != "" && p.memoryIdentity != snap.MemoryIdentity {
			return p, errTarget
		}
		gen += "\x00" + p.memoryIdentity
		if action == "vm.external_snapshot.revert" && (!p.memory || p.branch == "") {
			return p, errTarget
		}
	} else if !create && p.memory {
		return p, errTarget
	}
	if action == "vm.external_snapshot.remove" {
		for name, raw := range p.records {
			if name == p.name {
				continue
			}
			var other externalRecord
			if json.Unmarshal(raw, &other) != nil {
				return p, errTarget
			}
			for _, file := range p.removalPaths() {
				if recordUsesImages(other, file) {
					return p, errTarget
				}
			}
		}
		if p.removeImages {
			references, e := n.unusedSnapshotImages(ctx, id, p)
			if e != nil {
				return p, e
			}
			gen += "\x00" + references
		}
	}
	p.generation = hash(gen)
	return p, nil
}
func (n NativeVMs) changeExternal(ctx context.Context, action, id string, in map[string]any, expected string) (Reference, error) {
	lock, e := n.snapshotLock(id)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	defer lock.Close()
	p, e := n.prepareExternal(ctx, action, id, in)
	if e != nil || p.generation != expected {
		return Reference{}, ErrNotApplied
	}
	if p.branch != "" {
		return n.changeExternalBranch(ctx, id, p)
	}
	switch action {
	case "vm.external_snapshot.create":
		args := []string{"snapshot-create-as", id, "--name", p.name, "--atomic"}
		var originalXML os.FileInfo
		if p.memory {
			if originalXML, e = n.writeRunningDefinition(p); e != nil {
				return Reference{}, e
			}
			mem, _ := p.memoryFiles()
			args = append(args, "--live", "--memspec", strings.ReplaceAll(mem, ",", ",,")+",snapshot=external")
		} else {
			args = append(args, "--disk-only")
		}
		for _, v := range p.volumes {
			args = append(args, "--diskspec", v.drive+",snapshot=external,file="+strings.ReplaceAll(v.overlay, ",", ",,"))
		}
		for _, drive := range p.skip {
			args = append(args, "--diskspec", drive+",snapshot=no")
		}
		runner := n.tool
		if p.memory {
			runner = n.memoryTransferTool()
		}
		if _, e = runner.run(ctx, virsh, args...); e != nil {
			n.retireUnusedRunningDefinition(ctx, id, p, originalXML)
			return Reference{}, e
		}
		snap, _, e := n.snapshotDefinition(ctx, id, p.name)
		if e != nil {
			return Reference{}, e
		}
		row := externalRecord{UUID: id, Name: p.name, State: "shutoff", Method: "QEMU", Parent: parentName(p.volumes[0]), Created: snap.Created, Primary: p.volumes[0].dir, Backing: map[string][]string{}, Memory: map[string]map[string]string{"@attributes": {"snapshot": "no"}}}
		for _, v := range p.volumes {
			d := externalDisk{Attr: map[string]string{"name": v.drive, "snapshot": "external"}}
			d.Source.Attr = map[string]string{"file": v.overlay}
			d.Driver.Attr = map[string]string{"type": "qcow2"}
			row.Disks = append(row.Disks, d)
			chain := imagePaths(v.checkpoint)
			row.Backing[v.drive] = chain
			reverse := slices.Clone(chain)
			slices.Reverse(reverse)
			row.Backing["r"+v.drive] = reverse
		}
		if p.live {
			row.State = snap.State
			if p.memory {
				if snap.State != "running" {
					return Reference{}, errTarget
				}
				mem, _ := p.memoryFiles()
				row.Memory["@attributes"] = map[string]string{"snapshot": "external", "file": mem}
				row.MemoryIdentity, e = n.savedExternalMemory(ctx, id, p)
				if e != nil {
					return Reference{}, e
				}
			} else if snap.State != "disk-snapshot" {
				return Reference{}, errTarget
			}
		}
		row.ParentIdentities = map[string][]string{}
		for _, v := range p.volumes {
			observed, err := n.externalChainMode(ctx, v, v.overlay, "qcow2", p.live)
			if err != nil || len(observed) < 2 || !slices.Equal(imagePaths(observed), imagePaths(v.checkpoint)) {
				return Reference{}, errTarget
			}
			row.ParentIdentities[v.drive] = layerIdentities(observed[1:])
		}
		b, e := json.Marshal(row)
		if e != nil {
			return Reference{}, e
		}
		p.records[p.name] = b
	case "vm.external_snapshot.revert":
		updated, e := restoreExternalXML(p)
		if e != nil {
			return Reference{}, ErrNotApplied
		}
		if e = n.define(ctx, string(updated)); e != nil {
			return Reference{}, e
		}
	case "vm.external_snapshot.remove":
		delete(p.records, p.name)
	}
	def, raw, e := n.readXML(ctx, id, "--inactive")
	if e != nil {
		return Reference{}, e
	}
	disks, e := vmDisks(raw)
	if e != nil || len(disks) != len(p.volumes)+len(p.skip) {
		return Reference{}, errTarget
	}
	before, e := vmDisks(p.xml)
	if e != nil {
		return Reference{}, e
	}
	for _, drive := range p.skip {
		if disks[drive].Source != before[drive].Source {
			return Reference{}, errTarget
		}
	}
	wantState := "shut off"
	if p.live {
		wantState = "running"
		if _, e = n.liveExternalSources(ctx, id, raw); e != nil {
			return Reference{}, e
		}
	}
	state, e := n.tool.run(ctx, virsh, "domstate", id)
	if e != nil || state != wantState {
		return Reference{}, errTarget
	}
	val := map[string]string{"uuid": id, "domain_state": state, "memory": strconv.FormatBool(p.memory), "overlay_retained": "yes", "registered": strconv.FormatBool(action != "vm.external_snapshot.remove")}
	for _, v := range p.volumes {
		wanted := v.active
		switch action {
		case "vm.external_snapshot.create":
			wanted = v.checkpoint
		case "vm.external_snapshot.revert":
			wanted = v.checkpoint[1:]
		}
		d := disks[v.drive]
		if d.Source.File != wanted[0].path || d.Driver.Type != wanted[0].kind {
			return Reference{}, errTarget
		}
		actual, e := n.externalChainMode(ctx, v, d.Source.File, d.Driver.Type, p.live)
		if e != nil || !slices.Equal(imagePaths(actual), imagePaths(wanted)) {
			return Reference{}, errTarget
		}
		overlay, e := n.externalChainMode(ctx, v, v.overlay, "qcow2", p.live)
		if e != nil || !slices.Equal(imagePaths(overlay), imagePaths(v.checkpoint)) {
			return Reference{}, errTarget
		}
		val[v.drive+".active_image"] = filepath.Base(wanted[0].path)
		val[v.drive+".parent_image"] = filepath.Base(v.checkpoint[1].path)
		val[v.drive+".active_depth"] = strconv.Itoa(len(actual) - 1)
		if len(p.volumes) == 1 {
			val["drive"] = v.drive
			val["active_image"] = val[v.drive+".active_image"]
			val["parent_image"] = val[v.drive+".parent_image"]
		}
	}
	_, _, current, e := n.externalDB(def.Name)
	if e != nil || !bytes.Equal(current, p.original) {
		return Reference{}, errTarget
	}
	if action != "vm.external_snapshot.revert" {
		if p.removeImages {
			// Recheck the complete set immediately before retiring the record. Writing
			// the registry first keeps an interrupted cleanup from leaving a live row
			// pointing to an already unlinked file.
			verify, e := n.prepareExternal(ctx, action, id, in)
			if e != nil || verify.generation != expected {
				return Reference{}, errTarget
			}
		}
		data, e := json.MarshalIndent(p.records, "", "  ")
		if e != nil {
			return Reference{}, e
		}
		if e = disk.Write(p.dbPath, data); e != nil {
			return Reference{}, e
		}
		if action == "vm.external_snapshot.create" {
			if _, e = n.tool.run(ctx, virsh, "snapshot-delete", id, p.name, "--metadata"); e != nil {
				return Reference{}, e
			}
		}
		if _, _, after, e := n.externalDB(def.Name); e != nil || !bytes.Equal(data, after) {
			return Reference{}, errTarget
		}
		if p.removeImages {
			for _, v := range p.volumes {
				actual, e := n.externalChain(ctx, v, v.overlay, "qcow2")
				if e != nil || !slices.Equal(actual, v.checkpoint) {
					return Reference{}, errTarget
				}
				if e = os.Remove(n.vmPath(v.overlay)); e != nil {
					return Reference{}, e
				}
				if _, e = os.Lstat(n.vmPath(v.overlay)); !errors.Is(e, os.ErrNotExist) {
					return Reference{}, errTarget
				}
				dir, e := os.Open(n.vmPath(v.dir))
				if e != nil {
					return Reference{}, e
				}
				e = dir.Sync()
				dir.Close()
				if e != nil {
					return Reference{}, e
				}
			}
			if p.memoryIdentity != "" {
				stamp, err := n.savedExternalMemory(ctx, id, p)
				if err != nil || stamp != p.memoryIdentity {
					return Reference{}, errTarget
				}
				mem, definition := p.memoryFiles()
				for _, path := range []string{mem, definition} {
					if e = os.Remove(n.vmPath(path)); e != nil {
						return Reference{}, e
					}
				}
			}
			val["overlay_retained"] = "no"
			val["deleted_images"] = strconv.Itoa(len(p.volumes))
		}
	}
	list, e := n.snapshotNames(ctx, id)
	if e != nil || len(list.Items) != 0 {
		return Reference{}, errTarget
	}
	return vmReceipt(p.name, val), nil
}

// Resolve every selected source/driver within its owning disk element, apply
// all pivots to one persistent definition, and preserve unrelated XML.
func restoreExternalXML(p externalPlan) ([]byte, error) {
	return pivotExternalXML(p, func(v externalVolume) externalImageLayer { return v.checkpoint[1] })
}

func pivotExternalXML(p externalPlan, target func(externalVolume) externalImageLayer) ([]byte, error) {
	const diskPath = "domain/devices/disk"
	nodes, e := powerXML([]byte(p.xml), diskPath, diskPath+"/source", diskPath+"/driver", diskPath+"/backingStore")
	if e != nil {
		return nil, e
	}
	var edits []powerXMLEdit
	for _, v := range p.volumes {
		matched := false
		for _, node := range nodes[diskPath] {
			var d vmDiskDescription
			if xml.Unmarshal([]byte(p.xml[node.start:node.end]), &d) != nil {
				return nil, errTarget
			}
			if d.Target.Dev != v.drive {
				continue
			}
			if matched {
				return nil, errTarget
			}
			matched = true
			next := target(v)
			fields := []struct{ tag, key, old, value string }{{"source", "file", v.active[0].path, next.path}, {"driver", "type", v.active[0].kind, next.kind}}
			for _, f := range fields {
				found := false
				for _, field := range nodes[diskPath+"/"+f.tag] {
					if field.start < node.start || field.end > node.end {
						continue
					}
					if found {
						return nil, errTarget
					}
					found = true
					edit, e := vmAttributeEdit(p.xml, field, f.tag, f.key, f.old, f.value)
					if e != nil {
						return nil, e
					}
					edits = append(edits, edit)
				}
				if !found {
					return nil, errTarget
				}
			}
			for _, b := range nodes[diskPath+"/backingStore"] {
				if b.start > node.start && b.end <= node.end {
					edits = append(edits, powerXMLEdit{b.start, b.end, ""})
				}
			}
		}
		if !matched {
			return nil, errTarget
		}
	}
	return powerXMLChanges([]byte(p.xml), edits)
}
