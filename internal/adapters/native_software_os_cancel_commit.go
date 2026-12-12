package adapters

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

// Open both parents without following a redirected directory. Keep their
// descriptors open through rollback, even if a native writer renames a parent.
type cancelMove struct {
	src, dst           fileEndpoint
	original, replaced os.FileInfo
}

func (m cancelMove) matches(p fileEndpoint, want os.FileInfo) bool {
	st, err := p.dir.Lstat(p.name)
	if want == nil {
		return errors.Is(err, os.ErrNotExist)
	}
	return err == nil && os.SameFile(st, want) && st.Size() == want.Size() && st.ModTime() == want.ModTime()
}

type cancelTransaction struct {
	dirs    map[string]*os.Root
	garbage []cancelFile
}

func (tx *cancelTransaction) endpoint(path string) (fileEndpoint, error) {
	dir := filepath.Dir(path)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return fileEndpoint{}, errTarget
	}
	if tx.dirs[dir] == nil {
		tx.dirs[dir], err = os.OpenRoot(dir)
		if err != nil {
			return fileEndpoint{}, err
		}
	}
	return fileEndpoint{tx.dirs[dir], filepath.Base(path)}, nil
}

func (tx *cancelTransaction) move(pair cancelPair) error {
	source, err := tx.endpoint(pair.from.path)
	if err != nil {
		return err
	}
	dest, err := tx.endpoint(pair.to.path)
	if err != nil {
		return err
	}
	m := cancelMove{source, dest, pair.from.info, pair.to.info}
	if m.original == nil || !m.matches(source, m.original) || !m.matches(dest, m.replaced) {
		return errTarget
	}
	if m.replaced == nil {
		err = renameShareFile(source, dest, true)
	} else {
		err = swapIgnoredFiles(source, dest)
	}
	if err != nil {
		return err
	}
	if !m.matches(dest, m.original) || !m.matches(source, m.replaced) {
		return errTarget
	}
	if m.replaced != nil {
		obsolete := pair.to
		obsolete.path = pair.from.path
		tx.garbage = append(tx.garbage, obsolete)
	}
	return nil
}

func (tx *cancelTransaction) sync() error {
	for _, dir := range tx.dirs {
		if err := mkdirSyncDir(dir); err != nil {
			return err
		}
	}
	return nil
}

func removeCancelFile(node cancelFile) error {
	st, err := os.Lstat(node.path)
	if err != nil || node.info == nil || !os.SameFile(st, node.info) || st.Size() != node.info.Size() || st.ModTime() != node.info.ModTime() {
		return errTarget
	}
	return os.Remove(node.path)
}

func (n NativeSoftware) cancelReadback(ctx context.Context, p osCancelPlan, from string) error {
	boot, running, err := n.osBoot()
	if err != nil || boot != p.boot || running != from {
		return errTarget
	}
	mounts, err := n.cancelMounts(ctx, "/boot")
	if err != nil || mounts != p.mounts {
		return errTarget
	}
	if _, err = n.cancelQueue(); err != nil {
		return err
	}
	if _, err = os.Lstat(p.flash.path); !errors.Is(err, os.ErrNotExist) {
		return errTarget
	}
	if _, err = os.Lstat(p.report.path); !errors.Is(err, os.ErrNotExist) {
		return errTarget
	}
	link, err := os.Readlink(p.registration.path)
	if err != nil || link != p.builtin.path {
		return errTarget
	}
	actual, err := readReleaseFile(link)
	if err != nil || hash(string(actual)) != p.builtin.digest {
		return errTarget
	}
	readme, err := readReleaseFile(p.readme.path)
	if err != nil || string(readme) != normalOSReadme {
		return errTarget
	}
	digests := make(map[string]string, len(p.files))
	for _, pair := range p.files {
		got, e := cancelSnapshot(pair.to.path, false)
		if e != nil || got.info == nil || got.digest != pair.from.digest {
			return errTarget
		}
		digests[filepath.Base(got.path)] = got.digest
	}
	var restored []string
	for _, name := range slices.Sorted(maps.Keys(digests)) {
		restored = append(restored, name, digests[name])
	}
	if hash(strings.Join(restored, "\x00")) != p.restoredSHA {
		return errTarget
	}
	return nil
}

func (n NativeSoftware) CancelOS(ctx context.Context, from, to, expected string, state ...string) (Reference, error) {
	if len(state) != 2 {
		return Reference{}, ErrNotApplied
	}
	return n.cancelOSRun(ctx, from, to, expected, state[0], state[1], nil)
}

