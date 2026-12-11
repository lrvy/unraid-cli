package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// Revalidate the pool before passing an ID to btrfs. The numeric root ID has
// meaning only within this filesystem; a remount at the same path is stale.
func (n NativeVMs) btrfsCheckMount(ctx context.Context, p btrfsVMPlan) error {
	m := p
	if err := n.btrfsVMMount(ctx, &m); err != nil || m.mountID != p.mountID || m.fsid != p.fsid {
		return errTarget
	}
	return nil
}

func (n NativeVMs) btrfsCloneVM(ctx context.Context, p btrfsVMPlan, source, dest string, origin btrfsVMSubvol, ro bool, wanted map[string]fsSnapshotFile) (btrfsVMSubvol, error) {
	var zero btrfsVMSubvol
	if err := n.btrfsCheckMount(ctx, p); err != nil {
		return zero, err
	}
	if err := n.btrfsStore(p.store, true); err != nil {
		return zero, err
	}
	s, err := n.btrfsVMSubvolume(ctx, source)
	if err != nil || s != origin {
		return zero, errTarget
	}
	if _, err = os.Lstat(n.vmPath(dest)); !errors.Is(err, os.ErrNotExist) {
		return zero, errTarget
	}
	args := []string{"subvolume", "snapshot"}
	if ro {
		args = append(args, "-r")
	}
	args = append(args, n.vmPath(source), n.vmPath(dest))
	if _, err = n.tool.run(ctx, btrfsProgram, args...); err != nil {
		return zero, err
	}
	s, err = n.btrfsVMSubvolume(ctx, dest)
	if err != nil || s.ReadOnly != ro || s.Parent != origin.UUID || s.UUID == origin.UUID || s.ID == origin.ID {
		return zero, errTarget
	}
	tree, err := n.fsSnapshotTree(n.vmPath(dest), p.drives, false)
	if err != nil || !n.btrfsCompareTrees(tree, wanted) {
		return zero, errTarget
	}
	// Persist the new directory entry before publishing its metadata or using
	// it as the replacement for the active VM.
	if err = syncBtrfsVMDir(n.vmPath(filepath.Dir(dest))); err != nil {
		return zero, err
	}
	return s, nil
}
func syncBtrfsVMDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (n NativeVMs) btrfsDeleteVM(ctx context.Context, id string, in map[string]any, p btrfsVMPlan, path string, want btrfsVMSubvol, scope string) error {
	d, err := n.offlineFSDisks(ctx, id, in)
	if err != nil || d.scope != scope {
		return errTarget
	}
	if err = n.btrfsCheckMount(ctx, p); err != nil {
		return err
	}
	if err = n.btrfsStore(p.store, true); err != nil {
		return err
	}
	actual, err := n.btrfsVMSubvolume(ctx, path)
	if err != nil || actual != want {
		return errTarget
	}
	def, err := n.btrfsVMDefault(ctx, p)
	if err != nil || def == actual.ID {
		return errTarget
	}
	active, err := n.btrfsVMSubvolume(ctx, p.dir)
	if err != nil || active.ID == actual.ID {
		return errTarget
	}
	if _, err = n.fsSnapshotTree(n.vmPath(path), p.drives, false); err != nil {
		return err
	}
	// Delete exactly the preflighted root ID, never a replacement at its old
	// pathname. No recursive deletion is permitted.
	if _, err = n.tool.run(ctx, btrfsProgram, "subvolume", "delete", "--commit-after", "--subvolid", strconv.FormatUint(want.ID, 10), n.vmPath(p.mount)); err != nil {
		return err
	}
	if _, err = os.Lstat(n.vmPath(path)); !errors.Is(err, os.ErrNotExist) {
		return errTarget
	}
	return nil
}

// The intent is durable before exchange. It binds both possible names to
// native identities, so a retry can finish the same switch or only its
// cleanup after the kernel already switched every disk.
type btrfsVMRestore struct {
	Scope           string        `json:"scope"`
	Snapshot        string        `json:"snapshot_uuid"`
	Old             btrfsVMSubvol `json:"old"`
	New             btrfsVMSubvol `json:"new"`
	OldFiles        string        `json:"old_files"`
	CheckpointFiles string        `json:"checkpoint_files"`
}

