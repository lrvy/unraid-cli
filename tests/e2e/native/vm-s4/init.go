//go:build linux && amd64

// Diskless PID 1 for the disposable Debian S4 guest. A random value held only
// in guest RAM distinguishes restored memory from a fresh boot of the same VM.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func read(name string) string {
	b, err := os.ReadFile(name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func loadModules() error {
	for _, name := range strings.Fields("virtio_ring virtio virtio_pci_modern_dev virtio_pci_legacy_dev virtio_pci virtio_blk virtio_console") {
		data, err := os.ReadFile("/modules/" + name + ".ko")
		if err != nil {
			return err
		}
		empty := byte(0)
		_, _, eno := syscall.Syscall(syscall.SYS_INIT_MODULE, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), uintptr(unsafe.Pointer(&empty)))
		if eno != 0 && eno != syscall.EEXIST {
			return fmt.Errorf("%s module: %s", name, eno)
		}
	}
	return nil
}

func waitDevices() (string, error) {
	for limit := time.Now().Add(40 * time.Second); time.Now().Before(limit); time.Sleep(100 * time.Millisecond) {
		ports, _ := filepath.Glob("/sys/class/virtio-ports/vport*")
		for _, p := range ports {
			if read(p+"/name") != "org.qemu.guest_agent.0" || read("/sys/class/block/vda/serial") != "cli-s4-swap" {
				continue
			}
			disks, _ := filepath.Glob("/sys/block/vd*")
			if len(disks) != 1 {
				return "", fmt.Errorf("expected only the private swap disk")
			}
			return "/dev/" + filepath.Base(p), nil
		}
	}
	return "", fmt.Errorf("missing private swap or guest agent channel")
}

func boot(console *os.File) error {
	if !strings.Contains(read("/proc/cmdline"), "unraid_cli_s4_fixture=1") || read("/proc/sys/kernel/osrelease") != "6.1.0-58-amd64" {
		return fmt.Errorf("unexpected fixture identity")
	}
	if err := loadModules(); err != nil {
		return err
	}
	channel, err := waitDevices()
	if err != nil {
		return err
	}
	if !strings.Contains(" "+read("/sys/power/state")+" ", " disk ") {
		return fmt.Errorf("running kernel lacks hibernation")
	}
	f, err := os.Open("/dev/vda")
	if err != nil {
		return err
	}
	sig := make([]byte, 10)
	_, err = f.ReadAt(sig, 4096-10)
	f.Close()
	if err != nil {
		return err
	}
	bootID := read("/proc/sys/kernel/random/boot_id")
	switch string(sig) {
	case "S1SUSPEND\x00":
		device := read("/sys/class/block/vda/dev")
		if device == "" {
			return fmt.Errorf("missing swap device number")
		}
		fmt.Fprintf(console, "S4_RESTORE_BEGIN %s\n", bootID)
		err = os.WriteFile("/sys/power/resume", []byte(device), 0600)
		return fmt.Errorf("kernel returned from resume without restoring memory: %v", err)
	case "SWAPSPACE2":
		device := read("/sys/class/block/vda/dev")
		if device == "" {
			return fmt.Errorf("missing swap device number")
		}
		// No image exists on first boot. Select this swap partition as the
		// hibernation target before enabling it, and verify its kernel identity.
		_ = os.WriteFile("/sys/power/resume", []byte(device), 0600)
		if read("/sys/power/resume") != device {
			return fmt.Errorf("kernel did not select the swap device")
		}
	default:
		return fmt.Errorf("unexpected swap signature %q", sig)
	}
	path, err := syscall.BytePtrFromString("/dev/vda")
	if err != nil {
		return err
	}
	_, _, eno := syscall.Syscall(syscall.SYS_SWAPON, uintptr(unsafe.Pointer(path)), 0, 0)
	if eno != 0 {
		return eno
	}
	if err := os.WriteFile("/sys/power/disk", []byte("shutdown"), 0600); err != nil {
		return err
	}
	if !strings.Contains(read("/proc/swaps"), "/dev/vda") {
		return fmt.Errorf("swap inactive")
	}
	marker := make([]byte, 16)
	if _, err := rand.Read(marker); err != nil {
		return err
	}
	fmt.Fprintf(console, "S4_READY %s %s\n", bootID, hex.EncodeToString(marker))
	for _, dir := range []string{"/run/qga", "/var/run", "/var/log", "/dev/virtio-ports"} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	if err := os.Symlink(channel, "/dev/virtio-ports/org.qemu.guest_agent.0"); err != nil {
		return err
	}
	qga := exec.Command("/usr/bin/qemu-ga", "--method=virtio-serial", "--path="+channel, "--statedir=/run/qga")
	qga.Stdout = console
	qga.Stderr = console
	if err := qga.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- qga.Wait() }()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for n := 0; ; n++ {
		select {
		case err := <-done:
			return fmt.Errorf("qemu-ga exited: %v", err)
		case <-tick.C:
			fmt.Fprintf(console, "S4_MEMORY %s %s %d\n", read("/proc/sys/kernel/random/boot_id"), hex.EncodeToString(marker), n)
		}
	}
}

func main() {
	if os.Getpid() != 1 {
		return
	}
	for _, kind := range []string{"proc", "sysfs", "devtmpfs"} {
		path := map[string]string{"proc": "/proc", "sysfs": "/sys", "devtmpfs": "/dev"}[kind]
		os.MkdirAll(path, 0755)
		if err := syscall.Mount(kind, path, kind, 0, ""); err != nil {
			panic(err)
		}
	}
	console, err := os.OpenFile("/dev/ttyS0", os.O_WRONLY, 0)
	if err != nil {
		panic(err)
	}
	if err = boot(console); err != nil {
		fmt.Fprintln(console, "S4_ERROR", err)
	}
	select {}
}
