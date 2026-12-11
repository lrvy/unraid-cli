//go:build linux && amd64

package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// Reading the V3 checksum field invokes xfs_db's inode checksum verifier.
// Reopen read-only each time so we verify bytes read back from the partition.
func checkXFSRepairInode(ctx context.Context, ino uint64, links int) error {
	selector := fmt.Sprintf("inode %d", ino)
	out, err := tool(ctx, "/usr/sbin/xfs_db", "-r", "-c", selector,
		"-c", "print core.nlinkv2", "-c", "print v3.crc", fsCheckPartition)
	if err != nil {
		return err
	}
	lines := strings.Split(out, "\n")
	if len(lines) != 2 || lines[0] != fmt.Sprintf("core.nlinkv2 = %d", links) ||
		!strings.HasPrefix(lines[1], "v3.crc = ") || !strings.HasSuffix(lines[1], " (correct)") {
		return fmt.Errorf("unexpected XFS inode %d report: %q", ino, out)
	}
	fmt.Printf("XFS_REPAIR_INODE inode=%d links=%d %s\n", ino, links, lines[1])
	return nil
}

func runXFSRepair(ctx context.Context) error {
	fixture, err := prepareOfflineTarget(ctx, "xfs", false)
	if err != nil {
		return err
	}
	st := fixture.original
	if st.Ino == 0 || st.Nlink != 1 || st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Size != sampleBytes {
		return fmt.Errorf("unexpected XFS sample before offline fixture: inode=%d links=%d mode=%o size=%d", st.Ino, st.Nlink, st.Mode, st.Size)
	}
	if err := checkFSOffline(fixture.uuid, "xfs"); err != nil {
		return err
	}
	if err := checkXFSRepairInode(ctx, st.Ino, 1); err != nil {
		return err
	}
	clean, err := fsCheckDiskHash(members[0])
	if err != nil {
		return err
	}
	fmt.Printf("XFS_REPAIR_PRISTINE node=%s inode=%d bytes=%d target_sha256=%s\n", fsCheckPartition, st.Ino, diskBytes, clean)
	// The inode is structurally valid with either count. The ordinary
	// structured write regenerates its CRC and changes no directory entries.
	if _, err := tool(ctx, "/usr/sbin/xfs_db", "-x", "-c", fmt.Sprintf("inode %d", st.Ino),
		"-c", "write core.nlinkv2 2", fsCheckPartition); err != nil {
		return err
	}
	if err := checkXFSRepairInode(ctx, st.Ino, 2); err != nil {
		return err
	}
	damaged, err := fsCheckDiskHash(members[0])
	if err != nil {
		return err
	}
	if damaged == clean {
		return fmt.Errorf("setting the fixture link count left the target disk unchanged")
	}
	fmt.Printf("XFS_REPAIR_INPUT emhttp=fixture:Maintenance udev=fixture:sysfs+blkid fsid=%s node=%s inode=%d directory_entries=1 inode_links=2 target_sha256=%s sibling_blank_sha256=%s\n",
		fixture.uuid, fsCheckPartition, st.Ino, damaged, fixture.siblingHash)
	if err := os.Setenv("UNRAID_CLI_XFS_REPAIR_INO", strconv.FormatUint(st.Ino, 10)); err != nil {
		return err
	}
	if err := runPoolTest(ctx, "TestXFSRepairLiveTLS"); err != nil {
		return err
	}
	if err := checkFSOffline(fixture.uuid, "xfs"); err != nil {
		return err
	}
	repaired, err := fsCheckDiskHash(members[0])
	if err != nil || repaired == damaged {
		return fmt.Errorf("XFS target after repair: SHA-256 %q, damaged %q: %v", repaired, damaged, err)
	}
	if err := checkXFSRepairInode(ctx, st.Ino, 1); err != nil {
		return err
	}
	scan, err := tool(ctx, "/sbin/xfs_repair", "-n", fsCheckPartition)
	if err != nil {
		return err
	}
	lines := strings.Split(scan, "\n")
	for _, expected := range []string{
		"Phase 1 - find and verify superblock...",
		"Phase 7 - verify link counts...",
		"No modify flag set, skipping filesystem flush and exiting.",
	} {
		if !slices.Contains(lines, expected) {
			return fmt.Errorf("independent XFS scan missing %q: %s", expected, scan)
		}
	}
	if got, err := fsCheckDiskHash(members[0]); err != nil || got != repaired {
		return fmt.Errorf("independent XFS no-modify scan changed the target: SHA-256 %q expected %q: %v", got, repaired, err)
	}
	// This helper verifies findmnt's ro,norecovery, the UUID, sample bytes and
	// SHA-256, then unmounts and compares the complete target disk again.
	if err := verifyFSCheckSample(ctx, fixture.uuid, repaired, "xfs"); err != nil {
		return err
	}
	if got, err := fsCheckDiskHash(members[1]); err != nil || got != fixture.siblingHash {
		return fmt.Errorf("XFS sibling disk: SHA-256 %q expected %q: %v", got, fixture.siblingHash, err)
	}
	fmt.Printf("XFS_REPAIR_RESULT inode=%d links=1 independent_exit=0 target_bytes=%d target_sha256=%s sibling_bytes=%d sibling_sha256=%s\n",
		st.Ino, diskBytes, repaired, diskBytes, fixture.siblingHash)
	fmt.Println("XFS_REPAIR_VERIFIED")
	return nil
}
