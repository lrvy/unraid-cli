//go:build linux && amd64

package main

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

func createXFSTrimPool(ctx context.Context) error {
	cmdline, err := readText("/proc/cmdline")
	args := strings.Fields(cmdline)
	if err != nil || os.Getpid() != 1 || !slices.Contains(args, marker) || !slices.Contains(args, "unraid_cli_pool_trim=1") ||
		!slices.Contains(args, "unraid_cli_pool_filesystem=xfs") {
		return fmt.Errorf("XFS TRIM requires the designated acceptance guest")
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
	m := members[0]
	if err := partitionZFSDisk(ctx, m); err != nil {
		return err
	}
	part := "/dev/" + m.node + "1"
	// Skip mkfs-time discard; the test compares foreground FITRIM with
	// kernel discard counters while the filesystem is mounted nodiscard.
	out, err := tool(ctx, "/sbin/mkfs.xfs", "-K", "-L", m.slot, part)
	if err != nil {
		return err
	}
	fmt.Printf("XFS_MKFS %s\n", out)
	uuid, err := probePartitionUUID(ctx, part, "xfs")
	if err != nil {
		return err
	}
	if !regexp.MustCompile("^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$").MatchString(uuid) {
		return fmt.Errorf("unexpected XFS UUID %q", uuid)
	}
	if err := indexPartitionUUID(ctx, part, "xfs", uuid); err != nil {
		return err
	}
	if err := syscall.Mount(part, mountpoint, "xfs", 0, "nodiscard"); err != nil {
		return fmt.Errorf("mount XFS partition: %w", err)
	}
	mnt, err := tool(ctx, "/bin/findmnt", "-nr", "--mountpoint", mountpoint, "-o", "TARGET,FSTYPE,SOURCE,UUID")
	if err != nil || !slices.Equal(strings.Fields(mnt), []string{mountpoint, "xfs", part, uuid}) {
		return fmt.Errorf("XFS mount disagrees with blkid: %q (%v)", mnt, err)
	}
	fmt.Printf("XFS_TRIM_MOUNT %s\n", mnt)
	ini := fmt.Sprintf("[%s]\ntype=Cache\nid=%s\ndevice=%s\nfsStatus=Mounted\nfsMountpoint=%s\nfsType=xfs\n", m.slot, m.serial, m.node, mountpoint)
	return os.WriteFile("/var/local/emhttp/disks.ini", []byte(ini), 0644)
}
