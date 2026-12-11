package adapters

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
)

func (p externalPlan) removalPaths() []string {
	var files []string
	for _, v := range p.volumes {
		files = append(files, v.overlay)
	}
	if p.memoryIdentity != "" {
		mem, def := p.memoryFiles()
		files = append(files, mem, def)
	}
	return files
}

func recordUsesImages(row externalRecord, path string) bool {
	if mem := row.Memory["@attributes"]["file"]; mem != "" && sameUnraidFile(mem, path) {
		return true
	}
	for _, item := range row.Disks {
		if sameUnraidFile(item.Source.Attr["file"], path) {
			return true
		}
	}
	for _, chain := range row.Backing {
		for _, file := range chain {
			if sameUnraidFile(file, path) {
				return true
			}
		}
	}
	return false
}
func sameUnraidFile(a, b string) bool {
	if a == b {
		return true
	}
	// The user share and disk/pool mount can expose a file with different inode
	// numbers. Conservatively treat their matching relative paths as one file.
	if !strings.HasPrefix(a, "/mnt/") || !strings.HasPrefix(b, "/mnt/") {
		return false
	}
	_, relA, okA := strings.Cut(strings.TrimPrefix(a, "/mnt/"), "/")
	_, relB, okB := strings.Cut(strings.TrimPrefix(b, "/mnt/"), "/")
	return okA && okB && relA == relB
}

// Check saved and live definitions and known snapshots of all registered VMs
// before deleting a detached volume. Requesting metadata retirement alone does
// not require reading unrelated domains.
func (n NativeVMs) unusedSnapshotImages(ctx context.Context, id string, p externalPlan) (string, error) {
	ids, e := n.Domains(ctx, "")
	if e != nil || !slices.Contains(ids.Items, id) {
		return "", errTarget
	}
	slices.Sort(ids.Items)
	checkPath := func(path string) error {
		for _, file := range p.removalPaths() {
			if sameUnraidFile(file, path) {
				return errTarget
			}
		}
		return nil
	}
	var gen strings.Builder
	for _, other := range ids.Items {
		list, e := n.snapshotNames(ctx, other)
		if e != nil || len(list.Items) != 0 {
			return "", errTarget
		}
		state, e := n.tool.run(ctx, virsh, "domstate", other)
		if e != nil || state == "" {
			return "", errTarget
		}
		configs := [][]string{{"--inactive"}}
		if state != "shut off" {
			configs = append(configs, nil)
		}
		for _, args := range configs {
			d, raw, e := n.readXML(ctx, other, args...)
			if e != nil {
				return "", e
			}
			gen.WriteString(hash(raw))
			if other != id {
				_, rows, b, e := n.externalDB(d.Name)
				if e != nil {
					return "", e
				}
				gen.WriteString(hash(string(b)))
				for _, item := range rows {
					var row externalRecord
					if json.Unmarshal(item, &row) != nil || len(row.Disks) == 0 || row.Method != "QEMU" {
						return "", errTarget
					}
					for _, file := range p.removalPaths() {
						if recordUsesImages(row, file) {
							return "", errTarget
						}
					}
				}
			}
			devices, e := vmDisks(raw)
			if e != nil {
				return "", e
			}
			var names []string
			for k := range devices {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, key := range names {
				dev := devices[key]
				if dev.Type != "file" {
					return "", errTarget
				}
				if dev.Device == "cdrom" && dev.Source.File == "" {
					continue
				}
				path, kind := dev.Source.File, dev.Driver.Type
				seen := map[string]bool{}
				for path != "" {
					if !filepath.IsAbs(path) || filepath.Clean(path) != path || seen[path] || len(seen) >= 128 || checkPath(path) != nil {
						return "", errTarget
					}
					seen[path] = true
					// Only local raw and QCOW2 are verifiable by this implementation.
					if kind != "raw" && kind != "qcow2" {
						return "", errTarget
					}
					info, _, e := n.observeImage(ctx, path, kind, true)
					if e != nil {
						return "", e
					}
					gen.WriteString(hash(path + "\x00" + info.Backing))
					kind = info.BackingFormat
					if kind == "" && info.Backing != "" {
						if strings.HasSuffix(info.Backing, "qcow2") {
							kind = "qcow2"
						} else if strings.HasSuffix(info.Backing, ".raw") {
							kind = "raw"
						}
					}
					path = info.Backing
				}
			}
		}
	}
	return hash(gen.String()), nil
}

func (n NativeVMs) snapshotLock(id string) (*os.File, error) {
	dir := n.vmPath("/run/unraid-cli-vm-snapshots")
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	real, e := filepath.EvalSymlinks(dir)
	if e != nil || real != dir {
		return nil, errTarget
	}
	st, e := os.Stat(dir)
	if e != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 || int(st.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return nil, errTarget
	}
	f, e := os.OpenFile(filepath.Join(dir, id+".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		return nil, e
	}
	return f, nil
}
