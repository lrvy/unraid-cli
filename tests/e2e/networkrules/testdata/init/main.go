//go:build linux && amd64

// PID 1 for three consecutive boots of one isolated pair of QEMU NICs.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const configNode = "/dev/vda"
const configBytes = 256 << 20
const phaseFile = "/boot/.network-rules-e2e-boot"
const marker = "unraid_cli_network_rules_acceptance=1"

func readText(path string) (string, error) {
	b, err := os.ReadFile(path)
	return strings.TrimSpace(string(b)), err
}

func mount(source, path, fs string, flags uintptr, options string) error {
	if err := os.MkdirAll(path, 0755); err != nil {
		return err
	}
	if err := syscall.Mount(source, path, fs, flags, options); err != nil {
		return fmt.Errorf("mount %s on %s: %w", source, path, err)
	}
	return nil
}

func guardDisks() error {
	nodes, err := os.ReadDir("/sys/class/block")
	if err != nil {
		return err
	}
	var targets []string
	for _, node := range nodes {
		name := node.Name()
		base, err := filepath.EvalSymlinks("/sys/class/block/" + name)
		if err != nil {
			return err
		}
		if strings.HasPrefix(base, "/sys/devices/virtual/block/") {
			if strings.HasPrefix(name, "ram") {
				continue
			}
			size, err := readText(base + "/size")
			if err == nil && size == "0" && (strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "zram")) {
				continue
			}
			return fmt.Errorf("unexpected virtual block device %s", name)
		}
		serial, readOnly := "netrules-e2e-cfg", "0"
		if name == "vdb" {
			serial, readOnly = "netrules-e2e-usr", "1"
		} else if name != "vda" {
			return fmt.Errorf("unexpected block device %s", name)
		}
		targets = append(targets, name)
		driver, err := filepath.EvalSymlinks(base + "/device/driver")
		if err != nil || filepath.Base(driver) != "virtio_blk" {
			return fmt.Errorf("unexpected %s driver %q (%v)", name, driver, err)
		}
		for attr, want := range map[string]string{"serial": serial, "ro": readOnly} {
			actual, err := readText(base + "/" + attr)
			if err != nil || actual != want {
				return fmt.Errorf("%s %s=%q (%v)", name, attr, actual, err)
			}
		}
		var st syscall.Stat_t
		if err := syscall.Lstat("/dev/"+name, &st); err != nil {
			return err
		}
		dev, err := readText(base + "/dev")
		major := ((st.Rdev >> 8) & 0xfff) | ((st.Rdev >> 32) & 0xfffff000)
		minor := (st.Rdev & 0xff) | ((st.Rdev >> 12) & 0xffffff00)
		if err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFBLK || dev != fmt.Sprintf("%d:%d", major, minor) {
			return fmt.Errorf("unexpected /dev/%s device number", name)
		}
		for _, dir := range []string{"slaves", "holders"} {
			entries, err := os.ReadDir(base + "/" + dir)
			if err != nil || len(entries) != 0 {
				return fmt.Errorf("%s %s must be empty", name, dir)
			}
		}
	}
	size, err := readText("/sys/class/block/vda/size")
	if !slices.Equal(targets, []string{"vda", "vdb"}) || err != nil || size != "524288" {
		return fmt.Errorf("unexpected disk inventory %v, config sectors %s (%v)", targets, size, err)
	}
	return nil
}

