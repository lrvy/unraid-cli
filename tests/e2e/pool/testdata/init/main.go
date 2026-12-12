//go:build linux && amd64

// PID 1 in a diskless initramfs with exactly two disposable virtio data disks.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	marker       = "unraid_cli_pool_acceptance=1"
	mountpoint   = "/mnt/pooltest"
	diskBytes    = 512 << 20
	sampleBytes  = 32 << 20
	sampleDigest = "05a3e1bf86d056fdb6a7ec5092b425199e9aa5bc498441b2144bf8cbdf6561b1"
)

type member struct{ slot, node, serial string }

var members = []member{{"pooltest", "vda", "pool-e2e-a"}, {"pooltest2", "vdb", "pool-e2e-b"}}

func readText(path string) (string, error) {
	b, err := os.ReadFile(path)
	return strings.TrimSpace(string(b)), err
}

func mountFS(kind, path, opts string) error {
	if err := os.MkdirAll(path, 0755); err != nil {
		return err
	}
	if err := syscall.Mount(kind, path, kind, 0, opts); err != nil {
		return fmt.Errorf("mount %s: %w", path, err)
	}
	return nil
}

func enableLoopback() error {
	entries, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return err
	}
	// The release kernel creates tunl0 even when QEMU has no network device.
	for _, entry := range entries {
		if entry.Name() == "lo" {
			continue
		}
		path := filepath.Join("/sys/class/net", entry.Name())
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || !strings.HasPrefix(resolved, "/sys/devices/virtual/net/") {
			return fmt.Errorf("unexpected guest network device %s", entry.Name())
		}
		raw, err := readText(filepath.Join(path, "flags"))
		flags, parseErr := strconv.ParseUint(raw, 0, 32)
		if err != nil || parseErr != nil || flags&syscall.IFF_UP != 0 {
			return fmt.Errorf("unexpected active guest network interface %s", entry.Name())
		}
	}
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var ifreq [40]byte
	copy(ifreq[:], "lo")
	for _, op := range []uintptr{syscall.SIOCGIFFLAGS, syscall.SIOCSIFFLAGS} {
		if op == syscall.SIOCSIFFLAGS {
			ifreq[16] |= syscall.IFF_UP
		}
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), op, uintptr(unsafe.Pointer(&ifreq[0]))); e != 0 {
			return e
		}
	}
	return nil
}

func setup() error {
	for _, m := range [][3]string{
		{"devtmpfs", "/dev", ""}, {"sysfs", "/sys", ""},
		{"tmpfs", "/tmp", "mode=1777"}, {"tmpfs", "/run", "mode=0755"},
	} {
		if err := mountFS(m[0], m[1], m[2]); err != nil {
			return err
		}
	}
	for _, dir := range []string{"/etc", "/root", "/var/lib/btrfs", "/var/local/emhttp", mountpoint} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	for key, value := range map[string]string{
		"PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME": "/root", "TMPDIR": "/tmp", "LC_ALL": "C", "GOMAXPROCS": "2", "UNRAID_CLI_POOL_E2E": "1",
	} {
		if err := os.Setenv(key, value); err != nil {
			return err
		}
	}
	for path, target := range map[string]string{"/etc/mtab": "/proc/self/mounts", "/var/run": "/run"} {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			if err := os.Symlink(target, path); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	return enableLoopback()
}

// All hardware-bearing leaf disks must be the two configured virtio disks.
// Allow only empty loop devices and the kernel's built-in RAM disks alongside them.
func checkInventory() error {
	entries, err := os.ReadDir("/sys/class/block")
	if err != nil {
		return err
	}
	actual := map[string]bool{}
	for _, ent := range entries {
		name := ent.Name()
		path, err := filepath.EvalSymlinks("/sys/class/block/" + name)
		if err != nil {
			return err
		}
		switch {
		case strings.HasPrefix(path, "/sys/devices/virtual/block/") && strings.HasPrefix(name, "ram"):
			continue
		case strings.HasPrefix(path, "/sys/devices/virtual/block/") && (strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "zram")):
			size, err := readText(filepath.Join(path, "size"))
			if err != nil || size != "0" {
				return fmt.Errorf("unexpected active virtual block device %s", name)
			}
		case name == "vda" || name == "vdb":
			actual[name] = true
		default:
			return fmt.Errorf("unexpected block device or partition %s", name)
		}
	}
	if len(actual) != 2 {
		return fmt.Errorf("missing configured virtio disks: %v", actual)
	}
	return nil
}

