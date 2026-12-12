//go:build linux

package adapters

import (
	"context"
	"math"
	"strings"
	"syscall"
)

// Usage reports filesystem size/used/free for the array, user, docker and
// flash mounts. The agent only exposes byte counts, never file contents.
func (n NativeStorage) Usage(context.Context) (List[DiskUsage], error) {
	out := List[DiskUsage]{Items: []DiskUsage{}}
	b, err := file("/proc/mounts")
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for _, mount := range parseMounts(b) {
		if seen[mount] {
			continue
		}
		seen[mount] = true
		var st syscall.Statfs_t
		if syscall.Statfs(mount, &st) != nil {
			continue
		}
		out.Items = append(out.Items, diskUsageFromStatfs(mount, st))
	}
	return out, nil
}

func parseMounts(b string) []string {
	var out []string
	for _, line := range strings.Split(b, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		m := strings.ReplaceAll(f[1], `\040`, " ")
		if m == "/boot" || m == "/var/lib/docker" || strings.HasPrefix(m, "/mnt/") {
			out = append(out, m)
		}
	}
	return out
}

func diskUsageFromStatfs(mount string, st syscall.Statfs_t) DiskUsage {
	bs := uint64(st.Bsize)
	total := st.Blocks * bs
	free := st.Bavail * bs
	var used uint64
	if total > free {
		used = total - free
	}
	d := DiskUsage{Mount: mount, TotalBytes: total, UsedBytes: used, FreeBytes: free}
	if total > 0 {
		d.UsagePercent = math.Round(float64(used)/float64(total)*1000) / 10
	}
	return d
}
