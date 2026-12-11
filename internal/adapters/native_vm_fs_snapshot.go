package adapters

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

// source is the path saved by libvirt. file is the proven physical file.
type fsSnapshotDrive struct{ drive, source, file, kind string }
type fsSnapshotFile struct {
	size, mtime int64
	mode        os.FileMode
	uid, gid    uint32
	stamp       string
}
type fsSnapshotDisks struct {
	vmName, xml, dir, generation, scope string
	drives                              []fsSnapshotDrive
	files                               map[string]fsSnapshotFile
}

// A filesystem snapshot covers the entire directory, including files that
// libvirt never names. Only an exact, flat set of single-link disks is eligible.
func (n NativeVMs) fsSnapshotTree(localDir string, drives []fsSnapshotDrive, allowZFS bool) (map[string]fsSnapshotFile, error) {
	real, err := filepath.EvalSymlinks(localDir)
	if err != nil || real != localDir {
		return nil, errTarget
	}
	entries, err := os.ReadDir(localDir)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(drives))
	for _, d := range drives {
		base := filepath.Base(d.file)
		if names[base] != "" {
			return nil, errTarget
		}
		names[base] = d.drive
	}
	out := make(map[string]fsSnapshotFile, len(drives))
	for _, ent := range entries {
		if allowZFS && ent.Name() == ".zfs" && ent.IsDir() {
			continue
		}
		drive := names[ent.Name()]
		st, err := ent.Info()
		if drive == "" || err != nil || !st.Mode().IsRegular() {
			return nil, errTarget
		}
		sys := st.Sys().(*syscall.Stat_t)
		if sys.Nlink != 1 {
			return nil, errTarget
		}
		out[drive] = fsSnapshotFile{size: st.Size(), mtime: st.ModTime().UnixNano(), mode: st.Mode(), uid: sys.Uid, gid: sys.Gid, stamp: fmt.Sprintf("%d:%d:%d:%d:%d:%s", sys.Dev, sys.Ino, st.Size(), st.ModTime().UnixNano(), st.Mode(), shareFileCTime(sys))}
	}
	if len(out) != len(drives) {
		return nil, errTarget
	}
	return out, nil
}