// Check the full contents through a read-only exclusive device open. The
// sysfs major:minor link must resolve to the same device as the devtmpfs node.
func checkBlankDisk(m member) error {
	base := "/sys/class/block/" + m.node
	driver, err := filepath.EvalSymlinks(base + "/device/driver")
	if err != nil || filepath.Base(driver) != "virtio_blk" {
		return fmt.Errorf("%s driver %q: %v", m.node, driver, err)
	}
	for attr, want := range map[string]string{"serial": m.serial, "size": "1048576", "ro": "0"} {
		got, err := readText(base + "/" + attr)
		if err != nil || got != want {
			return fmt.Errorf("%s %s=%q, expected %q: %v", m.node, attr, got, want, err)
		}
	}
	for _, attr := range []string{"holders", "slaves"} {
		ents, err := os.ReadDir(base + "/" + attr)
		if err != nil || len(ents) != 0 {
			return fmt.Errorf("%s %s must be empty: %v %v", m.node, attr, ents, err)
		}
	}
	node := "/dev/" + m.node
	f, err := os.OpenFile(node, os.O_RDONLY|syscall.O_EXCL|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("exclusive read %s: %w", node, err)
	}
	defer f.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFBLK {
		return fmt.Errorf("%s is not a block device", node)
	}
	major := (st.Rdev>>8)&0xfff | (st.Rdev>>32)&0xfffff000
	minor := st.Rdev&0xff | (st.Rdev>>12)&0xffffff00
	dev := fmt.Sprintf("%d:%d", major, minor)
	sysDev, err := readText(base + "/dev")
	if err != nil || dev != sysDev {
		return fmt.Errorf("%s vs sysfs device %q: %v", dev, sysDev, err)
	}
	mounts, err := readText("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(mounts, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 || fields[2] == dev || slices.Contains(fields, node) {
			return fmt.Errorf("invalid mount row or device already mounted: %s", line)
		}
	}
	buf, zero := make([]byte, 1<<20), make([]byte, 1<<20)
	for off := 0; off < diskBytes; off += len(buf) {
		if _, err := io.ReadFull(f, buf); err != nil {
			return fmt.Errorf("read blank %s at %d: %w", node, off, err)
		}
		if !bytes.Equal(buf, zero) {
			return fmt.Errorf("refusing nonblank %s at MiB %d", node, off>>20)
		}
	}
	if n, err := f.Read(buf[:1]); n != 0 || err != io.EOF {
		return fmt.Errorf("%s has unexpected length", node)
	}
	return nil
}