func isBlankConfig() (bool, error) {
	f, err := os.OpenFile(configNode, os.O_RDONLY|syscall.O_EXCL|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf, zeros := make([]byte, 1<<20), make([]byte, 1<<20)
	for n := 0; n < configBytes; n += len(buf) {
		if _, err := io.ReadFull(f, buf); err != nil {
			return false, err
		}
		if !bytes.Equal(buf, zeros) {
			return false, nil
		}
	}
	n, err := f.Read(buf[:1])
	if n != 0 || err != io.EOF {
		return false, fmt.Errorf("invalid raw config size")
	}
	return true, nil
}

func openConfig(ctx context.Context, nonce string) (int, error) {
	blank, err := isBlankConfig()
	if err != nil {
		return 0, err
	}
	if blank {
		cmd := exec.CommandContext(ctx, "/sbin/mkfs.btrfs", "-d", "single", "-m", "single", "-L", "netrules-fixture", configNode)
		if b, err := cmd.CombinedOutput(); err != nil {
			return 0, fmt.Errorf("mkfs on verified blank config: %s (%w)", b, err)
		}
		fmt.Printf("NETWORK_RULES_CONFIG serial=netrules-e2e-cfg bytes=%d blank=true\n", configBytes)
	}
	if err := mount(configNode, "/boot", "btrfs", syscall.MS_NODEV|syscall.MS_NOSUID, ""); err != nil {
		return 0, err
	}
	if blank {
		if err := os.Mkdir("/boot/config", 0700); err != nil {
			return 0, err
		}
		return 1, writePhase(nonce, 1)
	}
	value, err := readText(phaseFile)
	for _, n := range []int{2, 3} {
		if err == nil && value == fmt.Sprintf("%s %d", nonce, n) {
			return n, nil
		}
	}
	return 0, fmt.Errorf("unrecognized config run or phase %q (%v)", value, err)
}

func writePhase(nonce string, n int) error {
	path := phaseFile + ".next"
	if err := os.WriteFile(path, []byte(fmt.Sprintf("%s %d\n", nonce, n)), 0600); err != nil {
		return err
	}
	return os.Rename(path, phaseFile)
}

func boot(nonce string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 110*time.Second)
	defer cancel()
	for _, fol := range [][3]string{{"devtmpfs", "/dev", ""}, {"sysfs", "/sys", ""}, {"tmpfs", "/run", "mode=0755"}, {"tmpfs", "/tmp", "mode=1777"}, {"devpts", "/dev/pts", "mode=0620,ptmxmode=0666"}, {"tmpfs", "/dev/shm", "mode=1777"}} {
		if err := mount(fol[0], fol[1], fol[0], 0, fol[2]); err != nil {
			return 0, err
		}
	}
	if err := guardDisks(); err != nil {
		return 0, err
	}
	if err := mount("/dev/vdb", "/usr", "squashfs", syscall.MS_RDONLY|syscall.MS_NODEV, ""); err != nil {
		return 0, err
	}
	// rc.S switches /etc/rc.d to the release's /usr/local/etc/rc.d after mounting /usr.
	if err := mount("/usr/local/etc/rc.d", "/etc/rc.d", "", syscall.MS_BIND, ""); err != nil {
		return 0, err
	}
	for k, v := range map[string]string{"PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL": "C", "HOME": "/root", "TMPDIR": "/tmp"} {
		if err := os.Setenv(k, v); err != nil {
			return 0, err
		}
	}
	v, err := readText("/etc/unraid-version")
	if err != nil || v != "version=\"7.4.1\"" {
		return 0, fmt.Errorf("unexpected Unraid release %s (%v)", v, err)
	}
	phase, err := openConfig(ctx, nonce)
	if err != nil {
		return 0, err
	}
	uuid, err := readText("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return 0, err
	}
	fmt.Printf("NETWORK_RULES_BOOT phase=%d boot=%s run=%s\n", phase, uuid, nonce)
	if err := os.MkdirAll("/etc/udev/rules.d", 0755); err != nil {
		return 0, err
	}
	if err := runStockNetworkBoot(ctx, "02:a0:c9:74:01:e1", "02:a0:c9:74:01:e2"); err != nil {
		return 0, err
	}
	if out, err := exec.CommandContext(ctx, "/sbin/ip", "link", "set", "lo", "up").CombinedOutput(); err != nil {
		return 0, fmt.Errorf("loopback: %s (%w)", out, err)
	}
	if err := os.Setenv("UNRAID_CLI_NETWORK_RULES_PHASE", strconv.Itoa(phase)); err != nil {
		return 0, err
	}
	cmd := exec.CommandContext(ctx, "/tests/networkrules.test", "-test.v", "-test.run", "^TestNetworkRulesRebootTLS$", "-test.timeout=60s")
	var transcript bytes.Buffer
	cmd.Stdout = io.MultiWriter(os.Stdout, &transcript)
	cmd.Stderr = cmd.Stdout
	if err := cmd.Run(); err != nil {
		return 0, err
	}
	if !strings.Contains(transcript.String(), "--- PASS: TestNetworkRulesRebootTLS (") || strings.Contains(transcript.String(), "--- SKIP:") {
		return 0, errors.New("network rules test did not pass")
	}
	if err := writePhase(nonce, phase+1); err != nil {
		return 0, err
	}
	syscall.Sync()
	if err := syscall.Unmount("/boot", 0); err != nil {
		return 0, err
	}
	return phase, nil
}

func main() {
	if os.Getpid() != 1 {
		fmt.Fprintln(os.Stderr, "requires guest PID 1")
		os.Exit(2)
	}
	if err := mount("proc", "/proc", "proc", 0, ""); err != nil {
		panic(err)
	}
	cmdline, err := readText("/proc/cmdline")
	args := strings.Fields(cmdline)
	nonce := ""
	for _, arg := range args {
		if s, ok := strings.CutPrefix(arg, "unraid_cli_network_rules_id="); ok {
			nonce = s
		}
	}
	if err != nil || !slices.Contains(args, marker) || !regexp.MustCompile("^[0-9a-f]{32}$").MatchString(nonce) {
		panic("requires network rules acceptance guest")
	}
	phase, err := boot(nonce)
	mode := syscall.LINUX_REBOOT_CMD_POWER_OFF
	if err != nil {
		fmt.Println("NETWORK_RULES_FAIL", err)
	} else if phase < 3 {
		fmt.Printf("NETWORK_RULES_REBOOT completed=%d\n", phase)
		mode = syscall.LINUX_REBOOT_CMD_RESTART
	} else {
		fmt.Println("NETWORK_RULES_ACCEPTANCE_PASS")
	}
	syscall.Sync()
	_ = syscall.Reboot(mode)
	for {
		time.Sleep(time.Hour)
	}
}
