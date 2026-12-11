package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const (
	networkRulesConfig = "/boot/config/network-rules.cfg"
	networkRulesMarker = "/tmp/network-rules.tmp"
)

var ethernetRuleName = regexp.MustCompile(`^eth(0|[1-9][0-9]{0,10})$`)
var ruleNameField = regexp.MustCompile(`(^|,)[ \t]*NAME="([^"]+)"`)
var ruleMACField = regexp.MustCompile(`(^|,)[ \t]*ATTR\{address\}=="([^"]+)"`)

type networkRule struct {
	mac        string
	line       int
	start, end int
}

func networkMAC(s string) (string, bool) {
	addr, err := net.ParseMAC(s)
	if err != nil || len(addr) != 6 || len(s) != 17 || addr[0]&1 != 0 || bytes.Equal(addr, []byte{0, 0, 0, 0, 0, 0}) {
		return "", false
	}
	return addr.String(), true
}

// Keep unrelated rules, comments, field order and the original DOS line endings.
// Only a generated Ethernet rule's NAME value may change.
func ethernetRules(data []byte) (map[string]networkRule, error) {
	rules := make(map[string]networkRule)
	seenMAC := make(map[string]bool)
	for i, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, `SUBSYSTEM=="net",`) {
			continue
		}
		names := ruleNameField.FindAllStringSubmatchIndex(line, -1)
		if len(names) != 1 {
			return nil, errTarget
		}
		start, end := names[0][4], names[0][5]
		name := line[start:end]
		if !ethernetRuleName.MatchString(name) {
			continue
		}
		hw := ruleMACField.FindAllStringSubmatch(line, -1)
		if len(hw) != 1 {
			return nil, errTarget
		}
		mac, ok := networkMAC(hw[0][2])
		if _, dup := rules[name]; !ok || dup || seenMAC[mac] {
			return nil, errTarget
		}
		seenMAC[mac] = true
		rules[name] = networkRule{mac, i, start, end}
	}
	if len(rules) < 2 {
		return nil, errTarget
	}
	return rules, nil
}

func (n NativeNetwork) permanentMAC(ctx context.Context, name string) (string, error) {
	p := n.path(filepath.Join("/sys/class/net", name))
	dev, err := os.Stat(filepath.Join(p, "device"))
	if err != nil || !dev.IsDir() {
		return "", errTarget
	}
	kind, err := file(filepath.Join(p, "addr_assign_type"))
	if err != nil {
		return "", err
	}
	var address string
	if kind == "0" { // NET_ADDR_PERM
		address, err = file(filepath.Join(p, "address"))
	} else {
		// A bond may overwrite a slave's current address. Its permanent
		// hardware address is the identifier in Unraid's boot-time rule.
		var out string
		out, err = n.run.run(ctx, "/usr/sbin/ethtool", "-P", name)
		address = strings.TrimSpace(strings.TrimPrefix(out, "Permanent address: "))
	}
	if err != nil {
		return "", err
	}
	mac, ok := networkMAC(address)
	if !ok {
		return "", errTarget
	}
	return mac, nil
}

type networkRuleState struct {
	source  rulesBackup
	rules   map[string]networkRule
	running map[string]string
	boot    string
	pending bool
}

func (n NativeNetwork) ruleState(ctx context.Context) (networkRuleState, error) {
	var s networkRuleState
	source, err := readRulesFile(n.path(networkRulesConfig))
	if err != nil {
		return s, err
	}
	s.source = source
	s.rules, err = ethernetRules(source.Data)
	if err != nil {
		return s, err
	}
	s.boot, err = file(n.path("/proc/sys/kernel/random/boot_id"))
	if err != nil || s.boot == "" {
		return s, errTarget
	}
	s.running = make(map[string]string)
	for name := range s.rules {
		s.running[name], err = n.permanentMAC(ctx, name)
		if err != nil {
			return s, err
		}
	}
	f, err := os.Lstat(n.path(networkRulesMarker))
	if err == nil {
		if !f.Mode().IsRegular() {
			return s, errTarget
		}
		s.pending = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return s, err
	}
	return s, nil
}

func (n NativeNetwork) RuleVersion(ctx context.Context) (string, error) {
	s, err := n.ruleState(ctx)
	if err != nil {
		return "", err
	}
	state, err := json.Marshal(struct {
		Config   string
		Mode     os.FileMode
		UID, GID int
		Boot     string
		Pending  bool
		Live     map[string]string
	}{s.source.Hash, s.source.Mode, s.source.UID, s.source.GID, s.boot, s.pending, s.running})
	if err != nil {
		return "", err
	}
	return disk.Hash(state), nil
}

func (n NativeNetwork) NetworkRuleStatus(ctx context.Context) (Fields, error) {
	s, err := n.ruleState(ctx)
	if err != nil {
		return Fields{}, err
	}
	values := map[string]string{"boot_id": s.boot, "saved.sha256": s.source.Hash}
	diff := false
	for name, rule := range s.rules {
		values["saved."+name], values["running."+name] = rule.mac, s.running[name]
		if s.running[name] != rule.mac {
			diff = true
		}
	}
	values["reboot_required"] = strconv.FormatBool(s.pending || diff)
	return Fields{values}, nil
}

// Apply only a complete permutation of the existing, physically present NICs.
// The native update.rules.php changes the flash rules and creates the pending
// marker. rc.udev consumes the file during boot; no live interface is renamed.
func (n NativeNetwork) UpdateRules(ctx context.Context, names, macs []string) (Reference, error) {
	if err := authorize(ctx, "network.interface_rules.update", "host"); err != nil {
		return Reference{}, err
	}
	if len(names) != len(macs) || len(names) < 2 {
		return Reference{}, ErrNotApplied
	}
	unlock, err := n.lockRules()
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	defer unlock()
	s, err := n.ruleState(ctx)
	if err != nil || len(names) != len(s.rules) {
		return Reference{}, ErrNotApplied
	}
	desired := make(map[string]string)
	oldByMAC := make(map[string]networkRule)
	liveMACs := make(map[string]bool)
	for name, rule := range s.rules {
		oldByMAC[rule.mac] = rule
		liveMACs[s.running[name]] = true
	}
	lines := strings.Split(string(s.source.Data), "\n")
	for i, name := range names {
		mac, valid := networkMAC(macs[i])
		rule, ok := oldByMAC[mac]
		if _, known := s.rules[name]; !known || !valid || !ok || !liveMACs[mac] || desired[name] != "" {
			return Reference{}, ErrNotApplied
		}
		desired[name] = mac
		delete(oldByMAC, mac)
		line := lines[rule.line]
		lines[rule.line] = line[:rule.start] + name + line[rule.end:]
	}
	out := []byte(strings.Join(lines, "\n"))
	dir, rewind, err := n.rulesCheckpoint(s.source, out)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	if err = n.replaceRules(dir, "apply", s.source, out); err != nil {
		if errors.Is(err, ErrNotApplied) {
			if e := rewind(); e != nil {
				return Reference{}, e
			}
		}
		return Reference{}, err
	}
	if err = n.markRulesPending(); err != nil {
		return Reference{}, err
	}
	observed, err := n.ruleState(ctx)
	expected := s.source
	expected.Hash = disk.Hash(out)
	if err != nil || observed.boot != s.boot || !observed.pending || !expected.matches(observed.source) || !maps.Equal(observed.running, s.running) {
		return Reference{}, errors.New("saved interface rules could not be verified")
	}
	return Reference{Ref: observed.source.Hash}, nil
}