func tool(ctx context.Context, program string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, program, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s %v: %w: %s", program, args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func createPool(ctx context.Context, trim bool) error {
	deadline := time.Now().Add(15 * time.Second)
	for _, m := range members {
		for {
			if _, err := os.Stat("/dev/" + m.node); err == nil {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("missing /dev/%s", m.node)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if err := checkInventory(); err != nil {
		return err
	}
	for _, m := range members {
		if err := checkBlankDisk(m); err != nil {
			return err
		}
		kname, err := tool(ctx, "/bin/lsblk", "-s", "-n", "-r", "-o", "KNAME", "/dev/"+m.node)
		if err != nil || kname != m.node {
			return fmt.Errorf("lsblk for %s: %q (%v)", m.node, kname, err)
		}
		fmt.Printf("POOL_BLANK node=%s serial=%s bytes=%d\n", m.node, m.serial, diskBytes)
	}
	if _, err := tool(ctx, "/sbin/mkfs.btrfs", "-L", "pooltest", "-d", "single", "-m", "single", "/dev/vda", "/dev/vdb"); err != nil {
		return err
	}
	mountOptions := "device=/dev/vdb"
	if trim {
		mountOptions += ",nodiscard" // attribute discard counters only to the foreground FITRIM
	}
	if err := syscall.Mount("/dev/vda", mountpoint, "btrfs", 0, mountOptions); err != nil {
		return fmt.Errorf("mount pool: %w", err)
	}
	mnt, err := tool(ctx, "/bin/findmnt", "--mountpoint", mountpoint, "-n", "-o", "FSTYPE")
	if err != nil || mnt != "btrfs" {
		return fmt.Errorf("wrong mount type: %q (%v)", mnt, err)
	}
	show, err := tool(ctx, "/sbin/btrfs", "filesystem", "show", "--raw", mountpoint)
	if err != nil {
		return err
	}
	found := []string{}
	for _, line := range strings.Split(show, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == "devid" && fields[len(fields)-2] == "path" {
			found = append(found, fields[len(fields)-1])
		}
	}
	slices.Sort(found)
	if !slices.Equal(found, []string{"/dev/vda", "/dev/vdb"}) {
		return fmt.Errorf("Btrfs members differ: %s", show)
	}
	fmt.Printf("POOL_NATIVE_FILESYSTEM\n%s\n", show)
	// emhttp is absent from this initramfs. Supply only its disk mapping,
	// using the identities already checked against kernel sysfs and lsblk.
	var ini strings.Builder
	for i, m := range members {
		fmt.Fprintf(&ini, "[%s]\ntype=Cache\nid=%s\ndevice=%s\n", m.slot, m.serial, m.node)
		if i == 0 {
			fmt.Fprintf(&ini, "fsStatus=Mounted\nfsMountpoint=%s\nfsType=btrfs\n", mountpoint)
		}
	}
	return os.WriteFile("/var/local/emhttp/disks.ini", []byte(ini.String()), 0644)
}

func seedSample() error {
	f, err := os.OpenFile(mountpoint+"/fixture.bin", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	pattern := make([]byte, 251*1024)
	for i := range pattern {
		pattern[i] = byte((i*31 + 17) % 251)
	}
	for left := sampleBytes; left > 0; {
		n := min(left, len(pattern))
		if _, err := f.Write(pattern[:n]); err != nil {
			return err
		}
		left -= n
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	digest := sha256.New()
	n, err := io.Copy(digest, f)
	if err != nil || n != sampleBytes || fmt.Sprintf("%x", digest.Sum(nil)) != sampleDigest {
		return fmt.Errorf("sample readback: %d bytes %x (%v)", n, digest.Sum(nil), err)
	}
	fmt.Printf("POOL_SAMPLE path=%s/fixture.bin bytes=%d sha256=%s\n", mountpoint, n, sampleDigest)
	return nil
}

func run() error {
	if err := setup(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmdline, err := readText("/proc/cmdline")
	if err != nil {
		return err
	}
	filesystem := ""
	for arg := range strings.FieldsSeq(cmdline) {
		if name, ok := strings.CutPrefix(arg, "unraid_cli_pool_filesystem="); ok {
			if filesystem != "" || !slices.Contains([]string{"btrfs", "zfs", "fscheck", "xfs", "xfs-fscheck", "ext4-repair", "xfs-repair"}, name) {
				return fmt.Errorf("unexpected guest filesystem selector %q", arg)
			}
			filesystem = name
		}
	}
	bootArgs := strings.Fields(cmdline)
	trim := slices.Contains(bootArgs, "unraid_cli_pool_trim=1")
	schedules := slices.Contains(bootArgs, "unraid_cli_pool_schedules=1")
	balanceCancel := slices.Contains(bootArgs, "unraid_cli_balance_cancel=1")
	fscheckCancel := slices.Contains(bootArgs, "unraid_cli_fscheck_cancel=1")
	offline := filesystem == "fscheck" || filesystem == "xfs-fscheck" || filesystem == "ext4-repair" || filesystem == "xfs-repair"
	if fscheckCancel && filesystem != "fscheck" || filesystem == "xfs" && !trim || offline && (trim || schedules || balanceCancel) || trim && (schedules || balanceCancel) || balanceCancel && filesystem != "btrfs" {
		return errors.New("incompatible pool guest test selectors")
	}
	if schedules {
		// The agent inventories native capabilities when it starts.
		if err := os.MkdirAll("/boot/config/plugins", 0755); err != nil {
			return err
		}
		for _, name := range []string{"update.btrfs.php", "update.zfs.php"} {
			if err := os.Chmod("/usr/local/emhttp/plugins/dynamix/include/"+name, 0644); err != nil {
				return err
			}
		}
		// The stock webGui and plugin registry expose these release paths through symlinks.
		for path, target := range map[string]string{
			"/usr/local/emhttp/webGui":          "plugins/dynamix",
			"/var/log/plugins/unRAIDServer.plg": "/usr/local/emhttp/plugins/unRAIDServer/unRAIDServer.plg",
		} {
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			if err := os.Symlink(target, path); err != nil {
				return err
			}
		}
	}
	if err := os.Setenv("UNRAID_CLI_POOL_FS", filesystem); err != nil {
		return err
	}
	switch filesystem {
	case "fscheck":
		return runFSCheck(ctx)
	case "ext4-repair":
		return runExt4Repair(ctx)
	case "xfs-repair":
		return runXFSRepair(ctx)
	case "xfs-fscheck":
		return runXFSCheck(ctx)
	case "xfs":
		err = createXFSTrimPool(ctx)
	case "zfs":
		err = createZFSPool(ctx)
	case "btrfs":
		err = createPool(ctx, trim)
	default:
		return errors.New("missing guest filesystem selector")
	}
	if err != nil {
		return err
	}
	defer syscall.Unmount(mountpoint, 0)
	if err := seedSample(); err != nil {
		return err
	}
	return runPoolTest(ctx, "TestPoolLiveTLS")
}

func runPoolTest(ctx context.Context, name string) error {
	cmd := exec.CommandContext(ctx, "/tests/pool.test", "-test.v", "-test.run", "^"+name+"$", "-test.timeout=8m")
	var out bytes.Buffer
	// A shared writer lets os/exec merge both pipes without concurrent buffer writes.
	cmd.Stdout = io.MultiWriter(os.Stdout, &out)
	cmd.Stderr = cmd.Stdout
	if err := cmd.Run(); err != nil {
		return err
	}
	if !strings.Contains(out.String(), "--- PASS: "+name+" (") || strings.Contains(out.String(), "--- SKIP:") {
		return errors.New("test did not run to a full pass")
	}
	return nil
}

func main() {
	if os.Getpid() != 1 {
		fmt.Fprintln(os.Stderr, "requires the pool guest PID 1")
		os.Exit(2)
	}
	// Establish the boot identity before touching disks or permitting poweroff.
	err := mountFS("proc", "/proc", "")
	cmdline, readErr := readText("/proc/cmdline")
	if err != nil || readErr != nil || !slices.Contains(strings.Fields(cmdline), marker) {
		fmt.Printf("POOL_ACCEPTANCE_FAIL missing dedicated guest boot marker or proc: %v %v\n", err, readErr)
		for {
			time.Sleep(time.Hour)
		}
	}
	if err := run(); err != nil {
		fmt.Printf("Pool acceptance error: %v\nPOOL_ACCEPTANCE_FAIL\n", err)
	} else {
		fmt.Println("POOL_ACCEPTANCE_PASS")
	}
	syscall.Sync()
	if err := syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF); err != nil {
		fmt.Println("Guest poweroff:", err)
	}
	for {
		time.Sleep(time.Hour)
	}
}
