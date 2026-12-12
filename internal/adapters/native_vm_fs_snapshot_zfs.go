package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

const vmZFS = "/usr/sbin/zfs"

type vmZFSMount struct{ dataset, mountID, guid string }
type vmZFSPoint struct{ guid, txg, created, userrefs, clones, deferred string }
type vmZFSInventory struct {
	vmZFSMount
	names  []string // in increasing creation transaction order, never wall-clock order
	points map[string]vmZFSPoint
}
type vmZFSRecord struct {
	externalRecord
	XML          string `json:"xml"`
	DatasetGUID  string `json:"dataset_guid,omitempty"`
	SnapshotGUID string `json:"snapshot_guid,omitempty"`
	TXG          string `json:"createtxg,omitempty"`
}
type vmZFSPlan struct {
	fsSnapshotDisks
	vmZFSInventory
	name, dbPath, version string
	records               map[string]json.RawMessage
	original              []byte
	revert                *vmZFSRevert
	journalExists         bool
}

func vmZFSNumber(s string, positive bool) bool {
	n, e := strconv.ParseUint(s, 10, 64)
	return e == nil && (!positive || n != 0) && strconv.FormatUint(n, 10) == s
}
func vmZFSDataset(s string) bool {
	parts := strings.Split(s, "/")
	if len(parts) < 2 {
		return false
	} // a VM never owns the entire pool
	for _, part := range parts {
		if !poolNamePattern.MatchString(part) {
			return false
		}
	}
	return true
}

// A bind mount of one disk would make even a flat directory appear exclusive.
// Inspect the whole namespace. Only OpenZFS's own snapshot automounts may sit
// below the selected mount, and only at the native path for their source.
func (n NativeVMs) vmZFSMountpoint(dir string) (vmZFSMount, error) {
	var m vmZFSMount
	raw, e := os.ReadFile(n.vmPath("/proc/self/mountinfo"))
	if e != nil {
		return m, e
	}
	type mount struct{ id, device, root, path, fs, source string }
	var rows []mount
	ids := map[string]bool{}
	decode := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var device string
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		left, right, ok := strings.Cut(line, " - ")
		l, r := strings.Fields(left), strings.Fields(right)
		if !ok || len(l) < 6 || len(r) < 3 || !vmZFSNumber(l[0], true) || ids[l[0]] {
			return m, errTarget
		}
		ids[l[0]] = true
		v := mount{l[0], l[2], decode.Replace(l[3]), decode.Replace(l[4]), r[0], decode.Replace(r[1])}
		rows = append(rows, v)
		if v.path != dir {
			continue
		}
		if m.dataset != "" || v.root != "/" || v.fs != "zfs" || !vmZFSDataset(v.source) || !vmZFSNumber(v.id, true) || !slices.Contains(strings.Split(l[5], ","), "rw") {
			return m, errTarget
		}
		m.dataset, m.mountID, device = v.source, v.id, v.device
	}
	if m.dataset == "" {
		return m, errTarget
	}
	for _, v := range rows {
		if v.id == m.mountID {
			continue
		}
		if v.device == device || v.source == m.dataset {
			return m, errTarget
		}
		if strings.HasPrefix(v.source, m.dataset+"@") || strings.HasPrefix(v.path, dir+"/") {
			name, ok := strings.CutPrefix(v.source, m.dataset+"@")
			if !ok || !externalName.MatchString(name) || v.fs != "zfs" || v.root != "/" || v.path != filepath.Join(dir, ".zfs", "snapshot", name) {
				return m, errTarget
			}
		}
	}
	return m, nil
}

