//go:build linux && amd64

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const netBootROM = "/boot/config/network-rules.cfg"
const netBootRAM = "/etc/udev/rules.d/70-persistent-net.rules"

var netBootMAC = regexp.MustCompile(`(?:^|,\s*)ATTR\{address\}=="([^"]+)"`)
var netBootName = regexp.MustCompile(`(?:^|,\s*)NAME="([^"]+)"`)

// The two isolated e1000 cards use a prefix that the release's persistent-net
// generator explicitly accepts. Record names and kernel interface indices by MAC.
func netBootLinks(expected []string) (map[string]string, map[string]int, error) {
	dir := "/sys/class/net"
	nodes, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	names := make(map[string]string)
	indices := make(map[string]int)
	for _, node := range nodes {
		name := node.Name()
		if name == "lo" {
			continue
		}
		if name != "eth0" && name != "eth1" {
			// The stock kernel also registers dormant software-only tunnel devices.
			target, err := filepath.EvalSymlinks(filepath.Join(dir, name))
			flags, ferr := readText(filepath.Join(dir, name, "flags"))
			bits, perr := strconv.ParseUint(flags, 0, 32)
			if err == nil && ferr == nil && perr == nil && strings.HasPrefix(target, "/sys/devices/virtual/net/") && bits&1 == 0 {
				continue
			}
			return nil, nil, fmt.Errorf("unexpected guest network interface %s", name)
		}
		base := filepath.Join(dir, name)
		driver, err := os.Readlink(filepath.Join(base, "device", "driver"))
		if err != nil || filepath.Base(driver) != "e1000" {
			return nil, nil, fmt.Errorf("%s driver %q: %v", name, driver, err)
		}
		b, err := os.ReadFile(filepath.Join(base, "address"))
		mac := strings.TrimSpace(string(b))
		if err != nil || !slices.Contains(expected, mac) || names[mac] != "" {
			return nil, nil, fmt.Errorf("%s unexpected or duplicate address %q: %v", name, mac, err)
		}
		b, err = os.ReadFile(filepath.Join(base, "ifindex"))
		if err != nil {
			return nil, nil, err
		}
		idx, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || idx <= 0 {
			return nil, nil, fmt.Errorf("invalid ifindex on %s: %q", name, b)
		}
		names[mac], indices[mac] = name, idx
	}
	if len(names) != len(expected) {
		return nil, nil, fmt.Errorf("incomplete guest network inventory: %v", names)
	}
	return names, indices, nil
}

func netBootRules(data []byte, expected []string) (map[string]string, error) {
	out := make(map[string]string)
	for line := range strings.SplitSeq(string(data), "\n") {
		if !strings.HasPrefix(line, `SUBSYSTEM=="net",`) {
			continue
		}
		m, n := netBootMAC.FindStringSubmatch(line), netBootName.FindStringSubmatch(line)
		if len(m) != 2 || len(n) != 2 || !slices.Contains(expected, m[1]) ||
			(n[1] != "eth0" && n[1] != "eth1") || out[m[1]] != "" {
			return nil, fmt.Errorf("unexpected persistent network rule: %q", line)
		}
		out[m[1]] = n[1]
	}
	if len(out) != 2 || out[expected[0]] == out[expected[1]] {
		return nil, fmt.Errorf("incomplete persistent mapping: %v", out)
	}
	return out, nil
}

func netBootCommand(ctx context.Context, cmd string, args ...string) error {
	out, err := exec.CommandContext(ctx, cmd, args...).CombinedOutput()
	if len(out) != 0 {
		fmt.Printf("%s", out)
	}
	if err != nil {
		return fmt.Errorf("%s %s: %w", cmd, strings.Join(args, " "), err)
	}
	return nil
}

// Reproduce the two rc.udev starts issued by rc.S.cont and rc.M. The release
// generates the RAM rules in the first pass, then exports them or applies the
// existing flash config in the second pass. Only the stock scripts write rules.
func runStockNetworkBoot(ctx context.Context, expectedMACs ...string) error {
	expected := slices.Clone(expectedMACs)
	slices.Sort(expected)
	if os.Getpid() != 1 || !slices.Equal(expected, []string{"02:a0:c9:74:01:e1", "02:a0:c9:74:01:e2"}) {
		return errors.New("requires guest PID 1 and the two isolated e1000 fixture addresses")
	}
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil || !slices.Contains(strings.Fields(string(cmdline)), "unraid_cli_network_rules_acceptance=1") {
		return errors.New("missing guest network-rules acceptance marker")
	}
	for _, path := range []string{netBootRAM, "/run/udev/control"} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("expected fresh guest before udev bootstrap: %s (%v)", path, err)
		}
	}
	romBefore, err := os.ReadFile(netBootROM)
	hasROM := err == nil
	if !hasROM && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if hasROM {
		if _, err := netBootRules(romBefore, expected); err != nil {
			return fmt.Errorf("saved fixture rules: %w", err)
		}
	}
	if err := netBootCommand(ctx, "/sbin/modprobe", "e1000"); err != nil {
		return err
	}
	if _, _, err := netBootLinks(expected); err != nil {
		return err
	}
	if err := netBootCommand(ctx, "/etc/rc.d/rc.udev", "start"); err != nil {
		return err
	}
	if info, err := os.Stat("/run/udev/control"); err != nil || info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("stock udevd control socket unavailable: %v", err)
	}
	if err := netBootCommand(ctx, "/sbin/udevadm", "settle", "--timeout=120"); err != nil {
		return err
	}
	firstNames, firstIndices, err := netBootLinks(expected)
	if err != nil {
		return err
	}
	fmt.Printf("NETWORK_RULES_UDEV_FIRST names=%v ifindices=%v persistent_config=%t\n", firstNames, firstIndices, hasROM)
	if err := netBootCommand(ctx, "/etc/rc.d/rc.udev", "start"); err != nil {
		return err
	}
	if err := netBootCommand(ctx, "/sbin/udevadm", "settle", "--timeout=120"); err != nil {
		return err
	}
	live, indices, err := netBootLinks(expected)
	if err != nil {
		return err
	}
	for _, path := range []string{netBootRAM, netBootROM} {
		rules, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		names, err := netBootRules(rules, expected)
		if err != nil || !maps.Equal(names, live) {
			return fmt.Errorf("stock %s rules %v, live %v: %v", path, names, live, err)
		}
		if hasROM && path == netBootROM && !bytes.Equal(rules, romBefore) {
			return errors.New("stock boot replaced the persisted two-card config")
		}
		fmt.Printf("NETWORK_RULES_UDEV_FILE path=%s sha256=%x mapping=%v\n", path, sha256.Sum256(rules), names)
	}
	if hasROM {
		// Reprobing e1000 creates new kernel interfaces even when the desired
		// names already agree with the first-stage enumeration.
		for _, mac := range expected {
			if indices[mac] == firstIndices[mac] {
				return fmt.Errorf("stock reload did not recreate e1000 interface %s (ifindex %d)", mac, indices[mac])
			}
		}
	}
	fmt.Printf("NETWORK_RULES_UDEV_READY names=%v ifindices=%v persistent_config=%t\n", live, indices, hasROM)
	return nil
}
