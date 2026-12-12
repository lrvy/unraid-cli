package adapters

import (
	"os"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// Stage on the target filesystem for atomic publication. Never accept a
// staging name that was replaced by a symlink or another mount between mkdir
// and open. Cleanup only removes an empty directory with the pinned identity.
func newShareStage(parent *os.Root) (*os.Root, func(), error) {
	name := ".unraid-cli-" + disk.ID()
	if err := parent.Mkdir(name, 0700); err != nil {
		return nil, nil, err
	}
	created, err := parent.Lstat(name)
	if err != nil || !created.IsDir() || created.Mode().Perm()&0077 != 0 || sharePermissionSnapshot(created).UID != os.Geteuid() {
		return nil, nil, errTarget
	}
	remove := func() {
		if now, e := parent.Lstat(name); e == nil && os.SameFile(now, created) {
			_ = parent.Remove(name)
		}
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		remove()
		return nil, nil, err
	}
	closeStage := func() { remove(); _ = root.Close() }
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(opened, created) {
		closeStage()
		return nil, nil, errTarget
	}
	if err = sameShareMount(parent, root); err != nil {
		closeStage()
		return nil, nil, err
	}
	return root, closeStage, nil
}
