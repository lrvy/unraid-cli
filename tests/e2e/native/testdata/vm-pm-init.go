//go:build linux && amd64

// The PID 1 fixture receives real Linux input events in a diskless QEMU guest.
// It writes the kernel boot ID to ttyS0 before and after ACPI sleep.
package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func contents(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func main() {
	if os.Getpid() != 1 {
		return
	}
	for _, fs := range []struct{ path, kind string }{{"/proc", "proc"}, {"/sys", "sysfs"}, {"/dev", "devtmpfs"}} {
		os.MkdirAll(fs.path, 0755)
		if err := syscall.Mount(fs.kind, fs.path, fs.kind, 0, ""); err != nil {
			panic(err)
		}
	}
	if !strings.Contains(contents("/proc/cmdline"), "unraid_cli_pm_fixture=1") {
		panic("missing fixture identity")
	}
	console, err := os.OpenFile("/dev/ttyS0", os.O_WRONLY, 0)
	if err != nil {
		panic(err)
	}
	boot := contents("/proc/sys/kernel/random/boot_id")
	states := strings.Fields(contents("/sys/power/state"))
	fmt.Fprintf(console, "PMBOOT %s STATES %s\n", boot, strings.Join(states, ","))
	module, err := os.ReadFile("/button.ko")
	if err != nil {
		panic(err)
	}
	empty := byte(0)
	_, _, eno := syscall.Syscall(syscall.SYS_INIT_MODULE, uintptr(unsafe.Pointer(&module[0])), uintptr(len(module)), uintptr(unsafe.Pointer(&empty)))
	if eno != 0 && eno != syscall.EEXIST {
		fmt.Fprintf(console, "MODULE %v\n", eno)
	}
	opened := map[string]bool{}
	for {
		events, _ := filepath.Glob("/dev/input/event*")
		for _, p := range events {
			if opened[p] {
				continue
			}
			dev, e := os.Open(p)
			if e != nil {
				continue
			}
			opened[p] = true
			name := contents("/sys/class/input/" + filepath.Base(p) + "/device/name")
			go func() {
				defer dev.Close()
				var event [24]byte
				for {
					if _, err := io.ReadFull(dev, event[:]); err != nil {
						return
					}
					if binary.LittleEndian.Uint16(event[16:18]) != 1 || binary.LittleEndian.Uint32(event[20:24]) != 1 {
						continue
					}
					switch binary.LittleEndian.Uint16(event[18:20]) {
					case 116:
						if name != "Power Button" {
							continue
						}
						fmt.Fprintf(console, "PMPOWER %s\n", boot)
						syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
					case 31:
						if !strings.Contains(name, "keyboard") {
							continue
						}
						fmt.Fprintf(console, "PMSLEEP %s\n", boot)
						err := os.WriteFile("/sys/power/state", []byte("mem"), 0600)
						fmt.Fprintf(console, "PMWAKE %s %v\n", boot, err)
					}
				}
			}()
			fmt.Fprintf(console, "PMINPUT %s %s\n", boot, name)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
