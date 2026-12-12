//go:build linux

// Reports the configured translation tables and foreground VT. No console input is read.
package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"syscall"
	"unsafe"
)

type binding struct {
	table, index byte
	value        uint16
}

func main() {
	f, err := os.OpenFile("/dev/tty0", os.O_RDONLY|syscall.O_NOCTTY, 0)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	ioctl := func(request uintptr, ptr unsafe.Pointer) {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), request, uintptr(ptr)); errno != 0 {
			log.Fatalf("ioctl %#x: %s", request, errno)
		}
	}
	var state [3]uint16
	ioctl(0x5603, unsafe.Pointer(&state)) // VT_GETSTATE
	var mode int32
	ioctl(0x4b44, unsafe.Pointer(&mode)) // KDGKBMODE
	all, neighbors := sha256.New(), sha256.New()
	count, selected := 0, uint16(0)
	for table := 0; table < 256; table++ {
		for index := 0; index < 256; index++ {
			entry := binding{byte(table), byte(index), 0}
			ioctl(0x4b46, unsafe.Pointer(&entry)) // KDGKBENT
			row := [4]byte{byte(table), byte(index)}
			binary.LittleEndian.PutUint16(row[2:], entry.value)
			all.Write(row[:])
			if table == 0 && index == 88 {
				selected = entry.value
			} else {
				neighbors.Write(row[:])
			}
			if index == 0 && entry.value == 0x027f {
				break
			} // K_NOSUCHMAP
			count++
		}
	}
	err = json.NewEncoder(os.Stdout).Encode(map[string]any{"foreground": state[0], "mode": mode, "entries": count, "selected": selected, "all": hex.EncodeToString(all.Sum(nil)), "neighbors": hex.EncodeToString(neighbors.Sum(nil))})
	if err != nil {
		log.Fatal(err)
	}
}