func (n NativeSoftware) cancelOSRun(ctx context.Context, from, to, expected, state, runID string, afterMove func(int)) (Reference, error) {
	if err := authorize(ctx, catalog.OSCancel, "host"); err != nil {
		return Reference{}, err
	}
	lock, err := n.lockCancel()
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	defer lock.Close()

	p, err := n.cancelPlan(ctx, from, to)
	if err != nil {
		return Reference{}, err
	}
	if expected == "" || expected != p.generation {
		return Reference{}, ErrNotApplied
	}
	tx := cancelTransaction{dirs: map[string]*os.Root{}}
	defer func() {
		for _, dir := range tx.dirs {
			dir.Close()
		}
	}()
	// Never run the firmware's unrestricted mv glob or rm -rf on the live
	// nextboot queue. Restore only preflighted names and keep their old
	// inodes until every boot file and both registrations have been read back.
	pairs := append([]cancelPair(nil), p.files...)
	path, err := cancelJournalPath(state, runID, true)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	entries, e := os.ReadDir(filepath.Dir(path))
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			return Reference{}, ErrNotApplied
		}
	}
	if _, e := os.Lstat(path); !errors.Is(e, os.ErrNotExist) {
		return Reference{}, ErrNotApplied
	}
	tempName := ".unraid-cli-cancel-" + runID
	for _, d := range []cancelFile{p.registration, p.readme, p.flash, p.report} {
		if _, e := os.Lstat(filepath.Join(filepath.Dir(d.path), tempName)); !errors.Is(e, os.ErrNotExist) {
			return Reference{}, ErrNotApplied
		}
	}
	journal := cancelJournal{Phase: "preparing", RunID: runID, From: from, To: to, Generation: expected, Boot: p.boot, Mounts: p.mounts, RestoredSHA: p.restoredSHA, RegistrationSHA: p.builtin.digest}
	if err = disk.Save(path, &journal); err != nil {
		return Reference{}, errTarget
	}
	for _, dest := range []cancelFile{p.registration, p.readme} {
		temp := filepath.Join(filepath.Dir(dest.path), tempName)
		if dest.path == p.registration.path {
			err = os.Symlink(p.builtin.path, temp)
		} else {
			var f *os.File
			f, err = os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, dest.info.Mode().Perm())
			if err == nil {
				_, err = f.WriteString(normalOSReadme)
				err = errors.Join(err, f.Sync(), f.Close())
				if err != nil {
					_ = os.Remove(temp)
				}
			}
		}
		if err != nil {
			return Reference{}, errTarget
		}
		node, err := cancelSnapshot(temp, dest.path == p.registration.path)
		if err != nil || node.info == nil {
			return Reference{}, errTarget
		}

		pairs = append(pairs, cancelPair{node, dest})
	}
	for _, src := range []cancelFile{p.flash, p.report} {
		if src.info == nil {
			continue
		}
		temp := filepath.Join(filepath.Dir(src.path), tempName)
		dst := cancelFile{path: temp}
		pairs = append(pairs, cancelPair{src, dst})
		src.path = temp
		tx.garbage = append(tx.garbage, src)
	}
	for _, pair := range pairs {
		slot := n.cancelSlot(pair.from.path, pair.to.path)
		journal.Slots = append(journal.Slots, cancelJournalSlot{Slot: slot, Source: cancelTag(pair.from), SourceDigest: pair.from.digest, Destination: cancelTag(pair.to)})
	}
	for _, dir := range []cancelFile{p.registration, p.readme} {
		if _, err := tx.endpoint(dir.path); err != nil {
			return Reference{}, err
		}
	}
	if err := tx.sync(); err != nil {
		return Reference{}, err
	}
	if afterMove != nil {
		afterMove(-2)
	}
	journal.Phase = "open"
	if err = disk.Save(path, &journal); err != nil {
		return Reference{}, err
	}
	for i, pair := range pairs {
		if err = tx.move(pair); err != nil {
			return n.recoverCancel(ctx, &journal, path)
		}
		if afterMove != nil {
			afterMove(i + 1)
		}
	}
	if err = n.cancelReadback(ctx, p, from); err != nil {
		return n.recoverCancel(ctx, &journal, path)
	}
	if err = tx.sync(); err != nil {
		return n.recoverCancel(ctx, &journal, path)
	}
	journal.Phase = "committed"
	if err = disk.Save(path, &journal); err != nil {
		return Reference{}, err
	}
	if afterMove != nil {
		afterMove(-1)
	}
	for _, old := range tx.garbage {
		if err = removeCancelFile(old); err != nil {
			return Reference{}, errTarget
		}
	}
	left, err := os.ReadDir(n.path("/boot/previous"))
	if err != nil || len(left) != 0 {
		return Reference{}, errTarget
	}
	if err = tx.sync(); err != nil {
		return Reference{}, err
	}
	return journal.receipt(), nil
}
