//go:build linux && amd64

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const fsCheckPartition = "/dev/vda1"

// An exclusive read of a whole virtio disk also fails while a partition is
// claimed by a filesystem. Hash every byte, including the partition table.
func fsCheckDiskHash(m member) (string, error) {
	path := "/dev/" + m.node
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_EXCL|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil || n != diskBytes {
		return "", fmt.Errorf("hash %s: %d bytes (%v)", path, n, err)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// A Btrfs mount can have an anonymous major:minor in mountinfo. Check its
// superblock UUID in sysfs as well as the mount source and test mountpoint.
func checkFSOffline(uuid, fs string) error {
	if fs == "btrfs" {
		if _, err := os.Stat("/sys/fs/btrfs/" + uuid); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("Btrfs %s still registered as mounted: %v", uuid, err)
		}
	}
	devNo, err := readText("/sys/class/block/vda1/dev")
	if err != nil || devNo == "" {
		return fmt.Errorf("partition device number: %q (%v)", devNo, err)
	}
	mounts, err := readText("/proc/self/mountinfo")
	if err != nil || mounts == "" {
		return fmt.Errorf("cannot read live mountinfo: %v", err)
	}
	for _, row := range strings.Split(mounts, "\n") {
		f := strings.Fields(row)
		if len(f) < 10 || f[2] == devNo || f[4] == mountpoint || slices.Contains(f, fsCheckPartition) {
			return fmt.Errorf("unexpected mountinfo before offline check: %s", row)
		}
	}
	return nil
}

// emhttp and udevd do not run in this guest. Build their inventory inputs
// from the two checked kernel serials and the partition's probed superblock.
func writeFSCheckInventory(ctx context.Context, uuid, fs string) error {
	for _, dir := range []string{"/run/udev/data", "/dev/disk/by-id", "/var/lib/check", "/boot/config", "/var/local/emhttp"} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	if err := os.Symlink("plugins/dynamix", "/usr/local/emhttp/webGui"); err != nil {
		return err
	}
	var disks strings.Builder
	for i, m := range members {
		serial, err := readText("/sys/class/block/" + m.node + "/serial")
		if err != nil || serial != m.serial {
			return fmt.Errorf("lost kernel serial on %s: %q (%v)", m.node, serial, err)
		}
		dev, err := readText("/sys/class/block/" + m.node + "/dev")
		if err != nil {
			return err
		}
		idPath := "disk/by-id/virtio-" + serial
		if err := os.Symlink("../../"+m.node, "/dev/"+idPath); err != nil {
			return err
		}
		if err := os.WriteFile("/run/udev/data/b"+dev, []byte("S:"+idPath+"\nE:ID_SERIAL="+serial+"\n"), 0644); err != nil {
			return err
		}
		fmt.Fprintf(&disks, "[%s]\nname=%s\ntype=Cache\nid=%s\ndevice=%s\nstatus=DISK_OK\n", m.slot, m.slot, serial, m.node)
		if i == 0 {
			fmt.Fprintf(&disks, "idSb=%s\ndeviceSb=%s1\nfsType=%s\nfsStatus=Unmounted\n", serial, m.node, fs)
		}
	}
	if err := indexPartitionUUID(ctx, fsCheckPartition, fs, uuid); err != nil {
		return err
	}
	if err := os.WriteFile("/var/local/emhttp/disks.ini", []byte(disks.String()), 0644); err != nil {
		return err
	}
	return os.WriteFile("/var/local/emhttp/var.ini", []byte("fsState=Started\nmdState=STARTED\nstartMode=Maintenance\n"), 0644)
}

// udevd is absent. Index the stock blkid export for the checked partition
// so that findmnt and lsblk can resolve its filesystem UUID.
func indexPartitionUUID(ctx context.Context, partition, fs, uuid string) error {
	exported, err := tool(ctx, "/sbin/blkid", "-p", "-o", "udev", partition)
	if err != nil {
		return err
	}
	var database strings.Builder
	fmt.Fprintf(&database, "S:disk/by-uuid/%s\n", uuid)
	props := make(map[string]string)
	for line := range strings.SplitSeq(exported, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || !strings.HasPrefix(key, "ID_") {
			return fmt.Errorf("unexpected blkid udev property %q", line)
		}
		props[key] = value
		fmt.Fprintf(&database, "E:%s\n", line)
	}
	if props["ID_FS_UUID"] != uuid || props["ID_FS_TYPE"] != fs || props["ID_FS_USAGE"] != "filesystem" {
		return fmt.Errorf("blkid udev export disagrees with direct filesystem probe: %q", exported)
	}
	if encoded, ok := props["ID_FS_UUID_ENC"]; ok {
		if encoded != uuid {
			return fmt.Errorf("unexpected blkid encoded UUID: %q", encoded)
		}
	} else {
		// Hex digits and hyphens are unchanged by udev string escaping.
		if strings.Trim(uuid, "0123456789abcdefABCDEF-") != "" {
			return fmt.Errorf("cannot encode unexpected filesystem UUID %q", uuid)
		}
		fmt.Fprintf(&database, "E:ID_FS_UUID_ENC=%s\n", uuid)
	}
	for _, dir := range []string{"/run/udev/data", "/dev/disk/by-uuid"} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	name := filepath.Base(partition)
	partDev, err := readText("/sys/class/block/" + name + "/dev")
	if err != nil {
		return err
	}
	if err := os.Symlink("../../"+name, "/dev/disk/by-uuid/"+uuid); err != nil {
		return err
	}
	return os.WriteFile("/run/udev/data/b"+partDev, []byte(database.String()), 0644)
}

func probePartitionUUID(ctx context.Context, partition, expectedType string) (string, error) {
	fs, err := tool(ctx, "/sbin/blkid", "-p", "-s", "TYPE", "-o", "value", partition)
	if err != nil || fs != expectedType {
		return "", fmt.Errorf("probe type: %q (%v)", fs, err)
	}
	uuid, err := tool(ctx, "/sbin/blkid", "-p", "-s", "UUID", "-o", "value", partition)
	if err != nil || len(uuid) != 36 || strings.ContainsAny(uuid, "/.\n") {
		return "", fmt.Errorf("probe filesystem UUID: %q (%v)", uuid, err)
	}
	return uuid, nil
}

// Observe the same native reports the adapter will consume. Compare the
// partition's reported properties to the separately probed superblock.
func verifyFSCheckReports(ctx context.Context, uuid, fs string) error {
	raw, err := tool(ctx, "/bin/lsblk", "--json", "--paths", "--output", "NAME,PKNAME,MAJ:MIN,FSTYPE,UUID,MOUNTPOINTS", fsCheckPartition)
	if err != nil {
		return err
	}
	fmt.Printf("FSCHECK_LSBLK %s\n", raw)
	var devices struct {
		Nodes []struct {
			Name, PKName, FSType, UUID string
			DevNo                      string    `json:"maj:min"`
			Mounts                     []*string `json:"mountpoints"`
		} `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(raw), &devices); err != nil {
		return err
	}
	sysDev, err := readText("/sys/class/block/vda1/dev")
	if err != nil || len(devices.Nodes) != 1 {
		return fmt.Errorf("unexpected partition report: %v", err)
	}
	node := devices.Nodes[0]
	if node.Name != fsCheckPartition || node.PKName != "/dev/vda" || node.FSType != fs || node.UUID != uuid || node.DevNo != sysDev || node.Mounts == nil {
		return fmt.Errorf("partition report disagrees with sysfs or superblock")
	}
	for _, mount := range node.Mounts {
		if mount != nil && *mount != "" {
			return fmt.Errorf("lsblk reports an active mount %s", *mount)
		}
	}
	if fs == "xfs" || fs == "ext4" {
		return nil // blkid probed the superblock and lsblk confirmed the partition identity.
	}
	show, err := tool(ctx, "/sbin/btrfs", "filesystem", "show", "--raw", fsCheckPartition)
	if err != nil {
		return err
	}
	fmt.Printf("FSCHECK_BTRFS_SHOW %s\n", show)
	if !strings.Contains(show, "uuid: "+uuid) || !strings.Contains(show, "Total devices 1 ") || !strings.Contains(show, "path "+fsCheckPartition) {
		return errors.New("Btrfs report disagrees with single-device filesystem")
	}
	return nil
}

func verifyFSCheckSample(ctx context.Context, uuid, before, fs string) error {
	const flags = syscall.MS_RDONLY | syscall.MS_NOATIME
	options := "rescue=nologreplay"
	if fs == "xfs" {
		options = "norecovery"
	}
	err := syscall.Mount(fsCheckPartition, mountpoint, fs, flags, options)
	if fs == "btrfs" && errors.Is(err, syscall.EINVAL) {
		// A cleanly unmounted fixture can also be read with VFS read-only
		// flags alone. Check all disk bytes after unmount in either case.
		options = ""
		err = syscall.Mount(fsCheckPartition, mountpoint, "btrfs", flags, options)
	}
	if err != nil {
		return fmt.Errorf("mount checked %s read-only: %w", fs, err)
	}
	sampleErr := readFSCheckSample(ctx, uuid, fs)
	if err := syscall.Unmount(mountpoint, 0); err != nil {
		return errors.Join(sampleErr, fmt.Errorf("unmount checked %s: %w", fs, err))
	}
	if sampleErr != nil {
		return sampleErr
	}
	if err := checkFSOffline(uuid, fs); err != nil {
		return err
	}
	after, err := fsCheckDiskHash(members[0])
	if err != nil || after != before {
		return fmt.Errorf("disk after read-only remount: SHA-256 %q expected %q: %v", after, before, err)
	}
	fmt.Printf("FSCHECK_POST_UNMOUNT node=%s options=%q bytes=%d sha256=%s\n", members[0].node, options, diskBytes, after)
	return nil
}

func readFSCheckSample(ctx context.Context, uuid, fs string) error {
	opts, err := tool(ctx, "/bin/findmnt", "--mountpoint", mountpoint, "--noheadings", "--output", "VFS-OPTIONS")
	if err != nil || !slices.Contains(strings.Split(opts, ","), "ro") {
		return fmt.Errorf("verify read-only mount: %q (%v)", opts, err)
	}
	if fs == "xfs" {
		out, err := tool(ctx, "/bin/findmnt", "--mountpoint", mountpoint, "--noheadings", "--output", "SOURCE,FSTYPE,FS-OPTIONS")
		fields := strings.Fields(out)
		if err != nil || len(fields) != 3 || fields[0] != fsCheckPartition || fields[1] != fs || !slices.Contains(strings.Split(fields[2], ","), "norecovery") {
			return fmt.Errorf("unexpected XFS read-only recovery options: %q (%v)", out, err)
		}
		mountedUUID, err := probePartitionUUID(ctx, fsCheckPartition, fs)
		if err != nil || mountedUUID != uuid {
			return fmt.Errorf("XFS mounted-device UUID %q, expected %q: %v", mountedUUID, uuid, err)
		}
	} else if fs == "ext4" {
		if _, err := os.Stat("/sys/fs/ext4/vda1"); err != nil {
			return fmt.Errorf("verify mounted ext4 device: %w", err)
		}
	} else if _, err := os.Stat("/sys/fs/btrfs/" + uuid); err != nil {
		return fmt.Errorf("verify mounted filesystem UUID: %w", err)
	}
	f, err := os.Open(filepath.Join(mountpoint, "fixture.bin"))
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	digest := fmt.Sprintf("%x", h.Sum(nil))
	if err != nil || n != sampleBytes || digest != sampleDigest {
		return fmt.Errorf("checked sample %d bytes SHA-256 %s: %v", n, digest, err)
	}
	fmt.Printf("FSCHECK_READONLY_REMOUNT fsid=%s sample_bytes=%d sample_sha256=%s\n", uuid, n, digest)
	return nil
}

func runFSCheck(ctx context.Context) error {
	return runOfflineFSCheck(ctx, "btrfs", "TestFSCheckLiveTLS")
}

func runXFSCheck(ctx context.Context) error {
	return runOfflineFSCheck(ctx, "xfs", "TestXFSCheckLiveTLS")
}

type offlineTarget struct {
	uuid, siblingHash string
	original          syscall.Stat_t
}

func prepareOfflineTarget(ctx context.Context, fs string, cancelCheck bool) (offlineTarget, error) {
	var fixture offlineTarget
	for _, m := range members {
		if err := awaitZFSNode(ctx, "/dev/"+m.node, os.ModeDevice); err != nil {
			return fixture, err
		}
	}
	if err := checkInventory(); err != nil {
		return fixture, err
	}
	for _, m := range members {
		if err := checkBlankDisk(m); err != nil {
			return fixture, err
		}
		fmt.Printf("POOL_BLANK node=%s serial=%s bytes=%d\n", m.node, m.serial, diskBytes)
	}
	var err error
	fixture.siblingHash, err = fsCheckDiskHash(members[1])
	if err != nil {
		return fixture, err
	}
	if err := partitionZFSDisk(ctx, members[0]); err != nil {
		return fixture, err
	}
	switch fs {
	case "xfs":
		_, err = tool(ctx, "/sbin/mkfs.xfs", "-L", "fscheck", fsCheckPartition)
	case "btrfs":
		_, err = tool(ctx, "/sbin/mkfs.btrfs", "-L", "fscheck", "-d", "single", "-m", "single", fsCheckPartition)
	default:
		return fixture, fmt.Errorf("unexpected offline filesystem %q", fs)
	}
	if err != nil {
		return fixture, err
	}
	if err := syscall.Mount(fsCheckPartition, mountpoint, fs, 0, ""); err != nil {
		return fixture, err
	}
	if err := seedSample(); err != nil {
		return fixture, err
	}
	if err := syscall.Stat(mountpoint+"/fixture.bin", &fixture.original); err != nil {
		return fixture, err
	}
	if fixture.original.Nlink != 1 {
		return fixture, fmt.Errorf("sample has %d links before check", fixture.original.Nlink)
	}
	if cancelCheck {
		if err := seedFSCheckMetadata(); err != nil {
			return fixture, err
		}
	}
	if err := syscall.Unmount(mountpoint, 0); err != nil {
		return fixture, err
	}
	uuid, err := probePartitionUUID(ctx, fsCheckPartition, fs)
	if err != nil {
		return fixture, err
	}
	if err := checkFSOffline(uuid, fs); err != nil {
		return fixture, err
	}
	if err := writeFSCheckInventory(ctx, uuid, fs); err != nil {
		return fixture, err
	}
	if err := verifyFSCheckReports(ctx, uuid, fs); err != nil {
		return fixture, err
	}
	fixture.uuid = uuid
	return fixture, nil
}

func runOfflineFSCheck(ctx context.Context, fs, testName string) error {
	cmdline, err := readText("/proc/cmdline")
	if err != nil {
		return err
	}
	cancelCheck := slices.Contains(strings.Fields(cmdline), "unraid_cli_fscheck_cancel=1")
	fixture, err := prepareOfflineTarget(ctx, fs, cancelCheck)
	if err != nil {
		return err
	}
	uuid, pristine := fixture.uuid, fixture.siblingHash
	before, err := fsCheckDiskHash(members[0])
	if err != nil {
		return err
	}
	fmt.Printf("FSCHECK_OFFLINE emhttp=fixture:Maintenance udev=fixture:sysfs+blkid fsid=%s node=%s unmounted=true target_sha256=%s sibling_blank_sha256=%s\n", uuid, fsCheckPartition, before, pristine)
	if err := runPoolTest(ctx, testName); err != nil {
		return err
	}
	if cancelCheck {
		if err := runPoolTest(ctx, "TestFSCheckCancelLiveTLS"); err != nil {
			return err
		}
	}
	afterUUID, err := probePartitionUUID(ctx, fsCheckPartition, fs)
	if err != nil || afterUUID != uuid {
		return fmt.Errorf("fsid after check: %q expected %q: %v", afterUUID, uuid, err)
	}
	if err := checkFSOffline(uuid, fs); err != nil {
		return err
	}
	for i, want := range []string{before, pristine} {
		m := members[i]
		got, err := fsCheckDiskHash(m)
		if err != nil || got != want {
			return fmt.Errorf("disk %s after check: SHA-256 %q expected %q: %v", m.node, got, want, err)
		}
		fmt.Printf("FSCHECK_DEVICE_UNCHANGED node=%s bytes=%d sha256=%s\n", m.node, diskBytes, got)
	}
	return verifyFSCheckSample(ctx, uuid, before, fs)
}
