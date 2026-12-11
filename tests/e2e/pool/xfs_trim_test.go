//go:build linux && amd64 && integration

package pool_test

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

type xfsTrimMount struct {
	id, uuid string
}

func xfsTrimIdentity(t *testing.T, c poolClient) xfsTrimMount {
	t.Helper()
	const partition = "/dev/vda1"
	var st syscall.Statfs_t
	if err := syscall.Statfs(testPoolMount, &st); err != nil || st.Type != 0x58465342 {
		t.Fatalf("statfs %s: type=%#x err=%v", testPoolMount, st.Type, err)
	}
	out, _ := poolCommand(t, c.env, 0, "/bin/findmnt", "-nr", "--mountpoint", testPoolMount, "-o", "ID,TARGET,SOURCE,FSTYPE,UUID")
	fields := strings.Fields(string(out))
	if len(fields) != 5 || !slices.Equal(fields[1:4], []string{testPoolMount, partition, "xfs"}) {
		t.Fatalf("unexpected XFS mount: %q", out)
	}
	if id, err := strconv.ParseUint(fields[0], 10, 64); err != nil || id == 0 {
		t.Fatalf("unexpected XFS mount ID: %q", fields[0])
	}
	raw, _ := poolCommand(t, c.env, 0, "/sbin/blkid", "-p", "-o", "value", "-s", "UUID", partition)
	if uuid := strings.TrimSpace(string(raw)); len(uuid) != 36 || uuid != fields[4] {
		t.Fatalf("XFS superblock UUID %q differs from mount UUID %q", uuid, fields[4])
	}
	ancestry, _ := poolCommand(t, c.env, 0, "/bin/lsblk", "-snr", "-o", "KNAME,TYPE", partition)
	if !slices.Equal(strings.Fields(string(ancestry)), []string{"vda1", "part", "vda", "disk"}) {
		t.Fatalf("unexpected XFS ancestry: %q", ancestry)
	}
	return xfsTrimMount{fields[0], fields[4]}
}

// The second 512 MiB test disk is never partitioned, mounted or classified
// nonrotational in this mode. Compare its full contents and discard counters.
func xfsTrimSibling(t *testing.T) (string, trimDiskStat) {
	t.Helper()
	const sibling = "/sys/class/block/vdb"
	if trimRead(t, sibling+"/serial") != "pool-e2e-b" || trimRead(t, sibling+"/size") != "1048576" ||
		trimRead(t, sibling+"/queue/rotational") != "1" {
		t.Fatal("unexpected XFS sibling identity or rotational flag")
	}
	children, err := filepath.Glob(sibling + "/vdb*")
	if err != nil || len(children) != 0 {
		t.Fatalf("unexpected XFS sibling partitions: %v (%v)", children, err)
	}
	f, err := os.OpenFile("/dev/vdb", os.O_RDONLY|syscall.O_EXCL|syscall.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	digest := fmt.Sprintf("%x", h.Sum(nil))
	if err != nil || n != 512<<20 || digest != "9acca8e8c22201155389f65abbf6bc9723edc7384ead80503839f49dcc56d767" {
		t.Fatalf("XFS sibling differs from empty 512 MiB disk: bytes=%d sha256=%s err=%v", n, digest, err)
	}
	return digest, trimCounters(t, "vdb")
}

func testXFSTrim(t *testing.T, c poolClient, state string) {
	t.Helper()
	before := xfsTrimIdentity(t, c)
	digest, stats := xfsTrimSibling(t)
	runNativeFITRIM(t, c, state, "xfs", before.uuid, []string{"/dev/vda"})
	if after := xfsTrimIdentity(t, c); after != before {
		t.Fatalf("XFS mount identity changed: %+v -> %+v", before, after)
	}
	if afterDigest, afterStats := xfsTrimSibling(t); afterDigest != digest || afterStats != stats {
		t.Fatalf("XFS sibling changed: sha256=%s -> %s, discards=%+v -> %+v", digest, afterDigest, stats, afterStats)
	}
	t.Logf("XFS mount_id=%s fsid=%s partition=/dev/vda1 preserved; sibling=/dev/vdb sha256=%s rotational=1 discard_delta=0", before.id, before.uuid, digest)
}
