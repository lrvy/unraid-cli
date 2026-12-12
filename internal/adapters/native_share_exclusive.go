package adapters

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Production uses no-follow kernel xattrs and mount identities. Synthetic
// fixtures can supply the shfs-generated attribute and a mounted-pool probe.
type exclusiveShareChecks struct {
	location func(*os.Root, string) (string, error)
	mounted  func(*os.Root, *os.Root) error
}

func openSelectedShare(parent string, base *os.Root, share string, native []NativeShares) (*os.Root, error) {
	named, err := base.Lstat(share)
	if err != nil {
		return nil, err
	}
	if named.IsDir() {
		root, err := pinNamedDirectory(base, share, named)
		if err != nil {
			return nil, err
		}
		if err = sameShareMount(base, root); err != nil {
			root.Close()
			return nil, err
		}
		return root, nil
	}
	if named.Mode()&fs.ModeSymlink == 0 {
		return nil, errTarget
	}
	var n NativeShares
	if len(native) == 1 {
		n = native[0]
	}
	if parent != filepath.Join(n.mountPath(), "user") {
		return nil, errTarget
	}
	return n.exclusiveShareRoot(base, share, named)
}

func pinNamedDirectory(parent *os.Root, name string, id fs.FileInfo) (*os.Root, error) {
	if !id.IsDir() {
		return nil, errTarget
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	pinned, err := dir.Stat(".")
	if err != nil || !os.SameFile(id, pinned) {
		dir.Close()
		return nil, errTarget
	}
	return dir, nil
}

func (n NativeShares) exclusiveShareRoot(user *os.Root, share string, link fs.FileInfo) (*os.Root, error) {
	check := exclusiveShareChecks{location: readShareLocation, mounted: requirePoolMount}
	if n.exclusiveChecks != nil {
		check = *n.exclusiveChecks
	}
	if check.location == nil || check.mounted == nil {
		return nil, errTarget
	}
	state, err := n.table("shares")
	if err != nil {
		return nil, err
	}
	if v := state[share]["exclusive"]; v != "yes" && v != "1" {
		return nil, errTarget
	}
	pool, err := check.location(user, share)
	if err != nil {
		return nil, err
	}
	if !safe(pool) || pool == "user" || pool == "user0" || pool == "rootshare" {
		return nil, errTarget
	}
	disks, err := n.table("disks")
	if err != nil {
		return nil, err
	}
	if disks[pool]["type"] != "Cache" || disks[pool]["fsStatus"] != "Mounted" {
		return nil, errTarget
	}

	// Match the exact canonical absolute target, or the equivalent single
	// upward component relative to /mnt/user. Never follow the shfs symlink.
	target, err := user.Readlink(share)
	if err != nil {
		return nil, err
	}
	physical := filepath.Join(n.mountPath(), pool, share)
	if target != physical && target != filepath.Join("..", pool, share) {
		return nil, errTarget
	}

	mounts, err := os.OpenRoot(n.mountPath())
	if err != nil {
		return nil, err
	}
	defer mounts.Close()
	poolName, err := mounts.Lstat(pool)
	if err != nil {
		return nil, err
	}
	backing, err := pinNamedDirectory(mounts, pool, poolName)
	if err != nil {
		return nil, err
	}
	defer backing.Close()
	if err = check.mounted(mounts, backing); err != nil {
		return nil, err
	}

	name, err := backing.Lstat(share)
	if err != nil {
		return nil, err
	}
	root, err := pinNamedDirectory(backing, share, name)
	if err != nil {
		return nil, err
	}
	if err = verifyShareBacking(backing, root, share, physical); err != nil {
		root.Close()
		return nil, err
	}
	// Re-check the emulated link after opening the physical directory. The
	// returned descriptor remains anchored even if the named entry is moved.
	now, err := user.Lstat(share)
	if err != nil || !os.SameFile(link, now) || fileGeneration(link) != fileGeneration(now) {
		root.Close()
		return nil, errTarget
	}
	again, err := user.Readlink(share)
	if err != nil || again != target {
		root.Close()
		return nil, errTarget
	}
	return root, nil
}

func requirePoolMount(parent, pool *os.Root) error {
	err := sameShareMount(parent, pool)
	if errors.Is(err, errShareMountBoundary) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("exclusive share pool is not a mounted filesystem")
}

func decodeMountName(s string) string {
	return strings.NewReplacer("\\040", " ", "\\011", "\t", "\\012", "\n", "\\134", "\\").Replace(s)
}