func btrfsVMFileSignature(tree map[string]fsSnapshotFile) string {
	var values []string
	for k, v := range tree {
		values = append(values, fmt.Sprintf("%s:%d:%d", k, v.size, v.mtime))
	}
	slices.Sort(values)
	return hash(strings.Join(values, "\x00"))
}
func sameBtrfsVMRoot(a, b btrfsVMSubvol) bool {
	return a.UUID == b.UUID && a.ID == b.ID && a.Created == b.Created && a.ReadOnly == b.ReadOnly && a.Parent == b.Parent
}
func (n NativeVMs) verifyBtrfsRestore(ctx context.Context, p btrfsVMPlan, hasStage bool) error {
	r := p.restore
	if r.Snapshot != p.snap.UUID || r.Scope != p.scope || r.New.ReadOnly || r.Old.ReadOnly || r.New.Parent != p.snap.UUID ||
		r.New.UUID == r.Old.UUID || r.New.ID == r.Old.ID || !nativeBtrfsUUID(r.Old.UUID) || !nativeBtrfsUUID(r.New.UUID) {
		return errTarget
	}
	snap, err := n.fsSnapshotTree(n.vmPath(p.snapPath), p.drives, false)
	if err != nil || btrfsVMFileSignature(snap) != r.CheckpointFiles {
		return errTarget
	}
	expectedStage, expectedFiles := r.Old, r.OldFiles
	switch {
	case sameBtrfsVMRoot(p.active, r.Old):
		if !hasStage || btrfsVMFileSignature(p.files) != r.OldFiles {
			return errTarget
		}
		expectedStage, expectedFiles = r.New, r.CheckpointFiles
	case sameBtrfsVMRoot(p.active, r.New):
		if btrfsVMFileSignature(p.files) != r.CheckpointFiles {
			return errTarget
		}
	default:
		return errTarget
	}
	if !hasStage {
		// An interrupted native delete must not be mistaken for a rename.
		return n.btrfsVMMissing(ctx, p, expectedStage)
	}
	stage := filepath.Join(p.store, "restore")
	root, err := n.btrfsVMSubvolume(ctx, stage)
	if err != nil || !sameBtrfsVMRoot(root, expectedStage) {
		return errTarget
	}
	files, err := n.fsSnapshotTree(n.vmPath(stage), p.drives, false)
	if err != nil || btrfsVMFileSignature(files) != expectedFiles {
		return errTarget
	}
	return nil
}

func (n NativeVMs) btrfsRestoreVM(ctx context.Context, id string, in map[string]any, p btrfsVMPlan) (btrfsVMSubvol, error) {
	var zero btrfsVMSubvol
	stage := filepath.Join(p.store, "restore")
	intentPath := n.vmPath(filepath.Join(p.store, "restore.json"))
	if p.restore == nil {
		want, err := n.fsSnapshotTree(n.vmPath(p.snapPath), p.drives, false)
		if err != nil {
			return zero, err
		}
		clone, err := n.btrfsCloneVM(ctx, p, p.snapPath, stage, p.snap, false, want)
		if err != nil {
			return zero, err
		}
		now, err := n.btrfsSnapshotPlan(ctx, "vm.external_snapshot.revert", id, in, true)
		if err != nil || now.generation != p.generation {
			return zero, errTarget
		}
		intent := btrfsVMRestore{Scope: p.scope, Snapshot: p.snap.UUID, Old: p.active, New: clone, OldFiles: btrfsVMFileSignature(p.files), CheckpointFiles: btrfsVMFileSignature(want)}
		if err = disk.Save(intentPath, intent); err != nil {
			return zero, err
		}
	}
	check, err := n.btrfsSnapshotPlan(ctx, "vm.external_snapshot.revert", id, in)
	if err != nil || check.restore == nil {
		return zero, errTarget
	}
	livePath, stagePath := n.vmPath(p.dir), n.vmPath(stage)
	if sameBtrfsVMRoot(check.active, check.restore.Old) {
		// Linux renameat2 exchanges both subvolume directory entries atomically.
		if err = disk.Exchange(livePath, stagePath); err != nil {
			return zero, err
		}
	}
	for _, dir := range []string{filepath.Dir(livePath), filepath.Dir(stagePath)} {
		if err = syncBtrfsVMDir(dir); err != nil {
			return zero, err
		}
	}
	after, err := n.btrfsSnapshotPlan(ctx, "vm.external_snapshot.revert", id, in)
	if err != nil || after.restore == nil || !sameBtrfsVMRoot(after.active, after.restore.New) {
		return zero, errTarget
	}
	if _, err = os.Lstat(stagePath); err == nil {
		old, err := n.btrfsVMSubvolume(ctx, stage)
		if err != nil || !sameBtrfsVMRoot(old, after.restore.Old) {
			return zero, errTarget
		}
		if err = n.btrfsDeleteVM(ctx, id, in, after, stage, old, after.scope); err != nil {
			return zero, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return zero, err
	}
	if err = os.Remove(intentPath); err != nil {
		return zero, err
	}
	if err = syncBtrfsVMDir(n.vmPath(p.store)); err != nil {
		return zero, err
	}
	return after.active, nil
}

// A complete listing from the top-level mount proves a deleted root no longer
// has a name anywhere on this filesystem. A failed lookup is insufficient.
func (n NativeVMs) btrfsVMMissing(ctx context.Context, p btrfsVMPlan, want btrfsVMSubvol) error {
	out, err := n.tool.run(ctx, btrfsProgram, "subvolume", "list", "-u", n.vmPath(p.mount))
	if err != nil {
		return err
	}
	seenActive := false
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		meta, path, ok := strings.Cut(line, " path ")
		f := strings.Fields(meta)
		if !ok || path == "" || len(f) != 9 || f[0] != "ID" || f[2] != "gen" || f[4] != "top" || f[5] != "level" || f[7] != "uuid" || !nativeBtrfsUUID(f[8]) {
			return errTarget
		}
		id, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil || id == want.ID || f[8] == want.UUID {
			return errTarget
		}
		if id == p.active.ID && f[8] == p.active.UUID {
			seenActive = true
		}
	}
	if !seenActive {
		return errTarget
	}
	return nil
}
