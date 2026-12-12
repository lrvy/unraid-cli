//go:build linux && amd64

// PID 1 for the isolated virtio-win media transfer acceptance guest.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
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
	marker   = "unraid_cli_virtio_acceptance=1"
	mediaDir = "/mnt/user/isos"
	srcBytes = 789645312
	dstBytes = 2 << 30
	testName = "TestFedoraVirtIOTransferTLS"
)

type rawDisk struct {
	name, serial, readOnly string
	size                   int64
}

var source = rawDisk{"vda", "virtio-e2e-src", "1", srcBytes}
var destination = rawDisk{"vdb", "virtio-e2e-dst", "0", dstBytes}

func textFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	return strings.TrimSpace(string(data)), err
}

func mount(kind, at, data string) error {
	if err := os.MkdirAll(at, 0755); err != nil {
		return err
	}
	return syscall.Mount(kind, at, kind, 0, data)
}

func enableLoopback() error {
	interfaces, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return err
	}
	for _, iface := range interfaces {
		if iface.Name() == "lo" {
			continue
		}
		// The release kernel creates dormant virtual tunnels even with -nic none.
		path, err := filepath.EvalSymlinks("/sys/class/net/" + iface.Name())
		if err != nil || !strings.HasPrefix(path, "/sys/devices/virtual/net/") {
			return fmt.Errorf("unexpected network interface %s", iface.Name())
		}
		raw, err := textFile(path + "/flags")
		flags, parseErr := strconv.ParseUint(raw, 0, 32)
		if err != nil || parseErr != nil || flags&syscall.IFF_UP != 0 {
			return fmt.Errorf("unexpected active interface %s", iface.Name())
		}
	}
	sock, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(sock)
	var ifreq [40]byte
	copy(ifreq[:], "lo")
	for _, op := range []uintptr{syscall.SIOCGIFFLAGS, syscall.SIOCSIFFLAGS} {
		if op == syscall.SIOCSIFFLAGS {
			ifreq[16] |= syscall.IFF_UP
		}
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(sock), op, uintptr(unsafe.Pointer(&ifreq[0]))); errno != 0 {
			return errno
		}
	}
	return nil
}

func checkInventory() error {
	entries, err := os.ReadDir("/sys/class/block")
	if err != nil {
		return err
	}
	sourcePath, err := filepath.EvalSymlinks("/sys/class/block/vda")
	if err != nil {
		return err
	}
	for _, item := range entries {
		name := item.Name()
		path, err := filepath.EvalSymlinks("/sys/class/block/" + name)
		if err != nil {
			return err
		}
		switch {
		case name == source.name || name == destination.name:
			continue
		case strings.HasPrefix(path, "/sys/devices/virtual/block/") && strings.HasPrefix(name, "ram"):
			continue
		case strings.HasPrefix(path, "/sys/devices/virtual/block/") && (strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "zram")):
			size, err := textFile(path + "/size")
			if err == nil && size == "0" {
				continue
			}
		case filepath.Dir(path) == sourcePath:
			// A hybrid read-only ISO may expose partitions.
			if _, err := os.Stat(path + "/partition"); err == nil {
				continue
			}
		}
		return fmt.Errorf("unexpected guest block device %s", name)
	}
	return nil
}

