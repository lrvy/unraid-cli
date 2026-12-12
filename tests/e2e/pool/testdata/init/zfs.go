//go:build linux && amd64

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const zpoolBin = "/usr/sbin/zpool"
const zfsBin = "/usr/sbin/zfs"
const zfsSelector = "unraid_cli_pool_filesystem=zfs"

func awaitZFSNode(ctx context.Context, path string, mode os.FileMode) error {
	timer := time.NewTicker(50 * time.Millisecond)
	defer timer.Stop()
	timeout, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		st, err := os.Lstat(path)
		if err == nil {
			if st.Mode().Type() != mode {
				return fmt.Errorf("unexpected node type for %s: %s", path, st.Mode())
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-timeout.Done():
			return fmt.Errorf("waiting for %s: %w", path, timeout.Err())
		case <-timer.C:
		}
	}
}

func insertModule(image []byte) error {
	if len(image) == 0 {
		return errors.New("empty kernel module")
	}
	var options [1]byte
	_, _, errno := syscall.Syscall(syscall.SYS_INIT_MODULE, uintptr(unsafe.Pointer(&image[0])), uintptr(len(image)), uintptr(unsafe.Pointer(&options[0])))
	runtime.KeepAlive(image)
	if errno != 0 {
		return errno
	}
	return nil
}

func loadZFSModules(ctx context.Context) error {
	for _, mod := range []struct{ name, sha string }{
		{"spl", "57904f255423556dd88369d2aee7a6e67119dc471041b220b792c399583da50a"},
		{"zfs", "a22ee4edbebaebc776804ef6a14262a15b792b9c56dda3edac52f7ad348d59f9"},
	} {
		image, err := os.ReadFile("/modules/" + mod.name + ".ko")
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", sha256.Sum256(image)) != mod.sha {
			return fmt.Errorf("wrong Unraid 7.4.1 %s module", mod.name)
		}
		if err := insertModule(image); err != nil {
			return fmt.Errorf("load %s: %w", mod.name, err)
		}
	}
	return awaitZFSNode(ctx, "/dev/zfs", os.ModeDevice|os.ModeCharDevice)
}

// Use explicit Linux partitions so libzfs never needs whole-disk relabeling
// or /dev/disk/by-id links. Keep one MiB free at each end of the 512 MiB disk.
func partitionZFSDisk(ctx context.Context, m member) error {
	path := "/dev/" + m.node
	logical, err := readText("/sys/class/block/" + m.node + "/queue/logical_block_size")
	if err != nil || logical != "512" {
		return fmt.Errorf("%s logical sector size %q: %v", path, logical, err)
	}
	const first = 2048
	const count = diskBytes/512 - 2*first
	cmd := exec.CommandContext(ctx, "/sbin/sfdisk", "--wipe", "never", "--wipe-partitions", "never", path)
	cmd.Stdin = strings.NewReader(fmt.Sprintf("label: dos\nunit: sectors\n\nstart=%d, size=%d, type=83\n", first, count))
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("partition %s: %w: %s", path, err, out)
	}
	if err := awaitZFSNode(ctx, path+"1", os.ModeDevice); err != nil {
		return err
	}
	base := "/sys/class/block/" + m.node + "1/"
	for attr, want := range map[string]string{"partition": "1", "start": strconv.Itoa(first), "size": strconv.Itoa(count)} {
		got, err := readText(base + attr)
		if err != nil || got != want {
			return fmt.Errorf("%s1/%s: expected %s, got %q: %v", path, attr, want, got, err)
		}
	}
	kname, err := tool(ctx, "/bin/lsblk", "-s", "-n", "-r", "-o", "KNAME", path+"1")
	if err != nil || !slices.Equal(strings.Fields(kname), []string{m.node + "1", m.node}) {
		return fmt.Errorf("partition ancestry %s1: %q (%v)", path, kname, err)
	}
	fmt.Printf("POOL_PARTITION member=%s serial=%s partition=%s1 start=%d sectors=%d\n", m.node, m.serial, path, first, count)
	return nil
}

