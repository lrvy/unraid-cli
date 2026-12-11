package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

const bondAction = "network.bond.update"
const bridgeAction = "network.bridge.update"

var indexedConfigLine = regexp.MustCompile(`^[ \t]*([A-Z][A-Z_0-9]*)\[([0-9]+)(,[0-9]+)?\]=`)

type topologyLayout struct {
	action, target, group               string
	previous, members, affected, grants []string
	channel, nics, name, other          string
}

func topologyLayoutFor(action, target string, previous, members []string) (topologyLayout, error) {
	l := topologyLayout{action: action, target: target, previous: previous, members: members}
	keys, err := catalog.NetworkTopologyTargets(action, target, previous, members)
	if err != nil {
		return l, err
	}
	l.grants = keys
	for _, k := range keys {
		l.affected = append(l.affected, strings.TrimPrefix(k, "interface:"))
	}
	l.group = l.affected[1]
	if action == bondAction {
		l.channel, l.nics, l.name, l.other = "BONDING", "BONDNICS", "BONDNAME", "BRNICS"
	} else {
		l.channel, l.nics, l.name, l.other = "BRIDGING", "BRNICS", "BRNAME", "BONDNICS"
	}
	return l, nil
}

type networkTopologyState struct {
	config   []byte
	index    int
	oldMode  int
	hardware map[string]string
	links    map[string]ethernetDevice
}

