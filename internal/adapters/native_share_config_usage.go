package adapters

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// share_size in 7.4.1 sums the apparent size (du -sb) of the named directory
// on each disk. Walking through an opened root avoids the script's global
// result file and confines the traversal to the selected share.
func (n NativeShares) ComputeUsage(ctx context.Context, id string) (Fields, error) {
	const action = "shares.usage.compute"
	if err := authorize(ctx, action, "share:"+id); err != nil {
		return Fields{}, errors.Join(ErrNotApplied, err)
	}
	edit, err := n.planShare(ctx, action, "share:"+id, nil)
	if err != nil {
		return Fields{}, errors.Join(ErrNotApplied, err)
	}
	rows := map[string]string{}
	var total int64
	for name := range shareStores(edit.disks) {
		bytes, present, err := shareDiskUsage(ctx, filepath.Join(n.mountPath(), name), id)
		if err != nil {
			return Fields{}, err
		}
		if !present {
			continue
		}
		if bytes > math.MaxInt64-total {
			return Fields{}, errTarget
		}
		rows[name] = strconv.FormatInt(bytes, 10)
		total += bytes
	}
	if len(rows) == 0 {
		return Fields{}, errTarget
	}
	rows["disk.total"] = strconv.FormatInt(total, 10)
	return Fields{Values: rows}, nil
}

// A multi-device cache pool has one mount point for its numbered slots.
func shareStores(disks map[string]string) map[string]bool {
	result := map[string]bool{}
	for name, kind := range disks {
		switch kind {
		case "Cache:Mounted":
			name = strings.TrimRight(name, "0123456789")
		case "Data:Mounted":
		default:
			continue
		}
		if safe(name) {
			result[name] = true
		}
	}
	return result
}

func shareDiskUsage(ctx context.Context, disk, id string) (int64, bool, error) {
	base, err := os.OpenRoot(disk)
	if err != nil {
		return 0, false, err
	}
	defer base.Close()
	dir, err := base.Lstat(id)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if !dir.IsDir() {
		return 0, false, errTarget
	}
	root, err := base.OpenRoot(id)
	if err != nil {
		return 0, false, err
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(info, dir) {
		return 0, false, errTarget
	}
	var total int64
	seen := map[[2]uint64]bool{}
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if d.IsDir() != info.IsDir() {
			return errTarget
		}
		// Unraid 7.4.1's du -sb counts apparent bytes only for regular
		// files and symbolic links. Directory entry storage is excluded.
		if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return nil
		}
		stat := info.Sys().(*syscall.Stat_t)
		if stat.Nlink > 1 {
			key := [2]uint64{uint64(stat.Dev), uint64(stat.Ino)}
			if seen[key] {
				return nil
			}
			seen[key] = true
		}
		if info.Size() < 0 || info.Size() > math.MaxInt64-total {
			return errTarget
		}
		total += info.Size()
		return nil
	})
	return total, true, err
}
