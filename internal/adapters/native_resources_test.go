//go:build linux

package adapters

import (
	"syscall"
	"testing"
)

func TestParseMeminfo(t *testing.T) {
	m := parseMeminfo("MemTotal:       1024 kB\nMemFree:         256 kB\nMemAvailable:    512 kB\nBuffers:          10 kB\nCached:          100 kB\nSReclaimable:     20 kB\nSwapTotal:       200 kB\nSwapFree:         50 kB\n")
	if m.TotalBytes != 1024*1024 || m.FreeBytes != 256*1024 || m.AvailableBytes != 512*1024 {
		t.Fatalf("unexpected meminfo: %+v", m)
	}
	if m.CachedBytes != (100+20)*1024 {
		t.Fatalf("cached = %d", m.CachedBytes)
	}
	if m.UsedBytes != (1024-512)*1024 {
		t.Fatalf("used = %d", m.UsedBytes)
	}
	if m.SwapUsedBytes != (200-50)*1024 {
		t.Fatalf("swap used = %d", m.SwapUsedBytes)
	}
}

func TestParseMounts(t *testing.T) {
	got := parseMounts("/dev/sda1 /boot vfat rw 0 0\nshfs /mnt/user fuse.shfs rw 0 0\n/dev/nvme0n1p1 /mnt/disk1 xfs rw 0 0\nproc /proc proc rw 0 0\n")
	want := []string{"/boot", "/mnt/user", "/mnt/disk1"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
}

func TestDiskUsageFromStatfs(t *testing.T) {
	d := diskUsageFromStatfs("/mnt/user", syscall.Statfs_t{Bsize: 4096, Blocks: 100, Bavail: 25})
	if d.TotalBytes != 409600 || d.FreeBytes != 102400 || d.UsedBytes != 307200 || d.UsagePercent != 75 {
		t.Fatalf("unexpected usage: %+v", d)
	}
}