func verifyZFSFixture(ctx context.Context) error {
	mnt, err := tool(ctx, "/bin/findmnt", "--mountpoint", mountpoint, "-n", "-r", "-o", "TARGET,FSTYPE,SOURCE")
	if err != nil || !slices.Equal(strings.Fields(mnt), []string{mountpoint, "zfs", "pooltest"}) {
		return fmt.Errorf("ZFS native mount: %q (%v)", mnt, err)
	}
	mounted, err := tool(ctx, zfsBin, "get", "-H", "-o", "value", "mounted", "pooltest")
	if err != nil || mounted != "yes" {
		return fmt.Errorf("ZFS root dataset mounted=%q: %v", mounted, err)
	}
	guid, err := tool(ctx, zpoolBin, "get", "-Hp", "-o", "value", "guid", "pooltest")
	n, parseErr := strconv.ParseUint(guid, 10, 64)
	if err != nil || parseErr != nil || n == 0 {
		return fmt.Errorf("invalid pool GUID %q: %v, %v", guid, err, parseErr)
	}
	status, err := tool(ctx, zpoolBin, "status", "-LP", "pooltest")
	if err != nil {
		return err
	}
	var leaves []string
	mirror := false
	for _, line := range strings.Split(status, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if fields[0] == "mirror-0" {
			mirror = fields[1] == "ONLINE"
		}
		if strings.HasPrefix(fields[0], "/dev/") {
			if fields[1] != "ONLINE" {
				return fmt.Errorf("offline ZFS member: %s", line)
			}
			leaves = append(leaves, fields[0])
		}
	}
	slices.Sort(leaves)
	if !mirror || !slices.Equal(leaves, []string{"/dev/vda1", "/dev/vdb1"}) {
		return fmt.Errorf("unexpected ZFS mirror: %s", status)
	}
	if !strings.Contains(status, "Enable all features using 'zpool upgrade'") {
		return fmt.Errorf("missing native upgrade advisory: %s", status)
	}
	properties, err := tool(ctx, zpoolBin, "get", "-Hp", "-o", "property,value", "all", "pooltest")
	if err != nil {
		return err
	}
	disabled := 0
	async := false
	for _, line := range strings.Split(properties, "\n") {
		prop, val, ok := strings.Cut(line, "\t")
		if !ok || !strings.HasPrefix(prop, "feature@") {
			continue
		}
		if prop == "feature@async_destroy" && (val == "enabled" || val == "active") {
			async = true
		}
		if val == "disabled" {
			disabled++
		}
	}
	if !async || disabled == 0 {
		return fmt.Errorf("ZFS feature baseline invalid: async_destroy=%t, disabled=%d", async, disabled)
	}
	fmt.Printf("POOL_NATIVE_ZFS guid=%s mount=%s members=%v disabled=%d\n%s\n", guid, mountpoint, leaves, disabled, status)
	return nil
}

// Called in place of createPool by the pool guest only on the explicit ZFS
// selector. run() still creates and checks its common fixture.bin afterwards.
func createZFSPool(ctx context.Context) error {
	cmdline, err := readText("/proc/cmdline")
	args := strings.Fields(cmdline)
	if err != nil || os.Getpid() != 1 || !slices.Contains(args, marker) || !slices.Contains(args, zfsSelector) {
		return errors.New("requires opted-in pool ZFS guest PID 1")
	}
	for _, arg := range args {
		if strings.HasPrefix(arg, "unraid_cli_pool_filesystem=") && arg != zfsSelector {
			return errors.New("conflicting pool filesystem selectors")
		}
	}
	release, err := readText("/proc/sys/kernel/osrelease")
	if err != nil || release != "6.18.64-Unraid" {
		return fmt.Errorf("unexpected guest kernel %q: %v", release, err)
	}
	for _, m := range members {
		if err := awaitZFSNode(ctx, "/dev/"+m.node, os.ModeDevice); err != nil {
			return err
		}
	}
	if err := checkInventory(); err != nil {
		return err
	}
	for _, m := range members {
		if err := checkBlankDisk(m); err != nil {
			return err
		}
		fmt.Printf("POOL_BLANK node=%s serial=%s bytes=%d\n", m.node, m.serial, diskBytes)
	}
	if err := loadZFSModules(ctx); err != nil {
		return err
	}
	for _, m := range members {
		if err := partitionZFSDisk(ctx, m); err != nil {
			return err
		}
	}
	if _, err := tool(ctx, zpoolBin, "create", "-d", "-o", "feature@async_destroy=enabled", "-o", "cachefile=none", "-m", mountpoint, "pooltest", "mirror", "/dev/vda1", "/dev/vdb1"); err != nil {
		return err
	}
	if err := verifyZFSFixture(ctx); err != nil {
		return err
	}
	var ini strings.Builder
	for i, m := range members {
		fmt.Fprintf(&ini, "[%s]\ntype=Cache\nid=%s\ndevice=%s\n", m.slot, m.serial, m.node)
		if i == 0 {
			fmt.Fprintf(&ini, "fsStatus=Mounted\nfsMountpoint=%s\nfsType=zfs\n", mountpoint)
		}
	}
	return os.WriteFile(filepath.Join("/var/local/emhttp", "disks.ini"), []byte(ini.String()), 0644)
}
