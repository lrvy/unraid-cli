package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// 7.4.1's offline BTRFS case writes snapshots.db but creates no subvolume.
// Keep its offline XML/backing fields; the extra binding identifies a real,
// immutable checkpoint. A database row on its own cannot authorize a restore.
type btrfsVMSubvol struct {
	UUID       string `json:"uuid"`
	Parent     string `json:"parent_uuid"`
	ID         uint64 `json:"id"`
	Created    uint64 `json:"creation_generation"`
	Generation uint64 `json:"generation"`
	ReadOnly   bool   `json:"read_only"`
}
type btrfsVMRecord struct {
	externalRecord
	XML           string        `json:"xml"`
	Desc          string        `json:"desc"`
	FSID          string        `json:"btrfs_fsid"`
	Snapshot      btrfsVMSubvol `json:"btrfs_snapshot"`
	DeletePending bool          `json:"btrfs_delete_pending,omitempty"`
}
type btrfsVMPlan struct {
	restore          *btrfsVMRestore
	missing, pending bool
	fsSnapshotDisks
	name, store, snapPath, mount, mountID, fsid, dbPath, generation string
	active, snap                                                    btrfsVMSubvol
	records                                                         map[string]json.RawMessage
	original                                                        []byte
}

var btrfsVMUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func nativeBtrfsUUID(s string) bool {
	return btrfsVMUUID.MatchString(s) && s != "00000000-0000-0000-0000-000000000000"
}

func (n NativeVMs) btrfsVMSubvolume(ctx context.Context, path string) (btrfsVMSubvol, error) {
	var s btrfsVMSubvol
	raw, err := n.tool.run(ctx, btrfsProgram, "subvolume", "show", n.vmPath(path))
	if err != nil {
		return s, err
	}
	// Paths in the following "Snapshot(s)" listing are arbitrary filenames.
	// Only parse the fixed header preceding that listing.
	header, _, _ := strings.Cut(raw, "\n\tSnapshot(s):")
	rootPath, _, ok := strings.Cut(header, "\n")
	_, relative, split := strings.Cut(strings.TrimPrefix(path, "/mnt/"), "/")
	if !ok || !split || rootPath != relative {
		return s, errTarget
	}
	fields := map[string]string{}
	for line := range strings.SplitSeq(header, "\n") {
		if !strings.HasPrefix(line, "\t") {
			continue
		}
		key, val, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		if _, exists := fields[key]; exists {
			return s, errTarget
		}
		fields[key] = strings.TrimSpace(val)
	}
	s.UUID, s.Parent = fields["UUID"], fields["Parent UUID"]
	s.ID, err = strconv.ParseUint(fields["Subvolume ID"], 10, 64)
	if err != nil || s.ID < 256 || !nativeBtrfsUUID(s.UUID) || (s.Parent != "-" && !nativeBtrfsUUID(s.Parent)) ||
		fields["Received UUID"] != "-" || fields["Name"] != filepath.Base(path) {
		return s, errTarget
	}
	s.Created, err = strconv.ParseUint(fields["Gen at creation"], 10, 64)
	if err != nil || s.Created == 0 {
		return s, errTarget
	}
	s.Generation, err = strconv.ParseUint(fields["Generation"], 10, 64)
	if err != nil || s.Generation < s.Created {
		return s, errTarget
	}
	switch fields["Flags"] {
	case "readonly":
		s.ReadOnly = true
	case "-":
	default:
		return s, errTarget
	}
	return s, nil
}