func (n NativeVMs) offlineFSDisks(ctx context.Context, id string, in map[string]any) (fsSnapshotDisks, error) {
	var p fsSnapshotDisks
	def, raw, err := n.readXML(ctx, id, "--inactive")
	if err != nil {
		return p, err
	}
	p.vmName, p.xml = def.Name, raw
	nodes, err := powerXML([]byte(raw), "domain/devices/tpm", "domain/os/nvram", "domain/os", "domain/devices/filesystem", "domain/devices/hostdev", "domain/commandline")
	if err != nil || len(nodes["domain/os/nvram"])+len(nodes["domain/devices/tpm"])+len(nodes["domain/devices/filesystem"])+len(nodes["domain/devices/hostdev"])+len(nodes["domain/commandline"]) != 0 {
		return p, errTarget
	}
	for _, node := range nodes["domain/os"] {
		for _, attr := range node.attrs {
			if attr.Name.Local == "firmware" && attr.Value != "" {
				return p, errTarget
			}
		}
	}
	state, err := n.tool.run(ctx, virsh, "domstate", id)
	if err != nil || state != "shut off" {
		return p, errTarget
	}
	if _, err = n.managedImage(ctx, id, false); err != nil {
		return p, err
	}
	list, err := n.snapshotNames(ctx, id)
	if err != nil || len(list.Items) != 0 {
		return p, errTarget
	}
	cfg, err := regular(n.vmPath("/boot/config/domain.cfg"))
	if err != nil {
		return p, err
	}
	root := strings.TrimSuffix(parseINI(string(cfg))[""]["DOMAINDIR"], "/")
	if !strings.HasPrefix(root, "/mnt/") || filepath.Clean(root) != root {
		return p, errTarget
	}
	selected, err := catalog.VMExternalDrives(in)
	if err != nil {
		return p, err
	}
	devices, err := vmDisks(raw)
	if err != nil {
		return p, err
	}
	for name, d := range devices {
		if d.Device == "cdrom" && d.Type == "file" && d.Source.File == "" && d.Source.Dev == "" {
			continue
		}
		if d.Device != "disk" || !slices.Contains(selected, name) {
			return p, errTarget
		}
	}
	var stamps []string
	for _, name := range selected {
		d := devices[name]
		file, kind := d.Source.File, d.Driver.Type
		if d.Device != "disk" || d.Type != "file" || !strings.HasPrefix(file, "/mnt/") || filepath.Clean(file) != file || d.Source.Dev != "" ||
			(kind != "raw" && kind != "qcow2") || !safe(filepath.Base(file)) || d.Backing != nil && (d.Backing.Source != (vmDiskSource{}) || d.Backing.Backing != nil) {
			return p, errTarget
		}
		file, err = n.fsSnapshotPhysicalPath(ctx, file)
		if err != nil {
			return p, err
		}
		dir := filepath.Dir(file)
		parts := strings.Split(strings.TrimPrefix(dir, "/mnt/"), "/")
		if len(parts) < 3 || !poolNamePattern.MatchString(parts[0]) || slices.Contains([]string{"user", "user0", "disks", "remotes", "addons"}, parts[0]) ||
			(filepath.Base(dir) != id && (!safe(def.Name) || filepath.Base(dir) != def.Name)) || (p.dir != "" && dir != p.dir) {
			return p, errTarget
		}
		realRoot := filepath.Dir(dir)
		if root != realRoot && !(strings.HasPrefix(root, "/mnt/user/") && sameUnraidFile(root, realRoot)) {
			return p, errTarget
		}
		info, _, err := n.observeImage(ctx, file, kind, false)
		if err != nil || info.Backing != "" {
			return p, errTarget
		}
		p.dir = dir
		p.drives = append(p.drives, fsSnapshotDrive{drive: name, source: d.Source.File, file: file, kind: kind})
		stamps = append(stamps, fmt.Sprint(info.Size))
	}
	if err = n.fsSnapshotExtraRefs(raw, id, p.dir); err != nil {
		return p, err
	}
	p.files, err = n.fsSnapshotTree(n.vmPath(p.dir), p.drives, in["method"] == "ZFS")
	if err != nil {
		return p, err
	}
	refs, err := n.fsSnapshotReferences(ctx, id, p)
	if err != nil {
		return p, err
	}
	p.scope = hash(raw + "\x00" + root + "\x00" + p.dir + "\x00" + refs)
	for _, d := range p.drives {
		stamps = append(stamps, p.files[d.drive].stamp)
	}
	p.generation = hash(p.scope + "\x00" + strings.Join(stamps, "\x00"))
	return p, nil
}