func (n NativeVMs) vmZFSInventory(ctx context.Context, dir string) (vmZFSInventory, error) {
	var inv vmZFSInventory
	m, e := n.vmZFSMountpoint(dir)
	if e != nil {
		return inv, e
	}
	raw, e := n.tool.run(ctx, vmZFS, "list", "-Hp", "-r", "-t", "filesystem,volume", "-o", "name,type,guid,mountpoint,mounted", m.dataset)
	if e != nil {
		return inv, e
	}
	fields := strings.Split(raw, "\t")
	if len(fields) != 5 || fields[0] != m.dataset || fields[1] != "filesystem" || !vmZFSNumber(fields[2], true) || fields[3] != dir || fields[4] != "yes" {
		return inv, errTarget
	}
	m.guid = fields[2]
	inv.vmZFSMount = m
	raw, e = n.tool.run(ctx, vmZFS, "list", "-Hp", "-d", "1", "-t", "snapshot", "-s", "createtxg", "-o", "name,guid,createtxg,creation,userrefs,clones,defer_destroy", m.dataset)
	if e != nil {
		return inv, e
	}
	inv.points = map[string]vmZFSPoint{}
	guids := map[string]bool{m.guid: true}
	var previous uint64
	if raw == "" {
		return inv, nil
	}
	for line := range strings.SplitSeq(raw, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 7 {
			return inv, errTarget
		}
		name, ok := strings.CutPrefix(f[0], m.dataset+"@")
		if !ok || !externalName.MatchString(name) || inv.points[name].guid != "" || guids[f[1]] || !vmZFSNumber(f[1], true) || !vmZFSNumber(f[2], true) || !vmZFSNumber(f[3], true) || !vmZFSNumber(f[4], false) || f[5] == "" || (f[6] != "on" && f[6] != "off") {
			return inv, errTarget
		}
		txg, _ := strconv.ParseUint(f[2], 10, 64)
		if txg <= previous {
			return inv, errTarget
		}
		previous = txg
		guids[f[1]] = true
		inv.names = append(inv.names, name)
		inv.points[name] = vmZFSPoint{f[1], f[2], f[3], f[4], f[5], f[6]}
	}
	return inv, nil
}

func (n NativeVMs) vmZFSView(ctx context.Context, p vmZFSPlan) (map[string]fsSnapshotFile, error) {
	dir := filepath.Join(p.dir, ".zfs", "snapshot", p.name)
	tree, err := n.fsSnapshotTree(n.vmPath(dir), p.drives, false)
	if err != nil {
		return nil, err
	}
	// A legacy checkpoint may predate the VM's current standalone QCOW2.
	// Reject external data and backing files before rolling the image back.
	for _, d := range p.drives {
		if d.kind == "qcow2" {
			info, _, err := n.observeImage(ctx, filepath.Join(dir, filepath.Base(d.file)), d.kind, true)
			if err != nil || info.Backing != "" {
				return nil, errTarget
			}
		}
	}
	return tree, nil
}

func (p vmZFSPlan) validRecord(id string, r vmZFSRecord) bool {
	point := p.points[r.Name]
	if point.guid == "" || r.Created != point.created || r.UUID != "" && r.UUID != id || strings.TrimSpace(r.XML) != strings.TrimSpace(p.xml) {
		return false
	}
	if r.Method != "ZFS" || r.State != "shutoff" || r.Memory["@attributes"]["snapshot"] != "no" || len(r.Backing) != 2*len(p.drives) || len(r.Disks) != 0 {
		return false
	}
	validPrimary := r.Primary == "" || r.Primary == p.dir
	for _, d := range p.drives {
		validPrimary = validPrimary || r.Primary == filepath.Dir(d.source)
		for _, key := range []string{d.drive, "r" + d.drive} {
			if !slices.Equal(r.Backing[key], []string{d.source}) {
				return false
			}
		}
	}
	if !validPrimary {
		return false
	}
	// A stock VM Manager offline row predates the GUID fields. Require its
	// exact saved definition, backing paths and native creation second above.
	if r.DatasetGUID == "" && r.SnapshotGUID == "" && r.TXG == "" {
		return r.UUID == ""
	}
	return r.DatasetGUID == p.guid && r.SnapshotGUID == point.guid && r.TXG == point.txg
}

