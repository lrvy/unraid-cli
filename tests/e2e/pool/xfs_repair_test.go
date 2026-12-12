//go:build linux && amd64 && integration

package pool_test

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestXFSRepairLiveTLS(t *testing.T) {
	requireOfflineCheckGuest(t, "xfs-repair")
	testOfflineRepair(t, "xfs", "1", "4")
}

func verifyXFSRepairLog(t *testing.T, log []byte, mode, exit string) {
	t.Helper()
	// PID 1 obtained this inode through stat on the mounted sample before
	// unmounting it and introducing the single offline link-count error.
	inode, err := strconv.ParseUint(os.Getenv("UNRAID_CLI_XFS_REPAIR_INO"), 10, 64)
	if err != nil || inode == 0 {
		t.Fatalf("missing XFS sample inode from the fixture: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(log)), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	pending := fmt.Sprintf("would have reset inode %d nlinks from 2 to 1", inode)
	applied := fmt.Sprintf("resetting inode %d nlinks from 2 to 1", inode)
	readOnly := slices.Contains(lines, "Phase 7 - verify link counts...") &&
		slices.Contains(lines, "No modify flag set, skipping filesystem flush and exiting.")
	writes := slices.Contains(lines, "Phase 7 - verify and correct link counts...")
	if !slices.Contains(lines, "Phase 1 - find and verify superblock...") ||
		readOnly != (mode == "check") || writes != (mode == "repair") ||
		slices.Contains(lines, pending) != (exit == "1") || slices.Contains(lines, applied) != (exit == "4") {
		t.Fatalf("unexpected xfs_repair %s phase or link count for inode %d (exit %s):\n%s", mode, inode, exit, log)
	}
}