// Follow each registered neighbor's live and saved backing chains. An Unraid
// user share may expose a pool file with a different device/inode pair.
func (n NativeVMs) fsSnapshotReferences(ctx context.Context, id string, p fsSnapshotDisks) (string, error) {
	domains, err := n.Domains(ctx, "")
	if err != nil || !slices.Contains(domains.Items, id) {
		return "", errTarget
	}
	slices.Sort(domains.Items)
	var versions []string
	for _, other := range domains.Items {
		if other == id {
			continue
		}
		state, e := n.tool.run(ctx, virsh, "domstate", other)
		if e != nil || state == "" {
			return "", errTarget
		}
		if _, e = n.managedImage(ctx, other, false); e != nil {
			return "", e
		}
		snaps, e := n.snapshotNames(ctx, other)
		if e != nil || len(snaps.Items) != 0 {
			return "", errTarget
		}
		versions = append(versions, other, state)
		defs := [][]string{{"--inactive"}}
		if state != "shut off" {
			defs = append(defs, nil)
		}
		for _, args := range defs {
			def, raw, e := n.readXML(ctx, other, args...)
			if e != nil {
				return "", e
			}
			if e = n.fsSnapshotExtraRefs(raw, id, p.dir); e != nil {
				return "", e
			}
			if def.Name == p.vmName {
				return "", errTarget
			}
			versions = append(versions, hash(raw))

			_, rows, b, e := n.externalDB(def.Name)
			if e != nil {
				return "", e
			}
			versions = append(versions, hash(string(b)))
			for _, name := range slices.Sorted(maps.Keys(rows)) {
				item := rows[name]
				var row struct {
					externalRecord
					XML string `json:"xml"`
				}
				if json.Unmarshal(item, &row) != nil || len(row.Backing) == 0 || (row.Method != "QEMU" && row.Method != "ZFS" && row.Method != "BTRFS") {
					return "", errTarget
				}
				if row.XML != "" {
					var stored managedVMXML
					if xml.Unmarshal([]byte(row.XML), &stored) != nil || stored.UUID != other || stored.Name != def.Name || n.fsSnapshotExtraRefs(row.XML, id, p.dir) != nil {
						return "", errTarget
					}
					refs, e := n.fsNeighborImages(ctx, id, p, row.XML)
					if e != nil {
						return "", e
					}
					versions = append(versions, refs)
				}
				if row.Primary != "" && (!filepath.IsAbs(row.Primary) || n.checkVMSnapshotPath(row.Primary, id, p.dir) != nil) {
					return "", errTarget
				}
				for _, drive := range p.drives {
					if recordUsesImages(row.externalRecord, drive.file) {
						return "", errTarget
					}
				}
				for _, chain := range row.Backing {
					for _, path := range chain {
						if !filepath.IsAbs(path) || filepath.Clean(path) != path || fsSnapshotSidePath(path, id) {
							return "", errTarget
						}
						real, e := filepath.EvalSymlinks(n.vmPath(path))
						if e != nil || real != n.vmPath(path) {
							return "", errTarget
						}
					}
				}
			}
			refs, e := n.fsNeighborImages(ctx, id, p, raw)
			if e != nil {
				return "", e
			}
			versions = append(versions, refs)
		}
	}
	return hash(strings.Join(versions, "\x00")), nil
}

func (n NativeVMs) fsNeighborImages(ctx context.Context, id string, p fsSnapshotDisks, raw string) (string, error) {
	var versions []string
	var unmanaged struct {
		Filesystems []struct{} `xml:"devices>filesystem"`
		Hostdev     []struct{} `xml:"devices>hostdev"`
		Commandline []struct{} `xml:"commandline"`
	}
	if xml.Unmarshal([]byte(raw), &unmanaged) != nil || len(unmanaged.Filesystems)+len(unmanaged.Hostdev)+len(unmanaged.Commandline) > 0 {
		return "", errTarget
	}
	disks, e := vmDisks(raw)
	if e != nil {
		return "", e
	}
	var targets []string
	for name := range disks {
		targets = append(targets, name)
	}
	slices.Sort(targets)
	for _, name := range targets {
		d := disks[name]
		path, kind := d.Source.File, d.Driver.Type
		if d.Device == "cdrom" && d.Type == "file" && path == "" {
			continue
		}
		if d.Type != "file" || path == "" {
			return "", errTarget
		}
		seen := map[string]bool{}
		for path != "" {
			if !filepath.IsAbs(path) || filepath.Clean(path) != path || fsSnapshotSidePath(path, id) || seen[path] || len(seen) >= 128 || (kind != "raw" && kind != "qcow2") {
				return "", errTarget
			}
			for _, drive := range p.drives {
				if sameUnraidFile(path, drive.file) {
					return "", errTarget
				}
			}
			seen[path] = true
			info, _, e := n.observeImage(ctx, path, kind, true)
			if e != nil {
				return "", e
			}
			versions = append(versions, path, info.Backing)
			path, kind = info.Backing, info.BackingFormat
		}
	}
	return hash(strings.Join(versions, "\x00")), nil
}

func fsSnapshotSidePath(path, id string) bool {
	for _, part := range strings.Split(path, "/") {
		if part == ".zfs" || strings.HasPrefix(part, ".unraid-cli-btrfs-"+id+"-") {
			return true
		}
	}
	return false
}