func (n NativeVMs) prepareZFSSnapshot(ctx context.Context, action, id string, in map[string]any) (vmZFSPlan, error) {
	p := vmZFSPlan{}
	p.name, _ = in["name"].(string)
	if in["method"] != "ZFS" || !externalName.MatchString(p.name) || in["memory"] == true {
		return p, errTarget
	}
	if _, ok := in["branch"]; ok {
		return p, errTarget
	}
	var e error
	p.fsSnapshotDisks, e = n.offlineFSDisks(ctx, id, in)
	if e != nil {
		return p, e
	}
	p.vmZFSInventory, e = n.vmZFSInventory(ctx, p.dir)
	if e != nil {
		return p, e
	}
	p.dbPath, p.records, p.original, e = n.externalDB(p.vmName)
	if e != nil {
		return p, e
	}
	j, err := p.readRevert()
	if err != nil {
		return p, err
	}
	newer, _ := in["newer"].([]any)
	if j != nil || len(newer) > 0 {
		if action != "vm.external_snapshot.revert" {
			return p, errTarget
		}
		return n.prepareZFSAncestor(ctx, id, p, newer, j)
	}
	point, exists := p.points[p.name]
	_, registered := p.records[p.name]
	create := action == "vm.external_snapshot.create"
	if exists != registered || create == exists {
		return p, errTarget
	}
	// Do not touch a mixed, ambiguous, or stale registry. Metadata-only
	// retirements may legitimately leave unregistered native snapshots.
	for name, raw := range p.records {
		var r vmZFSRecord
		if !externalName.MatchString(name) || json.Unmarshal(raw, &r) != nil || r.Name != name || !p.validRecord(id, r) {
			return p, errTarget
		}
	}
	gen := []string{action, p.name, p.generation, p.dataset, p.mountID, p.guid, hash(string(p.original))}
	for _, name := range p.names {
		point := p.points[name]
		gen = append(gen, name, point.guid, point.txg, point.created, point.userrefs, point.clones, point.deferred)
	}
	if exists {
		destroy := action == "vm.external_snapshot.revert" || in["delete_images"] == true
		if destroy && (point.userrefs != "0" || point.clones != "-" || point.deferred != "off") {
			return p, errTarget
		}
		if action == "vm.external_snapshot.revert" && p.names[len(p.names)-1] != p.name {
			return p, errTarget
		}
		tree, e := n.vmZFSView(ctx, p)
		if e != nil {
			return p, e
		}
		for _, d := range p.drives {
			gen = append(gen, tree[d.drive].stamp)
		}
	}
	p.version = hash(strings.Join(gen, "\x00"))
	return p, nil
}

func (n NativeVMs) observeZFSChange(ctx context.Context, p vmZFSPlan, present bool) (vmZFSInventory, error) {
	after, e := n.vmZFSInventory(ctx, p.dir)
	if e != nil || after.vmZFSMount != p.vmZFSMount {
		return after, errTarget
	}
	others := maps.Clone(after.points)
	_, found := others[p.name]
	delete(others, p.name)
	before := maps.Clone(p.points)
	delete(before, p.name)
	if found != present || !maps.Equal(others, before) {
		return after, errTarget
	}
	if found {
		old, existed := p.points[p.name]
		if existed && old != after.points[p.name] || !existed && after.names[len(after.names)-1] != p.name {
			return after, errTarget
		}
	}
	return after, nil
}

func (n NativeVMs) verifyZFSData(ctx context.Context, p vmZFSPlan, current fsSnapshotDisks) error {
	view, e := n.vmZFSView(ctx, p)
	if e != nil {
		return e
	}
	for _, d := range p.drives {
		live, snap := current.files[d.drive], view[d.drive]
		if live.size != snap.size || live.mtime != snap.mtime || live.mode != snap.mode || live.uid != snap.uid || live.gid != snap.gid {
			return errTarget
		}
	}
	// OpenZFS accounts for blocks written since the selected snapshot, even
	// when a rewrite preserves every disk's apparent length and timestamps.
	written, e := n.tool.run(ctx, vmZFS, "get", "-Hp", "-o", "value", "written@"+p.name, p.dataset)
	if e != nil || !vmZFSNumber(written, false) {
		return errTarget
	}
	if written == "0" {
		return nil
	}
	// The native byte counter includes filesystem metadata such as an atime
	// update. Compare the authorized image bytes when it cannot prove equality.
	for _, d := range p.drives {
		saved := filepath.Join(p.dir, ".zfs", "snapshot", p.name, filepath.Base(d.file))
		if e := n.compareZFSImages(ctx, d.file, saved); e != nil {
			return e
		}
	}
	return nil
}

