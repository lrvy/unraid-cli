//go:build linux && amd64

// PID 1 for the isolated console acceptance guest.
package main

import (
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
)

const marker = "unraid_cli_console_acceptance=1"

func mount(source, target, kind string, flags uintptr, options string) error {
	if err := os.MkdirAll(target, 0755); err != nil {
		return err
	}
	if err := syscall.Mount(source, target, kind, flags, options); err != nil {
		return fmt.Errorf("mount %s as %s: %w", target, kind, err)
	}
	return nil
}

func read(path string) (string, error) {
	b, err := os.ReadFile(path)
	return strings.TrimSpace(string(b)), err
}

func command(ctx context.Context, program string, args ...string) error {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = os.Environ()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func verifyUSR() error {
	const disk = "/sys/class/block/vda"
	for path, want := range map[string]string{disk + "/serial": "unraid-console-usr", disk + "/ro": "1"} {
		got, err := read(path)
		if err != nil || got != want {
			return fmt.Errorf("%s: %q, expected %q (%v)", path, got, want, err)
		}
	}
	entries, err := os.ReadDir("/sys/class/block")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		// The kernel also registers RAM, loop and other software devices.
		device, err := filepath.EvalSymlinks("/sys/class/block/" + name)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(device, "/sys/devices/virtual/") && name != "vda" {
			return fmt.Errorf("unexpected hardware disk: %s", name)
		}
	}
	if err := mount("/dev/vda", "/usr", "squashfs", syscall.MS_RDONLY|syscall.MS_NODEV, ""); err != nil {
		return err
	}
	info, err := read("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	for _, row := range strings.Split(info, "\n") {
		parts := strings.SplitN(row, " - ", 2)
		if len(parts) != 2 {
			continue
		}
		pre, post := strings.Fields(parts[0]), strings.Fields(parts[1])
		if len(pre) >= 6 && pre[4] == "/usr" && slices.Contains(strings.Split(pre[5], ","), "ro") &&
			len(post) >= 3 && post[0] == "squashfs" && post[1] == "/dev/vda" && slices.Contains(strings.Split(post[2], ","), "ro") {
			fmt.Printf("CONSOLE_GUEST_USR %s\n", row)
			return nil
		}
	}
	return errors.New("missing read-only stock /usr mount")
}

func run() error {
	for _, item := range [][3]string{{"devtmpfs", "/dev", "mode=0755"}, {"sysfs", "/sys", ""}, {"tmpfs", "/run", "mode=0755"}, {"tmpfs", "/tmp", "mode=1777"}, {"devpts", "/dev/pts", "mode=0620,ptmxmode=0666"}, {"tmpfs", "/dev/shm", "mode=1777"}} {
		if err := mount(item[0], item[1], item[0], 0, item[2]); err != nil {
			return err
		}
	}
	for deadline := time.Now().Add(20 * time.Second); ; {
		if _, err := os.Stat("/dev/vda"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("no virtio release disk")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := verifyUSR(); err != nil {
		return err
	}
	if err := mount("cgroup2", "/sys/fs/cgroup", "cgroup2", 0, ""); err != nil {
		return err
	}
	for _, p := range []string{"/run/lock", "/var/log", "/var/tmp", "/root"} {
		if err := os.MkdirAll(p, 0755); err != nil {
			return err
		}
	}
	if err := syscall.Sethostname([]byte("console-acceptance")); err != nil {
		return err
	}
	for k, v := range map[string]string{"PATH": "/tests:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL": "C", "HOME": "/root", "TMPDIR": "/tmp"} {
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := command(ctx, "/sbin/ip", "link", "set", "dev", "lo", "up"); err != nil {
		return err
	}
	if err := command(ctx, "/sbin/ip", "-br", "addr", "show", "dev", "lo"); err != nil {
		return err
	}
	links, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return err
	}
	for _, link := range links {
		// The release may register a dormant, software-only tunnel device.
		if link.Name() == "lo" {
			continue
		}
		base := "/sys/class/net/" + link.Name()
		device, err := filepath.EvalSymlinks(base)
		if err != nil || !strings.HasPrefix(device, "/sys/devices/virtual/net/") {
			return fmt.Errorf("unexpected hardware network interface %s", link.Name())
		}
		value, err := read(base + "/flags")
		if err != nil {
			return err
		}
		flags, err := strconv.ParseUint(value, 0, 64)
		if err != nil || flags&syscall.IFF_UP != 0 {
			return fmt.Errorf("unexpected active guest network interface %s: %q", link.Name(), value)
		}
	}
	version, err := read("/etc/unraid-version")
	if err != nil || version != "version=\"7.4.1\"" {
		return fmt.Errorf("unexpected version %q: %v", version, err)
	}
	fmt.Println("CONSOLE_GUEST_VERSION", version)
	for _, argv := range [][]string{{"/usr/sbin/nginx", "-v"}, {"/usr/bin/php", "-v"}, {"/usr/sbin/php-fpm", "-v"}, {"/usr/sbin/libvirtd", "--version"}, {"/usr/sbin/virtlogd", "--version"}, {"/usr/bin/virsh", "--version"}, {"/usr/bin/qemu-system-x86_64", "--version"}} {
		fmt.Println("CONSOLE_GUEST_PROBE", argv[0])
		if err := command(ctx, argv[0], argv[1:]...); err != nil {
			return fmt.Errorf("%s: %w", argv[0], err)
		}
	}
	for _, p := range []string{"/tests/unraid-cli", "/tests/unraid-agent"} {
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		h := sha256.New()
		_, e := io.Copy(h, f)
		closeErr := f.Close()
		if e != nil || closeErr != nil {
			return errors.Join(e, closeErr)
		}
		fmt.Printf("CONSOLE_GUEST_BINARY %s sha256=%x\n", p, h.Sum(nil))
	}
	fmt.Println("CONSOLE_GUEST_STAGE /fixture/guest.sh")
	fixture, cancelFixture := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancelFixture()
	if err := command(fixture, "/bin/bash", "/fixture/guest.sh"); err != nil {
		return fmt.Errorf("/fixture/guest.sh: %w", err)
	}
	fmt.Println("CONSOLE_GUEST_SCRIPT_EXIT 0")
	return nil
}

func main() {
	if os.Getpid() != 1 {
		fmt.Fprintln(os.Stderr, "requires disposable guest PID 1")
		os.Exit(2)
	}
	err := mount("proc", "/proc", "proc", 0, "")
	line, readErr := read("/proc/cmdline")
	fields := strings.Fields(line)
	if err != nil || readErr != nil || !slices.Contains(fields, marker) {
		fmt.Println("CONSOLE_GUEST_FAIL missing exact boot marker or proc")
		for {
			time.Sleep(time.Hour)
		}
	}
	fmt.Println("CONSOLE_GUEST_BOOT", marker)
	if slices.Contains(fields, "unraid_cli_console_ipv6=1") {
		fmt.Println("CONSOLE_GUEST_IPV6 unraid_cli_console_ipv6=1")
	}
	if err := run(); err != nil {
		fmt.Println("CONSOLE_GUEST_FAIL", err)
	} else {
		fmt.Println("CONSOLE_GUEST_PASS")
	}
	syscall.Sync()
	if err := syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF); err != nil {
		fmt.Println("guest poweroff:", err)
	}
	for {
		time.Sleep(time.Hour)
	}
}
