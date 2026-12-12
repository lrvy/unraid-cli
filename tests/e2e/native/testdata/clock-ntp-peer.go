//go:build linux && amd64

// A local NTPv4 reference for the isolated acceptance link. UTC is seeded once
// from the development guest, then advanced with CLOCK_MONOTONIC_RAW. This
// peer runs without CAP_SYS_TIME. A separate local mode reads the kernel PLL
// and can restore the saved frequency on the explicitly authorized test guest.
package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func raw() time.Duration {
	var ts syscall.Timespec
	if _, _, e := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, 4, uintptr(unsafe.Pointer(&ts)), 0); e != 0 {
		log.Fatal(e)
	}
	return time.Duration(ts.Nano())
}

func stamp(dst []byte, t time.Time) {
	binary.BigEndian.PutUint32(dst, uint32(t.Unix()+2208988800))
	fraction := (uint64(t.Nanosecond()) << 32) / 1_000_000_000
	binary.BigEndian.PutUint32(dst[4:], uint32(fraction))
}

type discipline struct {
	Boot        string `json:"boot"`
	Frequency   int64  `json:"frequency_scaled_ppm"`
	Status      int32  `json:"status"`
	Tick        int64  `json:"tick_us"`
	TAI         int32  `json:"tai"`
	Constant    int64  `json:"constant"`
	UTCMinusRaw int64  `json:"utc_minus_raw_ns"`
}

func snapshot() discipline {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		log.Fatal(err)
	}
	var tx syscall.Timex
	if _, err := syscall.Adjtimex(&tx); err != nil {
		log.Fatal(err)
	}
	return discipline{strings.TrimSpace(string(b)), tx.Freq, tx.Status, tx.Tick, tx.Tai, tx.Constant, time.Now().UnixNano() - raw().Nanoseconds()}
}

func restoreFrequency(path string) {
	// No offset, calendar time, leap indicator or tick length is set here.
	if os.Getenv("UNRAID_NATIVE_SYNC_WINDOW") != "granted" || os.Geteuid() != 0 ||
		!regexp.MustCompile(`^/var/tmp/unraid-cli-build/clock-peers\.[a-zA-Z0-9]{8}/kernel-before\.json$`).MatchString(path) {
		log.Fatal("invalid recovery context")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		log.Fatal("invalid saved clock state")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		log.Fatal("recovery path changed")
	}
	b, err := os.ReadFile(path)
	var before discipline
	if err != nil || json.Unmarshal(b, &before) != nil {
		log.Fatal("invalid baseline")
	}
	current := snapshot()
	if current.Boot != before.Boot || before.Frequency < -500*65536 || before.Frequency > 500*65536 {
		log.Fatal("stale clock baseline")
	}
	if current.Frequency != before.Frequency {
		tx := syscall.Timex{Modes: 0x0002, Freq: before.Frequency} // ADJ_FREQUENCY
		if _, err := syscall.Adjtimex(&tx); err != nil {
			log.Fatal(err)
		}
	}
	if snapshot().Frequency != before.Frequency {
		log.Fatal("frequency did not return to baseline")
	}
}

func main() {
	switch {
	case len(os.Args) == 2 && os.Args[1] == "inspect":
		if err := json.NewEncoder(os.Stdout).Encode(snapshot()); err != nil {
			log.Fatal(err)
		}
		return
	case len(os.Args) == 3 && os.Args[1] == "restore-frequency":
		restoreFrequency(os.Args[2])
		return
	case len(os.Args) != 1:
		log.Fatal("expected no peer arguments, inspect, or restore-frequency <saved-baseline>")
	}
	const server = "198.18.245.2:123"
	client := netip.MustParseAddr("198.18.245.1")
	anchor := time.Now().UTC()
	start := raw()
	now := func() time.Time { return anchor.Add(raw() - start) }
	socket, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.MustParseAddrPort(server)))
	if err != nil {
		log.Fatal(err)
	}
	defer socket.Close()
	fmt.Println("READY NTP reference UTC anchored to the development guest, elapsed source CLOCK_MONOTONIC_RAW")
	var request [512]byte
	for count := uint64(0); ; {
		n, peer, err := socket.ReadFromUDPAddrPort(request[:])
		if err != nil {
			log.Fatal(err)
		}
		received := now()
		if n < 48 || peer.Addr().Unmap() != client || request[0]&7 != 3 {
			continue
		}
		version := (request[0] >> 3) & 7
		if version != 3 && version != 4 {
			continue
		}
		var response [48]byte
		response[0], response[1], response[2], response[3] = version<<3|4, 1, request[2], 236
		binary.BigEndian.PutUint32(response[8:], 66) // Advertise 1 ms root dispersion.
		copy(response[12:16], "LAB1")
		stamp(response[16:24], received.Add(-time.Millisecond))
		copy(response[24:32], request[40:48])
		stamp(response[32:40], received)
		stamp(response[40:48], now())
		if _, err := socket.WriteToUDPAddrPort(response[:], peer); err != nil {
			log.Fatal(err)
		}
		count++
		fmt.Printf("NTP peer replied count=%d\n", count)
	}
}