// Match the configured serial and capacity to sysfs and the actual devtmpfs
// device number before opening a disk. Only the checked destination is writable.
func openDisk(d rawDisk) (*os.File, error) {
	sys := "/sys/class/block/" + d.name
	driver, err := filepath.EvalSymlinks(sys + "/device/driver")
	if err != nil || filepath.Base(driver) != "virtio_blk" {
		return nil, fmt.Errorf("wrong %s driver %q (%v)", d.name, driver, err)
	}
	for attr, want := range map[string]string{"serial": d.serial, "ro": d.readOnly, "size": strconv.FormatInt(d.size/512, 10)} {
		value, err := textFile(sys + "/" + attr)
		if err != nil || value != want {
			return nil, fmt.Errorf("%s/%s=%q expected %q (%v)", d.name, attr, value, want, err)
		}
	}
	for _, sub := range []string{"slaves", "holders"} {
		items, err := os.ReadDir(sys + "/" + sub)
		if err != nil || len(items) != 0 {
			return nil, fmt.Errorf("%s/%s must be empty (%v)", d.name, sub, err)
		}
	}
	node := "/dev/" + d.name
	f, err := os.OpenFile(node, os.O_RDONLY|syscall.O_EXCL|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		f.Close()
		return nil, err
	}
	major := (st.Rdev>>8)&0xfff | (st.Rdev>>32)&0xfffff000
	minor := st.Rdev&0xff | (st.Rdev>>12)&0xffffff00
	want, err := textFile(sys + "/dev")
	if err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFBLK || want != fmt.Sprintf("%d:%d", major, minor) {
		f.Close()
		return nil, fmt.Errorf("sysfs and %s device number differ (%v)", node, err)
	}
	return f, nil
}

func verifySource() error {
	data, err := os.ReadFile("/fixture/source.json")
	if err != nil {
		return err
	}
	var meta struct {
		Size   int64
		SHA256 string
	}
	if err := json.Unmarshal(data, &meta); err != nil || meta.Size != srcBytes || len(meta.SHA256) != 64 {
		return fmt.Errorf("invalid Fedora media metadata: %v", err)
	}
	f, err := openDisk(source)
	if err != nil {
		return err
	}
	defer f.Close()
	var pvd [7]byte
	if _, err := f.ReadAt(pvd[:], 16*2048); err != nil || pvd != [7]byte{1, 'C', 'D', '0', '0', '1', 1} {
		return fmt.Errorf("invalid source ISO9660 primary volume descriptor: %v", err)
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	digest := fmt.Sprintf("%x", h.Sum(nil))
	if err != nil || n != source.size || digest != meta.SHA256 {
		return fmt.Errorf("ISO readback size=%d sha256=%s (%v)", n, digest, err)
	}
	fmt.Printf("VIRTIO_SOURCE node=/dev/%s serial=%s ro=1 bytes=%d sha256=%s\n", source.name, source.serial, n, digest)
	return nil
}

func verifyBlankDestination() error {
	f, err := openDisk(destination)
	if err != nil {
		return err
	}
	defer f.Close()
	buf, zero := make([]byte, 1<<20), make([]byte, 1<<20)
	for off := int64(0); off < destination.size; off += int64(len(buf)) {
		if _, err := io.ReadFull(f, buf); err != nil {
			return err
		}
		if !bytes.Equal(buf, zero) {
			return fmt.Errorf("destination /dev/vdb is not blank at MiB %d", off>>20)
		}
	}
	if n, err := f.Read(buf[:1]); n != 0 || err != io.EOF {
		return errors.New("destination exceeds expected capacity")
	}
	fmt.Printf("VIRTIO_DESTINATION node=/dev/vdb serial=%s ro=0 blank_bytes=%d\n", destination.serial, destination.size)
	return nil
}

func runTest(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "/tests/virtio.test", "-test.run", "^"+testName+"$", "-test.v", "-test.timeout", "22m")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return err
	}
	lines := bufio.NewScanner(pipe)
	passed, skipped := false, false
	for lines.Scan() {
		line := lines.Text()
		fmt.Println(line)
		passed = passed || strings.HasPrefix(line, "--- PASS: "+testName+" (")
		skipped = skipped || strings.Contains(line, "--- SKIP:")
	}
	if err := lines.Err(); err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return err
	}
	if err := cmd.Wait(); err != nil {
		return err
	}
	if !passed || skipped {
		return fmt.Errorf("test did not fully pass: passed=%t skipped=%t", passed, skipped)
	}
	return nil
}

