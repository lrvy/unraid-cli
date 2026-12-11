//go:build linux && amd64

// Diskless PID 1 for the private VM snapshot test. The nonce and counter only
// exist in this VM's RAM. A fresh boot produces a different nonce.
package main

import (
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
)

func main() {
	if os.Getpid() != 1 {
		panic("unexpected process")
	}
	for _, name := range []string{"proc", "sys", "dev"} {
		os.MkdirAll("/"+name, 0755)
		fs := map[string]string{"proc": "proc", "sys": "sysfs", "dev": "devtmpfs"}[name]
		if err := syscall.Mount(fs, "/"+name, fs, 0, ""); err != nil {
			panic(err)
		}
	}
	args, _ := os.ReadFile("/proc/cmdline")
	if !strings.Contains(string(args), "unraid_cli_snapshot_fixture=1") {
		panic("unexpected boot")
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		panic(err)
	}
	serial, err := os.OpenFile("/dev/ttyS0", os.O_WRONLY, 0)
	if err != nil {
		panic(err)
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		panic(err)
	}
	for counter := 0; ; counter++ {
		fmt.Fprintf(serial, "SNAPMEM %s %x %d\n", strings.TrimSpace(string(boot)), nonce, counter)
		time.Sleep(time.Second)
	}
}