func (n NativeVMs) btrfsVMMount(ctx context.Context, p *btrfsVMPlan) error {
	raw, err := n.tool.run(ctx, "/bin/findmnt", "--list", "--json", "--output", "ID,TARGET,FSTYPE,FSROOT,UUID")
	if err != nil {
		return err
	}
	type mount struct {
		ID                           json.RawMessage
		Target, FSType, FSRoot, UUID string
	}
	var table struct{ Filesystems []mount }
	if json.Unmarshal([]byte(raw), &table) != nil {
		return errTarget
	}
	// Require one physical pool mount. Other mounts of this same filesystem can
	// expose aliases to the live disks or checkpoint which libvirt names differently.
	p.mount = "/mnt/" + strings.Split(strings.TrimPrefix(p.dir, "/mnt/"), "/")[0]
	var roots []mount
	for _, m := range table.Filesystems {
		if !filepath.IsAbs(m.Target) || filepath.Clean(m.Target) != m.Target {
			return errTarget
		}
		if m.Target == p.mount {
			roots = append(roots, m)
			continue
		}
		if strings.HasPrefix(m.Target, p.mount+"/") && (m.Target == p.dir || strings.HasPrefix(p.dir, m.Target+"/") || strings.HasPrefix(m.Target, p.dir+"/") || m.Target == p.store || strings.HasPrefix(m.Target, p.store+"/")) {
			return errTarget
		}
	}
	if len(roots) != 1 {
		return errTarget
	}
	m := roots[0]
	num, err := strconv.ParseUint(strings.Trim(string(m.ID), "\""), 10, 64)
	if err != nil || num == 0 || m.FSType != "btrfs" || m.FSRoot != "/" || !nativeBtrfsUUID(m.UUID) {
		return errTarget
	}
	for _, other := range table.Filesystems {
		if other.Target != p.mount && other.FSType == "btrfs" && (other.UUID == m.UUID || !nativeBtrfsUUID(other.UUID)) {
			return errTarget
		}
	}
	p.mountID, p.fsid = strconv.FormatUint(num, 10), m.UUID
	return nil
}
func (n NativeVMs) btrfsVMDefault(ctx context.Context, p btrfsVMPlan) (uint64, error) {
	raw, err := n.tool.run(ctx, btrfsProgram, "subvolume", "get-default", n.vmPath(p.mount))
	f := strings.Fields(raw)
	if err != nil || len(f) < 2 || f[0] != "ID" {
		return 0, errTarget
	}
	id, err := strconv.ParseUint(f[1], 10, 64)
	if err != nil || (id != 5 && id < 256) {
		return 0, errTarget
	}
	return id, nil
}

