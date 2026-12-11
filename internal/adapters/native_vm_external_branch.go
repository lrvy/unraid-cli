package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func layerIdentities(layers []externalImageLayer) []string {
	var result []string
	for _, l := range layers {
		result = append(result, l.stamp)
	}
	return result
}

// A fork departs the current path only as far as the common ancestor. Bind
// every abandoned named layer, and validate the original checkpoint parents.
func branchSelection(v externalVolume, name string, newer, identities []string) bool {
	if len(v.checkpoint) < 2 || !slices.Equal(identities, layerIdentities(v.checkpoint[1:])) {
		return false
	}
	parents := imagePaths(v.checkpoint[1:])
	var depart []string
	for i, l := range v.active {
		if j := slices.Index(parents, l.path); j >= 0 {
			return slices.Equal(imagePaths(v.active[i:]), parents[j:]) && slices.Equal(depart, newer)
		}
		s := v.snapshotAt(l.path)
		if s == "" {
			return false
		}
		if s != name {
			depart = append(depart, s)
		}
	}
	return false
}

// The stock 7.4.1 registry does not store inode generations. An imported
// checkpoint has separately verified ownership and backing paths. Its parents
// must already have been stable before the checkpoint's second of creation.
func (n NativeVMs) checkpointParentIdentities(v externalVolume, row externalRecord) []string {
	if row.ParentIdentities != nil {
		return row.ParentIdentities[v.drive]
	}
	epoch, err := strconv.ParseInt(row.Created, 10, 64)
	if err != nil || epoch <= 0 || epoch > time.Now().Unix() || len(v.checkpoint) < 2 {
		return nil
	}
	captured := time.Unix(epoch, 0)
	for _, parent := range v.checkpoint[1:] {
		st, err := os.Stat(n.vmPath(parent.path))
		if err != nil || !st.ModTime().Before(captured) {
			return nil
		}
	}
	return layerIdentities(v.checkpoint[1:])
}

func branchImage(v externalVolume, branch string) string {
	return filepath.Join(v.dir, v.stem+"."+branch+"qcow2")
}

func (n NativeVMs) publishBranchImage(ctx context.Context, v externalVolume, branch string) (os.FileInfo, error) {
	dest := n.vmPath(branchImage(v, branch))
	f, err := os.CreateTemp(filepath.Dir(dest), ".unraid-cli-branch-*")
	if err != nil {
		return nil, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Close(); err != nil {
		return nil, err
	}
	base := v.checkpoint[1]
	if _, err = n.tool.run(ctx, qemuImg, "create", "-q", "-f", "qcow2", "-F", base.kind, "-b", n.vmPath(base.path), tmp); err != nil {
		return nil, err
	}
	// Link publishes only if the name is still unused. The temporary and final
	// image are in the same directory, so QEMU's backing path stays unchanged.
	if err = os.Link(tmp, dest); err != nil {
		return nil, err
	}
	return os.Stat(dest)
}

func (n NativeVMs) changeExternalBranch(ctx context.Context, id string, p externalPlan) (Reference, error) {
	updated, err := pivotExternalXML(p, func(v externalVolume) externalImageLayer {
		return externalImageLayer{path: branchImage(v, p.branch), kind: "qcow2"}
	})
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	made := map[string]os.FileInfo{}
	registered := false
	defer func() {
		if !registered {
			for path, original := range made {
				if current, e := os.Lstat(path); e == nil && os.SameFile(original, current) {
					_ = os.Remove(path)
				}
			}
		}
	}()
	row := externalRecord{UUID: id, Name: p.branch, Method: "QEMU", State: "shutoff", Created: strconv.FormatInt(time.Now().Unix(), 10), Primary: p.volumes[0].dir, Parent: parentName(p.volumes[0]), Memory: map[string]map[string]string{"@attributes": {"snapshot": "no"}}, Backing: map[string][]string{}, ParentIdentities: map[string][]string{}}
	for _, v := range p.volumes {
		if parentName(v) != row.Parent {
			return Reference{}, errTarget
		}
		dest := branchImage(v, p.branch)
		info, e := n.publishBranchImage(ctx, v, p.branch)
		if e != nil {
			return Reference{}, e
		}
		made[n.vmPath(dest)] = info
		actual, e := n.externalChain(ctx, v, dest, "qcow2")
		if e != nil || len(actual) < 2 || !slices.Equal(actual[1:], v.checkpoint[1:]) {
			return Reference{}, errTarget
		}
		entry := externalDisk{Attr: map[string]string{"name": v.drive, "snapshot": "external"}}
		entry.Source.Attr = map[string]string{"file": dest}
		entry.Driver.Attr = map[string]string{"type": "qcow2"}
		row.Disks = append(row.Disks, entry)
		paths := imagePaths(actual)
		row.Backing[v.drive] = paths
		reverse := slices.Clone(paths)
		slices.Reverse(reverse)
		row.Backing["r"+v.drive] = reverse
		row.ParentIdentities[v.drive] = layerIdentities(actual[1:])
	}
	expected, e := json.Marshal(row)
	if e != nil {
		return Reference{}, e
	}
	dir := filepath.Base(filepath.Dir(p.dbPath))
	_, _, before, e := n.externalDB(dir)
	if e != nil || !bytes.Equal(before, p.original) {
		return Reference{}, errTarget
	}
	p.records[p.branch] = expected
	records, e := json.MarshalIndent(p.records, "", "  ")
	if e != nil {
		return Reference{}, e
	}
	// Persist a recoverable, inactive branch before pivoting the definition.
	// A failed or interrupted define cannot leave a VM using an untracked image.
	if e = disk.Write(p.dbPath, records); e != nil {
		// Rename may have succeeded before the directory fsync failed. Only
		// retire the new files when the original registry is still intact.
		_, _, current, readErr := n.externalDB(dir)
		registered = readErr != nil || !bytes.Equal(current, p.original)
		return Reference{}, e
	}
	registered = true
	_, _, actual, e := n.externalDB(dir)
	if e != nil || !bytes.Equal(records, actual) {
		return Reference{}, errTarget
	}
	if e = n.define(ctx, string(updated)); e != nil {
		return Reference{}, e
	}
	_, raw, e := n.readXML(ctx, id, "--inactive")
	if e != nil {
		return Reference{}, e
	}
	disks, e := vmDisks(raw)
	if e != nil {
		return Reference{}, e
	}
	for _, v := range p.volumes {
		d := disks[v.drive]
		if d.Source.File != branchImage(v, p.branch) || d.Driver.Type != "qcow2" {
			return Reference{}, errTarget
		}
		observed, e := n.externalChain(ctx, v, d.Source.File, "qcow2")
		if e != nil || len(observed) < 2 || !slices.Equal(observed[1:], v.checkpoint[1:]) {
			return Reference{}, errTarget
		}
	}
	state := "shut off"
	if p.memory {
		if e = n.restoreExternalMemory(ctx, id, p, string(updated)); e != nil {
			return Reference{}, e
		}
		state = "running"
	}
	return vmReceipt(p.name, map[string]string{"uuid": id, "branch": p.branch, "state": state, "memory": strconv.FormatBool(p.memory), "overlay_retained": "yes"}), nil
}
