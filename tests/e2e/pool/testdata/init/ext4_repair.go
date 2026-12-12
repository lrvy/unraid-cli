//go:build linux && amd64

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// The sample has just one directory entry. Use the release's filesystem
// editor to set that one inode's link count, and schedule a full check with
// tune2fs. The ordinary e2fsck preen policy can repair this discrepancy.
func prepareExt4Repair(ctx context.Context, sampleInode uint64) error {
	node := fsCheckPartition
	if _, err := tool(ctx, "/sbin/debugfs", "-w", "-R", "set_inode_field /fixture.bin links_count 2", node); err != nil {
		return err
	}
	stat, err := tool(ctx, "/sbin/debugfs", "-R", "stat /fixture.bin", node)
	if err != nil || !strings.Contains(stat, "Inode: "+strconv.FormatUint(sampleInode, 10)+" ") || !strings.Contains(stat, "Links: 2 ") {
		return fmt.Errorf("offline sample identity or link count: %s (%v)", stat, err)
	}
	if _, err := tool(ctx, "/sbin/tune2fs", "-c", "1", "-C", "2", node); err != nil {
		return err
	}
	fmt.Printf("EXT4_REPAIR_INPUT node=%s inode=%d directory_entries=1 inode_links=2 mount_count=2 maximum_mount_count=1\n", node, sampleInode)
	return nil
}

func runExt4Repair(ctx context.Context) error {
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
	sibling, err := fsCheckDiskHash(members[1])
	if err != nil {
		return err
	}
	for _, name := range []string{"crc16", "mbcache", "jbd2", "ext4"} {
		image, err := os.ReadFile("/modules/" + name + ".ko")
		if err != nil {
			return err
		}
		if err := insertModule(image); err != nil {
			return fmt.Errorf("load %s: %w", name, err)
		}
	}
	if err := partitionZFSDisk(ctx, members[0]); err != nil {
		return err
	}
	if _, err := tool(ctx, "/sbin/mke2fs", "-t", "ext4", "-L", "fscheckext4", "-E", "lazy_itable_init=0,lazy_journal_init=0", fsCheckPartition); err != nil {
		return err
	}
	if err := syscall.Mount(fsCheckPartition, mountpoint, "ext4", 0, ""); err != nil {
		return err
	}
	if err := seedSample(); err != nil {
		return err
	}
	var original syscall.Stat_t
	if err := syscall.Stat(mountpoint+"/fixture.bin", &original); err != nil {
		return err
	}
	if original.Nlink != 1 {
		return errors.New("initial sample must have exactly one link")
	}
	if err := syscall.Unmount(mountpoint, 0); err != nil {
		return err
	}
	const sysfsDevice = "/sys/fs/ext4/vda1"
	if _, err := os.Stat(sysfsDevice); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("ext4 still registered before offline fixture: %v", err)
	}
	uuid, err := probePartitionUUID(ctx, fsCheckPartition, "ext4")
	if err != nil {
		return err
	}
	if err := writeFSCheckInventory(ctx, uuid, "ext4"); err != nil {
		return err
	}
	if err := verifyFSCheckReports(ctx, uuid, "ext4"); err != nil {
		return err
	}
	if err := prepareExt4Repair(ctx, original.Ino); err != nil {
		return err
	}
	fmt.Printf("EXT4_REPAIR_OFFLINE fsid=%s emhttp=fixture:Maintenance udev=fixture:sysfs+blkid sibling_before_sha256=%s\n", uuid, sibling)
	if err := runPoolTest(ctx, "TestExt4RepairLiveTLS"); err != nil {
		return err
	}
	afterUUID, err := probePartitionUUID(ctx, fsCheckPartition, "ext4")
	if err != nil || afterUUID != uuid {
		return fmt.Errorf("filesystem UUID changed after repair: %q (%v)", afterUUID, err)
	}
	if err := syscall.Mount(fsCheckPartition, mountpoint, "ext4", syscall.MS_RDONLY|syscall.MS_NOATIME, "noload"); err != nil {
		return err
	}
	var after syscall.Stat_t
	if err := syscall.Stat(mountpoint+"/fixture.bin", &after); err != nil {
		return err
	}
	if after.Ino != original.Ino || after.Nlink != 1 || after.Mode != original.Mode {
		return fmt.Errorf("repaired sample metadata: inode=%d links=%d mode=%o", after.Ino, after.Nlink, after.Mode)
	}
	if err := readFSCheckSample(ctx, uuid, "ext4"); err != nil {
		return err
	}
	if err := syscall.Unmount(mountpoint, 0); err != nil {
		return err
	}
	siblingAfter, err := fsCheckDiskHash(members[1])
	if err != nil || siblingAfter != sibling {
		return fmt.Errorf("sibling disk SHA-256 after repair %q, expected %q: %v", siblingAfter, sibling, err)
	}
	fmt.Printf("EXT4_REPAIR_RESULT inode=%d links=%d sibling_bytes=%d sibling_after_sha256=%s\n", after.Ino, after.Nlink, diskBytes, siblingAfter)
	fmt.Println("EXT4_REPAIR_VERIFIED")
	return nil
}