func (n NativeVMs) btrfsStore(path string, present bool) error {
	path = n.vmPath(path)
	st, err := os.Lstat(path)
	if !present && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if !present || err != nil || !st.IsDir() || st.Mode().Perm() != 0700 || int(st.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return errTarget
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path {
		return errTarget
	}
	return nil
}

func (n NativeVMs) btrfsSnapshotPlan(ctx context.Context, action, id string, in map[string]any, staging ...bool) (btrfsVMPlan, error) {
	var p btrfsVMPlan
	p.name, _ = in["name"].(string)
	_, branch := in["branch"]
	if !externalName.MatchString(p.name) || in["method"] != "BTRFS" || in["memory"] == true || branch {
		return p, errTarget
	}
	if newer, _ := in["newer"].([]any); len(newer) > 0 {
		return p, errTarget
	} // independent checkpoints
	var err error
	p.fsSnapshotDisks, err = n.offlineFSDisks(ctx, id, in)
	if err != nil {
		return p, err
	}
	p.store = filepath.Join(filepath.Dir(p.dir), ".unraid-cli-btrfs-"+id+"-"+p.name)
	p.snapPath = filepath.Join(p.store, "snapshot")
	p.dbPath, p.records, p.original, err = n.externalDB(p.vmName)
	if err != nil {
		return p, err
	}
	if err = n.btrfsVMMount(ctx, &p); err != nil {
		return p, err
	}
	defaultID, err := n.btrfsVMDefault(ctx, p)
	if err != nil {
		return p, err
	}
	p.active, err = n.btrfsVMSubvolume(ctx, p.dir)
	if err != nil || p.active.ReadOnly || p.active.ID == defaultID {
		return p, errTarget
	}
	// A detached QEMU backing chain can still name an active disk after its
	// original VM definition has changed. Mixing such a registry with a
	// subvolume rollback would change that other checkpoint too.
	for name, raw := range p.records {
		if name == p.name {
			continue
		}
		var other btrfsVMRecord
		if !externalName.MatchString(name) || json.Unmarshal(raw, &other) != nil || !p.matchesBtrfsRecord(other, id, name) || other.DeletePending {
			return p, errTarget
		}
		store := filepath.Join(filepath.Dir(p.dir), ".unraid-cli-btrfs-"+id+"-"+name)
		if err = n.btrfsStore(store, true); err != nil {
			return p, err
		}
		entries, err := os.ReadDir(n.vmPath(store))
		if err != nil || len(entries) != 1 || entries[0].Name() != "snapshot" || !entries[0].IsDir() {
			return p, errTarget
		}
		root, err := n.btrfsVMSubvolume(ctx, filepath.Join(store, "snapshot"))
		if err != nil || !root.ReadOnly || root != other.Snapshot {
			return p, errTarget
		}
	}
	row, exists := p.records[p.name]
	create := action == "vm.external_snapshot.create"
	if exists == create || n.btrfsStore(p.store, exists) != nil {
		return p, errTarget
	}
	if !create {
		items, err := os.ReadDir(n.vmPath(p.store))
		if err != nil {
			return p, err
		}
		hasStage := false
		for _, item := range items {
			switch item.Name() {
			case "snapshot":
				if !item.IsDir() {
					return p, errTarget
				}
			case "restore":
				hasStage = true
				if action != "vm.external_snapshot.revert" || !item.IsDir() {
					return p, errTarget
				}
			case "restore.json":
				if action != "vm.external_snapshot.revert" || !item.Type().IsRegular() {
					return p, errTarget
				}
				buf, err := regular(n.vmPath(filepath.Join(p.store, "restore.json")))
				if err != nil || len(buf) > 4096 || json.Unmarshal(buf, &p.restore) != nil || p.restore == nil {
					return p, errTarget
				}
			default:
				return p, errTarget
			}
		}
		if hasStage && p.restore == nil && !(len(staging) == 1 && staging[0]) {
			return p, errTarget
		}
		if action != "vm.external_snapshot.revert" && action != "vm.external_snapshot.remove" {
			return p, errTarget
		}
		var r btrfsVMRecord
		if json.Unmarshal(row, &r) != nil || !p.matchesBtrfsRecord(r, id, p.name) {
			return p, errTarget
		}
		p.pending = r.DeletePending
		if p.pending && (action != "vm.external_snapshot.remove" || in["delete_images"] != true) {
			return p, errTarget
		}
		if !r.Snapshot.ReadOnly || !nativeBtrfsUUID(r.Snapshot.UUID) || !nativeBtrfsUUID(r.Snapshot.Parent) ||
			r.Snapshot.Created == 0 || r.Snapshot.Generation < r.Snapshot.Created || r.Snapshot.ID < 256 || r.Snapshot.ID == defaultID || r.Snapshot.ID == p.active.ID {
			return p, errTarget
		}
		_, err = os.Lstat(n.vmPath(p.snapPath))
		if errors.Is(err, os.ErrNotExist) && p.pending {
			// Resume a committed delete after interruption between the ioctl and
			// registry retirement. Confirm the old root was not renamed elsewhere.
			if err = n.btrfsVMMissing(ctx, p, r.Snapshot); err != nil {
				return p, err
			}
			p.snap, p.missing = r.Snapshot, true
		} else {
			p.snap, err = n.btrfsVMSubvolume(ctx, p.snapPath)
			if err != nil || p.snap != r.Snapshot {
				return p, errTarget
			}
			if _, err = n.fsSnapshotTree(n.vmPath(p.snapPath), p.drives, false); err != nil {
				return p, err
			}
		}
		if p.restore != nil {
			if err = n.verifyBtrfsRestore(ctx, p, hasStage); err != nil {
				return p, err
			}
		}
	}
	stamp, err := json.Marshal([]any{p.active, p.snap, p.restore})
	if err != nil {
		return p, err
	}
	p.generation = hash(strings.Join([]string{p.fsSnapshotDisks.generation, action, p.name, string(stamp), strconv.FormatBool(p.missing), p.mount, p.mountID, p.fsid, strconv.FormatUint(defaultID, 10), string(p.original)}, "\x00"))
	return p, nil
}

func (p btrfsVMPlan) matchesBtrfsRecord(r btrfsVMRecord, id, name string) bool {
	if r.UUID != id || r.Name != name || r.Method != "BTRFS" || r.State != "shutoff" || r.Primary != p.dir ||
		r.FSID != p.fsid || r.Memory["@attributes"]["snapshot"] != "no" || len(r.Disks) != 0 || len(r.Backing) != len(p.drives)*2 {
		return false
	}
	var saved managedVMXML
	drives, err := vmDisks(r.XML)
	if err != nil || xml.Unmarshal([]byte(r.XML), &saved) != nil || saved.UUID != id || saved.Name != p.vmName {
		return false
	}
	remaining := len(drives)
	for _, disk := range drives {
		if disk.Device == "cdrom" && disk.Type == "file" && disk.Source.File == "" && disk.Source.Dev == "" {
			remaining--
		}
	}
	if remaining != len(p.drives) {
		return false
	}
	for _, d := range p.drives {
		old := drives[d.drive]
		if old.Type != "file" || old.Device != "disk" || old.Source.File != d.source || old.Driver.Type != d.kind ||
			!slices.Equal(r.Backing[d.drive], []string{d.source}) || !slices.Equal(r.Backing["r"+d.drive], []string{d.source}) {
			return false
		}
	}
	return true
}

func (n NativeVMs) btrfsSnapshotVersion(ctx context.Context, action, id string, in map[string]any) (string, error) {
	p, err := n.btrfsSnapshotPlan(ctx, action, id, in)
	return p.generation, err
}
func (n NativeVMs) btrfsVMWriteDB(p btrfsVMPlan) error {
	_, _, now, err := n.externalDB(p.vmName)
	if err != nil || !bytes.Equal(now, p.original) {
		return errTarget
	}
	data, err := json.MarshalIndent(p.records, "", "  ")
	if err != nil {
		return err
	}
	if err = disk.Write(p.dbPath, data); err != nil {
		return err
	}
	_, _, after, err := n.externalDB(p.vmName)
	if err != nil || !bytes.Equal(after, data) {
		return errTarget
	}
	return nil
}
func (p btrfsVMPlan) record(id string, s btrfsVMSubvol) ([]byte, error) {
	r := btrfsVMRecord{externalRecord: externalRecord{UUID: id, Name: p.name, Method: "BTRFS", State: "shutoff", Parent: "None", Created: strconv.FormatInt(time.Now().Unix(), 10), Primary: p.dir, Disks: []externalDisk{}, Backing: map[string][]string{}, Memory: map[string]map[string]string{"@attributes": {"snapshot": "no"}}}, XML: p.xml, FSID: p.fsid, Snapshot: s}
	for _, d := range p.drives {
		r.Backing[d.drive] = []string{d.source}
		r.Backing["r"+d.drive] = []string{d.source}
	}
	return json.Marshal(r)
}
func (n NativeVMs) btrfsCompareTrees(a, b map[string]fsSnapshotFile) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok || v.size != w.size || v.mtime != w.mtime {
			return false
		}
	}
	return true
}
func (n NativeVMs) changeBtrfsSnapshot(ctx context.Context, action, id string, in map[string]any, expected string) (Reference, error) {
	lock, err := n.snapshotLock(id)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	defer lock.Close()
	p, err := n.btrfsSnapshotPlan(ctx, action, id, in)
	if err != nil || p.generation != expected {
		return Reference{}, ErrNotApplied
	}
	val := map[string]string{"method": "BTRFS", "snapshot": p.name, "uuid": id, "state": "shut off", "drive_count": strconv.Itoa(len(p.drives)), "filesystem_uuid": p.fsid}
	switch action {
	case "vm.external_snapshot.create":
		if err = os.Mkdir(n.vmPath(p.store), 0700); err != nil {
			return Reference{}, ErrNotApplied
		}
		// Remove only an empty reservation on failure. A checkpoint whose native
		// creation succeeded remains recoverable if its registry write failed.
		defer os.Remove(n.vmPath(p.store))
		s, err := n.btrfsCloneVM(ctx, p, p.dir, p.snapPath, p.active, true, p.files)
		if err != nil {
			return Reference{}, err
		}
		after, err := n.offlineFSDisks(ctx, id, in)
		if err != nil || after.generation != p.fsSnapshotDisks.generation {
			return Reference{}, errTarget
		}
		p.records[p.name], err = p.record(id, s)
		if err != nil {
			return Reference{}, err
		}
		if err = n.btrfsVMWriteDB(p); err != nil {
			return Reference{}, err
		}
		p.snap = s
	case "vm.external_snapshot.revert":
		active, err := n.btrfsRestoreVM(ctx, id, in, p)
		if err != nil {
			return Reference{}, err
		}
		val["active_subvolume_uuid"] = active.UUID
	case "vm.external_snapshot.remove":
		if in["delete_images"] == true {
			if !p.pending {
				var row map[string]json.RawMessage
				if json.Unmarshal(p.records[p.name], &row) != nil {
					return Reference{}, errTarget
				}
				row["btrfs_delete_pending"] = json.RawMessage("true")
				p.records[p.name], err = json.Marshal(row)
				if err != nil {
					return Reference{}, err
				}
				if err = n.btrfsVMWriteDB(p); err != nil {
					return Reference{}, err
				}
				// Reload and verify the exact new record before deleting the root.
				check, err := n.btrfsSnapshotPlan(ctx, action, id, in)
				if err != nil || !check.pending || check.missing || check.snap != p.snap || check.active != p.active ||
					check.fsid != p.fsid || check.mountID != p.mountID || check.fsSnapshotDisks.generation != p.fsSnapshotDisks.generation {
					return Reference{}, errTarget
				}
				p = check
			}
			if !p.missing {
				if err = n.btrfsDeleteVM(ctx, id, in, p, p.snapPath, p.snap, p.scope); err != nil {
					return Reference{}, err
				}
			}
			val["snapshot_retained"] = "no"
		} else {
			val["snapshot_retained"] = "yes"
		}
		delete(p.records, p.name)
		if err = n.btrfsVMWriteDB(p); err != nil {
			return Reference{}, err
		}
		if in["delete_images"] == true {
			if err = os.Remove(n.vmPath(p.store)); err != nil {
				return Reference{}, err
			}
		}
	default:
		return Reference{}, ErrNotApplied
	}
	val["snapshot_uuid"], val["snapshot_id"] = p.snap.UUID, fmt.Sprint(p.snap.ID)
	return vmReceipt(p.name, val), nil
}
