package adapters

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Check both views of a user-share disk before selecting the underlying
// filesystem. VM Manager uses system.LOCATION; shfs also reports every
// contributing device in system.LOCATIONS. A multi-device VM directory
// cannot be captured by a single filesystem snapshot.
func (n NativeVMs) fsSnapshotPhysicalPath(ctx context.Context, source string) (string, error) {
	rel, userPath := strings.CutPrefix(source, "/mnt/user/")
	if !userPath {
		return source, nil
	}
	share, inside, ok := strings.Cut(rel, "/")
	if !ok || !safe(share) || filepath.Clean(source) != source || inside == "" {
		return "", errTarget
	}
	mnt, err := n.tool.run(ctx, "/bin/findmnt", "-n", "-o", "SOURCE,FSTYPE", "--mountpoint", n.vmPath("/mnt/user"))
	if err != nil || !slices.Equal(strings.Fields(mnt), []string{"shfs", "fuse.shfs"}) {
		return "", errTarget
	}
	shares := NativeShares{mountDir: n.vmPath("/mnt"), stateDir: n.vmPath("/var/local/emhttp")}
	user, err := os.OpenRoot(n.vmPath("/mnt/user"))
	if err != nil {
		return "", err
	}
	defer user.Close()
	entry, err := user.Lstat(share)
	if err != nil {
		return "", err
	}
	if entry.Mode()&os.ModeSymlink != 0 {
		// An exclusive share is a shfs-generated link to one mounted pool.
		// Reuse the share adapter's exact link, emhttp and mount validation.
		dir, err := shares.exclusiveShareRoot(user, share, entry)
		if err != nil {
			return "", err
		}
		defer dir.Close()
		st, err := dir.Lstat(inside)
		if err != nil || !st.Mode().IsRegular() {
			return "", errTarget
		}
		root := dir.Name()
		resolved, err := filepath.EvalSymlinks(n.vmPath(source))
		if err != nil || resolved != filepath.Join(root, inside) {
			return "", errTarget
		}
		physical, err := filepath.Rel(shares.mountPath(), resolved)
		if err != nil || !filepath.IsLocal(physical) {
			return "", errTarget
		}
		return filepath.Join("/mnt", physical), nil
	}
	if !entry.IsDir() {
		return "", errTarget
	}
	alias := n.vmPath(source)
	real, err := filepath.EvalSymlinks(alias)
	if err != nil || real != alias {
		return "", errTarget
	}
	// Refuse nested bind mounts or aliases hiding entries within the union.
	mount, err := n.tool.run(ctx, "/bin/findmnt", "-n", "-o", "TARGET", "--target", alias)
	if err != nil || mount != n.vmPath("/mnt/user") {
		return "", errTarget
	}
	attr := func(name, path string) (string, error) {
		return n.tool.run(ctx, "/usr/bin/getfattr", "--no-dereference", "--absolute-names", "--only-values", "-n", name, path)
	}
	pool, err := attr("system.LOCATION", alias)
	if err != nil || !poolNamePattern.MatchString(pool) || slices.Contains([]string{"user", "user0", "disks", "remotes", "addons", "rootshare"}, pool) {
		return "", errTarget
	}
	for _, path := range []string{alias, filepath.Dir(alias)} {
		locations, err := attr("system.LOCATIONS", path)
		if err != nil || locations != pool {
			return "", errTarget
		}
	}
	disks, err := shares.table("disks")
	if err != nil {
		return "", err
	}
	row := disks[pool]
	if row["uuid"] == "" || row["fsStatus"] != "Mounted" || (row["type"] != "Cache" && row["type"] != "Data") {
		return "", errTarget
	}
	physical := filepath.Join("/mnt", pool, rel)
	actual := n.vmPath(physical)
	real, err = filepath.EvalSymlinks(actual)
	if err != nil || real != actual {
		return "", errTarget
	}
	f, err := os.Lstat(alias)
	if err != nil || !f.Mode().IsRegular() {
		return "", errTarget
	}
	p, err := os.Lstat(actual)
	if err != nil || !p.Mode().IsRegular() || f.Size() != p.Size() || !f.ModTime().Equal(p.ModTime()) {
		return "", errTarget
	}
	return physical, nil
}