func run(ctx context.Context) error {
	for _, fs := range [][3]string{{"devtmpfs", "/dev", ""}, {"sysfs", "/sys", ""}, {"tmpfs", "/run", "mode=0755"}, {"tmpfs", "/tmp", "mode=1777"}} {
		if err := mount(fs[0], fs[1], fs[2]); err != nil {
			return err
		}
	}
	for _, dir := range []string{"/etc", "/root", "/boot/config", mediaDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	for name, value := range map[string]string{"PATH": "/usr/local/sbin:/usr/sbin:/sbin:/usr/local/bin:/usr/bin:/bin", "HOME": "/root", "TMPDIR": "/tmp", "LC_ALL": "C", "GOMAXPROCS": "2", "UNRAID_CLI_VIRTIO_E2E": "1"} {
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	if err := enableLoopback(); err != nil {
		return err
	}
	if err := os.WriteFile("/etc/hosts", []byte("127.0.0.1 localhost fedorapeople.org\n"), 0644); err != nil {
		return err
	}
	if err := os.Symlink("/proc/self/mounts", "/etc/mtab"); err != nil {
		return err
	}
	deadline := time.Now().Add(15 * time.Second)
	for _, node := range []string{"/dev/vda", "/dev/vdb"} {
		for {
			_, err := os.Stat(node)
			if err == nil {
				break
			}
			if !errors.Is(err, os.ErrNotExist) || time.Now().After(deadline) {
				return fmt.Errorf("wait for %s: %w", node, err)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if err := checkInventory(); err != nil {
		return err
	}
	if err := verifySource(); err != nil {
		return err
	}
	if err := verifyBlankDestination(); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, "/sbin/mkfs.btrfs", "-L", "virtio-test", "-d", "single", "-m", "single", "/dev/vdb").CombinedOutput()
	if err != nil {
		return fmt.Errorf("format disposable destination: %w: %s", err, out)
	}
	if err := syscall.Mount("/dev/vdb", mediaDir, "btrfs", syscall.MS_NOATIME, ""); err != nil {
		return err
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(mediaDir, &st); err != nil {
		return err
	}
	if st.Type != 0x9123683e || st.Bavail*uint64(st.Bsize) < srcBytes {
		return fmt.Errorf("destination filesystem or free space differs: type=%x bytes=%d", st.Type, st.Bavail*uint64(st.Bsize))
	}
	if err := os.WriteFile("/boot/config/domain.cfg", []byte("MEDIADIR=\"/mnt/user/isos/\"\n"), 0644); err != nil {
		return err
	}
	fmt.Printf("VIRTIO_MEDIADIR path=%s filesystem=btrfs available_bytes=%d\n", mediaDir, st.Bavail*uint64(st.Bsize))
	testErr := runTest(ctx)
	if err := syscall.Unmount(mediaDir, 0); err != nil {
		return errors.Join(testErr, err)
	}
	return testErr
}

func main() {
	if os.Getpid() != 1 {
		fmt.Fprintln(os.Stderr, "requires dedicated virtio acceptance guest PID 1")
		os.Exit(2)
	}
	if err := mount("proc", "/proc", ""); err != nil {
		fmt.Println("VIRTIO_ACCEPTANCE_FAIL", err)
		select {}
	}
	line, err := textFile("/proc/cmdline")
	if err != nil || !slices.Contains(strings.Fields(line), marker) {
		fmt.Println("VIRTIO_ACCEPTANCE_FAIL missing dedicated boot marker")
		select {}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Minute)
	if err := run(ctx); err != nil {
		fmt.Printf("VirtIO acceptance error: %v\nVIRTIO_ACCEPTANCE_FAIL\n", err)
	} else {
		fmt.Println("VIRTIO_ACCEPTANCE_PASS")
	}
	cancel()
	syscall.Sync()
	if err := syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF); err != nil {
		fmt.Println("Guest poweroff:", err)
	}
	for {
		time.Sleep(time.Hour)
	}
}