func (n NativeVMs) compareZFSImages(ctx context.Context, live, saved string) error {
	a, err := os.OpenFile(n.vmPath(live), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer a.Close()
	b, err := os.OpenFile(n.vmPath(saved), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer b.Close()
	for _, f := range []*os.File{a, b} {
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1 {
			return errTarget
		}
	}
	left, right := make([]byte, 256<<10), make([]byte, 256<<10)
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		nl, el := io.ReadFull(a, left)
		nr, er := io.ReadFull(b, right)
		if el != er || nl != nr || !bytes.Equal(left[:nl], right[:nr]) {
			return errTarget
		}
		switch el {
		case nil:
		case io.EOF, io.ErrUnexpectedEOF:
			return nil
		default:
			return el
		}
	}
}

func (n NativeVMs) changeZFSSnapshot(ctx context.Context, action, id string, in map[string]any, expected string) (Reference, error) {
	lock, e := n.snapshotLock(id)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	defer lock.Close()
	p, e := n.prepareZFSSnapshot(ctx, action, id, in)
	if e != nil || p.version != expected {
		return Reference{}, ErrNotApplied
	}
	if p.revert != nil {
		return n.revertZFSAncestor(ctx, id, in, p)
	}
	full := p.dataset + "@" + p.name
	create := action == "vm.external_snapshot.create"
	revert := action == "vm.external_snapshot.revert"
	present := create || !revert && in["delete_images"] != true
	verifiedGeneration := p.generation
	if create || revert {
		verb := "snapshot"
		if revert {
			verb = "rollback"
		}
		if _, e = n.tool.run(ctx, vmZFS, verb, full); e != nil {
			return Reference{}, e
		}
		after, e := n.observeZFSChange(ctx, p, true)
		if e != nil {
			return Reference{}, e
		}
		// Pin the observed GUID before reading the new snapshot view.
		if create {
			p.points[p.name] = after.points[p.name]
		}
		current, e := n.offlineFSDisks(ctx, id, in)
		if e != nil || current.scope != p.scope || create && current.generation != verifiedGeneration {
			return Reference{}, errTarget
		}
		verifiedGeneration = current.generation
		if e = n.verifyZFSData(ctx, p, current); e != nil {
			return Reference{}, e
		}
		if create {
			point := after.points[p.name]
			row := vmZFSRecord{
				externalRecord: externalRecord{
					UUID: id, Name: p.name, State: "shutoff", Method: "ZFS",
					Primary: p.dir, Created: point.created, Backing: map[string][]string{},
					Memory: map[string]map[string]string{"@attributes": {"snapshot": "no"}},
				},
				XML: p.xml, DatasetGUID: p.guid, SnapshotGUID: point.guid, TXG: point.txg,
			}
			for _, d := range p.drives {
				row.Backing[d.drive] = []string{d.source}
				row.Backing["r"+d.drive] = []string{d.source}
			}
			raw, e := json.Marshal(row)
			if e != nil {
				return Reference{}, e
			}
			p.records[p.name] = raw
		}
	}
	if !present {
		// A rollback and its native destroy are separate operations. Check the
		// VM, registry and mount again before consuming its recovery point.
		current, err := n.offlineFSDisks(ctx, id, in)
		if err != nil || current.generation != verifiedGeneration {
			return Reference{}, errTarget
		}
		_, _, db, err := n.externalDB(p.vmName)
		if err != nil || !bytes.Equal(db, p.original) {
			return Reference{}, errTarget
		}
		if _, e = n.observeZFSChange(ctx, p, true); e != nil {
			return Reference{}, e
		}
		if _, e = n.tool.run(ctx, vmZFS, "destroy", full); e != nil {
			return Reference{}, e
		}
	}
	after, e := n.observeZFSChange(ctx, p, present)
	if e != nil {
		return Reference{}, e
	}
	current, e := n.offlineFSDisks(ctx, id, in)
	if e != nil || current.generation != verifiedGeneration {
		return Reference{}, errTarget
	}
	if !create {
		delete(p.records, p.name)
	}
	if e = n.storeZFSRows(p); e != nil {
		return Reference{}, e
	}
	point := p.points[p.name]
	if create {
		point = after.points[p.name]
	}
	return vmReceipt(p.name, map[string]string{"uuid": id, "method": "ZFS", "registered": strconv.FormatBool(create), "snapshot_present": strconv.FormatBool(present), "dataset_guid": p.guid, "snapshot_guid": point.guid, "createtxg": point.txg, "drives": strconv.Itoa(len(p.drives))}), nil
}