func equalMembers(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func (n NativeNetwork) checkTopologyRuntime(l topologyLayout, links map[string]ethernetDevice, members []string, mode int) error {
	top, present := links[l.group]
	if present != (len(members) > 0) {
		return errTarget
	}
	var actual []string
	parentIndex := make(map[int]bool)
	tapNames := make(map[string]bool)
	for _, name := range l.affected {
		tapNames["vhost"+strings.TrimLeft(name, "ethbondr")] = true
		link, ok := links[name]
		if !ok && name != l.group {
			return errTarget
		}
		if ok {
			parentIndex[link.Index] = true
		}
		if link.Master != "" && link.Master != l.group {
			return errTarget
		}
	}
	for _, link := range links {
		if link.Master == l.group {
			actual = append(actual, link.Name)
		}
		if slices.Contains(l.affected, link.Link) || parentIndex[link.LowerIndex] || tapNames[link.Name] {
			if !slices.Contains(l.affected, link.Link) || !n.idleNativeTap(link, links) {
				return errTarget
			}
		}
	}
	if !equalMembers(members, actual) {
		return errTarget
	}
	if !present {
		return nil
	}
	path := "/sys/class/net/" + l.group
	if l.action == bridgeAction {
		stp, e := file(n.path(path + "/bridge/stp_state"))
		fd, e2 := file(n.path(path + "/bridge/forward_delay"))
		if top.Info.Kind != "bridge" || e != nil || e2 != nil || stp != "0" || fd != "0" {
			return errTarget
		}
	} else {
		m, e := file(n.path(path + "/bonding/mode"))
		miimon, e2 := file(n.path(path + "/bonding/miimon"))
		slaves, e3 := file(n.path(path + "/bonding/slaves"))
		info := strings.Fields(m)
		if mode == 1 || mode == 5 || mode == 6 {
			primary, e := file(n.path(path + "/bonding/primary"))
			if e != nil || primary != members[0] {
				return errTarget
			}
		}
		if top.Info.Kind != "bond" || e != nil || e2 != nil || e3 != nil || len(info) != 2 || info[1] != strconv.Itoa(mode) || miimon != "100" || !equalMembers(members, strings.Fields(slaves)) {
			return errTarget
		}
	}
	return nil
}

func topologySaved(config []byte, l topologyLayout, index int, expected []string, mode int) error {
	fields, err := ethernetFields(config)
	if err != nil {
		return err
	}
	suffix := fmt.Sprintf("[%d]", index)
	logical := l.target
	if len(expected) > 0 {
		logical = l.group
	}
	if fields["IFNAME"+suffix] != logical || !slices.Equal(strings.Fields(fields[l.nics+suffix]), expected) || fields[l.other+suffix] != "" || fields["VLANS"+suffix] != "" {
		return errTarget
	}
	if len(expected) == 0 {
		return nil
	}
	if fields[l.name+suffix] != l.group {
		return errTarget
	}
	if l.action == bondAction && (fields["BONDING_MODE"+suffix] != strconv.Itoa(mode) || fields["BONDING_MIIMON"+suffix] != "100") {
		return errTarget
	}
	stp := fields["BRSTP"+suffix]
	if l.action == bridgeAction && (stp != "no" && stp != "0" || fields["BRFD"+suffix] != "0") {
		return errTarget
	}
	return nil
}

func (n NativeNetwork) topologyEmhttp(l topologyLayout, members []string, mode int) error {
	b, err := regular(n.path("/var/local/emhttp/network.ini"))
	if err != nil {
		return err
	}
	fields := parseINI(string(b))[l.target]
	enabled := "no"
	if len(members) > 0 {
		enabled = "yes"
	}
	if fields[l.channel] != enabled || fields[l.other] != "" || fields["TYPE"] != "access" || !slices.Equal(strings.Fields(strings.ReplaceAll(fields[l.nics], ",", " ")), members) {
		return errTarget
	}
	if len(members) > 0 {
		if fields[l.name] != l.group {
			return errTarget
		}
		if l.action == bondAction && (fields["BONDING_MODE"] != strconv.Itoa(mode) || fields["BONDING_MIIMON"] != "100") {
			return errTarget
		}
		if l.action == bridgeAction && ((fields["BRSTP"] != "0" && fields["BRSTP"] != "no") || fields["BRFD"] != "0") {
			return errTarget
		}
	}
	return nil
}

func (n NativeNetwork) topologyPaths(ctx context.Context, l topologyLayout) error {
	peer, e := n.peerDevice(ctx)
	if e != nil || (peer != "lo" && !ethernetName.MatchString(peer)) {
		return errTarget
	}
	for _, family := range []string{"-4", "-6"} {
		out, e := n.run.run(ctx, "/sbin/ip", "-j", family, "route", "show", "table", "all", "exact", "default")
		if e != nil {
			return e
		}
		var rows []struct {
			Dev  string `json:"dev"`
			Next []struct {
				Dev string `json:"dev"`
			} `json:"nexthops"`
			NHID int `json:"nhid"`
		}
		if json.Unmarshal([]byte(out), &rows) != nil || rows == nil {
			return errTarget
		}
		for _, row := range rows {
			if row.NHID != 0 && row.Dev == "" && len(row.Next) == 0 {
				return errTarget
			}
			paths := []string{row.Dev}
			for _, v := range row.Next {
				paths = append(paths, v.Dev)
			}
			for _, dev := range paths {
				for _, name := range l.affected {
					if dev == name || strings.HasPrefix(dev, name+".") {
						return errTarget
					}
				}
			}
		}
	}
	return nil
}
func (n NativeNetwork) topologyRead(ctx context.Context, l topologyLayout) (networkTopologyState, error) {
	var s networkTopologyState
	if err := n.ethernetSafe(ctx, l.target, l.affected); err != nil {
		return s, err
	}
	if err := n.topologyPaths(ctx, l); err != nil {
		return s, err
	}
	var err error
	s.config, err = regular(n.path(ethernetConfig))
	if err != nil {
		return s, err
	}
	s.index, err = n.ethernetIndex(s.config, l.target)
	if err != nil {
		return s, err
	}
	if l.action == bondAction && len(l.previous) > 0 {
		v := parseINI(string(s.config))[""][fmt.Sprintf("BONDING_MODE[%d]", s.index)]
		s.oldMode, err = strconv.Atoi(v)
		if err != nil || s.oldMode < 0 || s.oldMode > 6 {
			return s, errTarget
		}
	}
	if err = topologySaved(s.config, l, s.index, l.previous, s.oldMode); err != nil {
		return s, err
	}
	if err = n.topologyEmhttp(l, l.previous, s.oldMode); err != nil {
		return s, err
	}
	s.links, err = n.ethernetDevices(ctx)
	if err != nil {
		return s, err
	}
	if err = n.checkTopologyRuntime(l, s.links, l.previous, s.oldMode); err != nil {
		return s, err
	}
	s.hardware = make(map[string]string)
	for _, name := range l.affected {
		if name == l.group {
			continue
		}
		s.hardware[name], err = n.permanentMAC(ctx, name)
		if err != nil {
			return s, err
		}
		if name != l.target && !slices.Contains(l.previous, name) {
			for _, a := range s.links[name].Addresses {
				if a.Scope == "global" {
					return s, errTarget
				}
			}
		}
	}
	return s, nil
}

func (n NativeNetwork) TopologyVersion(ctx context.Context, action, target string, previous, members []string) (string, error) {
	l, err := topologyLayoutFor(action, target, previous, members)
	if err != nil {
		return "", err
	}
	s, err := n.topologyRead(ctx, l)
	if err != nil {
		return "", err
	}
	if _, _, _, err = topologyConfig(s, l, 0); err != nil {
		return "", err
	}
	indices := make(map[string]int)
	for _, name := range l.affected {
		indices[name] = s.links[name].Index
	}
	ids, err := json.Marshal(struct {
		MACs    map[string]string
		Indices map[string]int
	}{s.hardware, indices})
	if err != nil {
		return "", err
	}
	boot, err := file(n.path("/proc/sys/kernel/random/boot_id"))
	if err != nil || boot == "" {
		return "", errTarget
	}
	return hash(boot + "\n" + string(ids) + "\n" + string(s.config)), nil
}

// A dedicated IFNAME row cannot stay configured when the NIC becomes a
// member. Mirror netconfig's compact index assignment, including two-index
// VLAN fields on unrelated interfaces, and leave global fields untouched.
func topologyConfig(s networkTopologyState, l topologyLayout, mode int) ([]byte, []string, []string, error) {
	fields, err := ethernetFields(s.config)
	if err != nil {
		return nil, nil, nil, err
	}
	total, err := strconv.Atoi(fields["SYSNICS"])
	if err != nil || total < 1 || total > 256 || s.index <= 0 || s.index >= total {
		return nil, nil, nil, errTarget
	}
	byIndex := make(map[int]int)
	seen := make(map[string]bool)
	var stop []string
	oldLogical, newLogical := l.target, l.target
	if len(l.previous) > 0 {
		oldLogical = l.group
	}
	if len(l.members) > 0 {
		newLogical = l.group
	}
	stop = append(stop, oldLogical)
	nextIndex := 0
	for i := 0; i < total; i++ {
		suf := fmt.Sprintf("[%d]", i)
		name := fields["IFNAME"+suf]
		if name == "" || seen[name] {
			return nil, nil, nil, errTarget
		}
		seen[name] = true
		if i != s.index && slices.Contains(l.members, name) {
			// A disconnected NIC can still have a static address, gateway, or
			// pending DHCP assignment which netconfig would otherwise discard.
			for _, key := range []string{"BRNICS", "BONDNICS", "VLANS", "IPADDR", "IPADDR6", "GATEWAY", "GATEWAY6"} {
				if fields[key+suf] != "" {
					return nil, nil, nil, errTarget
				}
			}
			if fields["USE_DHCP"+suf] == "yes" || fields["USE_DHCP6"+suf] == "yes" {
				return nil, nil, nil, errTarget
			}
			byIndex[i] = -1
			stop = append(stop, name)
			continue
		}
		if i != s.index {
			for _, k := range []string{"BONDNICS", "BRNICS"} {
				for _, member := range strings.Fields(fields[k+suf]) {
					if slices.Contains(l.affected, member) {
						return nil, nil, nil, errTarget
					}
				}
			}
		}
		byIndex[i] = nextIndex
		nextIndex++
	}
	var out strings.Builder
	for line := range strings.SplitAfterSeq(string(s.config), "\n") {
		m := indexedConfigLine.FindStringSubmatchIndex(line)
		if m == nil {
			out.WriteString(line)
			continue
		}
		old, err := strconv.Atoi(line[m[4]:m[5]])
		if err != nil {
			return nil, nil, nil, errTarget
		}
		i, ok := byIndex[old]
		if !ok {
			return nil, nil, nil, errTarget
		}
		if i < 0 {
			continue
		}
		out.WriteString(line[:m[4]] + strconv.Itoa(i) + line[m[5]:])
	}
	suffix := fmt.Sprintf("[%d]", byIndex[s.index])
	change := map[string]string{"SYSNICS": strconv.Itoa(nextIndex), "IFNAME" + suffix: newLogical}
	var remove []string
	keys := []string{l.nics, l.name}
	if l.action == bondAction {
		keys = append(keys, "BONDING_MODE", "BONDING_MIIMON")
	} else {
		keys = append(keys, "BRSTP", "BRFD")
	}
	if len(l.members) == 0 {
		for _, key := range keys {
			remove = append(remove, key+suffix)
		}
	} else {
		change[l.nics+suffix] = strings.Join(l.members, " ")
		change[l.name+suffix] = l.group
		if l.action == bondAction {
			change["BONDING_MODE"+suffix] = strconv.Itoa(mode)
			change["BONDING_MIIMON"+suffix] = "100"
		} else {
			change["BRSTP"+suffix] = "no"
			change["BRFD"+suffix] = "0"
		}
	}
	next, err := ethernetPatch([]byte(out.String()), change, remove)
	return next, stop, []string{newLogical}, err
}

func (n NativeNetwork) topologyVerify(ctx context.Context, l topologyLayout, expected []string, mode int) error {
	b, err := regular(n.path(ethernetConfig))
	if err != nil {
		return err
	}
	i, err := n.ethernetIndex(b, l.target)
	if err != nil {
		return err
	}
	if err := topologySaved(b, l, i, expected, mode); err != nil {
		return err
	}
	links, err := n.ethernetDevices(ctx)
	if err != nil {
		return err
	}
	if err = n.checkTopologyRuntime(l, links, expected, mode); err != nil {
		return err
	}
	return n.topologyEmhttp(l, expected, mode)
}

func (n NativeNetwork) UpdateTopology(ctx context.Context, action, target string, previous, members []string, mode int) (Reference, error) {
	l, err := topologyLayoutFor(action, target, previous, members)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	if err = authorize(ctx, action, l.grants...); err != nil {
		return Reference{}, err
	}
	if (action == bondAction && (mode < 0 || mode > 6)) || (action == bridgeAction && mode != 0) {
		return Reference{}, ErrNotApplied
	}
	s, err := n.topologyRead(ctx, l)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	if slices.Equal(previous, members) && (len(members) == 0 || action != bondAction || mode == s.oldMode) {
		return Reference{Ref: hash(string(s.config))}, nil
	}
	next, stop, start, err := topologyConfig(s, l, mode)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	verify := func(ctx context.Context) error { return n.topologyVerify(ctx, l, l.members, mode) }
	restore := func(ctx context.Context) error {
		actual, e := n.topologyRead(ctx, l)
		if e != nil {
			return e
		}
		if !maps.Equal(actual.hardware, s.hardware) {
			return errTarget
		}
		return nil
	}
	return n.applyEthernet(ctx, l.target, s.config, next, stop, start, verify, restore)
}
