package catalog

import (
	"errors"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

var secondaryNIC = regexp.MustCompile("^eth[1-9][0-9]{0,3}$")
var physicalNIC = regexp.MustCompile("^eth(0|[1-9][0-9]{0,3})$")
var bindingDevice = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$")

func addNetworkInterfaceWrites(write func(string, string, map[string]Schema, []string, string)) {
	address := pattern("^[0-9a-f:.]+/[0-9]{1,3}$")
	write("network.interface.update", "interface", map[string]Schema{"address": address, "mtu": {Type: "integer", Minimum: 68, Maximum: 9198}, "confirm": Bool}, []string{"confirm"}, "Selected Ethernet interface address or MTU in network.cfg, emhttp and the kernel. A changed configuration has a console recovery script in the receipt.")
	vlan := Schema{Type: "integer", Minimum: 1, Maximum: 4094}
	write("network.vlan.add", "interface", map[string]Schema{"vlan_id": vlan, "address": address}, []string{"vlan_id"}, "New tagged VLAN on the selected parent, read back from saved settings, emhttp and kernel link state.")
	write("network.vlan.remove", "interface", map[string]Schema{"vlan_id": vlan, "confirm": Bool}, []string{"vlan_id", "confirm"}, "Absence of the selected unused VLAN from saved settings, emhttp and the kernel.")
	member := pattern(secondaryNIC.String())
	members := Schema{Type: "array", Items: &member, MaxItems: 128}
	write("network.bond.update", "interface", map[string]Schema{"previous_members": members, "members": members, "mode": {Type: "integer", Maximum: 6}}, []string{"previous_members", "members", "mode"}, "Exact membership and mode of a secondary bond in network.cfg, emhttp and the kernel. An empty membership disables the bond.")
	write("network.bridge.update", "interface", map[string]Schema{"previous_members": members, "members": members}, []string{"previous_members", "members"}, "Exact membership of a secondary bridge in network.cfg, emhttp and kernel link state. An empty membership disables the bridge.")
	selectors := Schema{Type: "array", Items: &Str, MaxItems: 128}
	write("network.network_extra.update", "host", map[string]Schema{"include": selectors, "exclude": selectors}, []string{"include", "exclude"}, "Saved interface and address selection, WebUI bind list, nginx listeners and running services' generated bindings.")
}

// NetworkStrings decodes a string array after the action input schema has validated it.
func NetworkStrings(m M, key string) []string {
	rows := m[key].([]any)
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.(string)
	}
	return out
}

// NetworkTopologyTargets returns the complete grant, including removed ports and the logical device.
func NetworkTopologyTargets(action, target string, previous, members []string) ([]string, error) {
	bad := errors.New("invalid network topology")
	if !secondaryNIC.MatchString(target) {
		return nil, bad
	}
	var group string
	switch action {
	case "network.bond.update":
		group = "bond" + target[3:]
	case "network.bridge.update":
		group = "br" + target[3:]
	default:
		return nil, bad
	}
	others := map[string]bool{}
	for _, ports := range [][]string{previous, members} {
		if len(ports) > 128 || (len(ports) > 0 && ports[0] != target) {
			return nil, bad
		}
		seen := map[string]bool{}
		for _, name := range ports {
			if !secondaryNIC.MatchString(name) || seen[name] {
				return nil, bad
			}
			seen[name] = true
			if name != target {
				others["interface:"+name] = true
			}
		}
	}
	return append([]string{"interface:" + target, "interface:" + group}, slices.Sorted(maps.Keys(others))...), nil
}

func (a Action) networkInterfaceTargets(m M) ([]string, error) {
	bad := errors.New("invalid network interface input")
	if a.ID == "network.network_extra.update" {
		seen := map[string]bool{}
		for _, field := range []string{"include", "exclude"} {
			selectors := NetworkStrings(m, field)
			if len(strings.Join(selectors, " ")) > 2048 {
				return nil, bad
			}
			for _, name := range selectors {
				ip, e := netip.ParseAddr(name)
				valid := bindingDevice.MatchString(name) && strings.Count(name, ".") <= 1
				if e == nil {
					valid = ip.IsGlobalUnicast() && !ip.Is4In6() && ip.Zone() == "" && ip.String() == name
				}
				if !valid || seen[name] {
					return nil, bad
				}
				seen[name] = true
			}
		}
		return []string{"host"}, nil
	}
	target := m["target"].(string)
	switch a.ID {
	case "network.bond.update", "network.bridge.update":
		if mode, ok := m["mode"].(float64); ok && mode < 0 {
			return nil, bad
		}
		return NetworkTopologyTargets(a.ID, target, NetworkStrings(m, "previous_members"), NetworkStrings(m, "members"))
	case "network.interface.update", "network.vlan.add", "network.vlan.remove":
		if !physicalNIC.MatchString(target) || (a.ID != "network.vlan.add" && m["confirm"] != true) || (a.ID == "network.interface.update" && m["address"] == nil && m["mtu"] == nil) {
			return nil, bad
		}
		if s, ok := m["address"].(string); ok {
			p, e := netip.ParsePrefix(s)
			if e != nil || p.String() != s || p.Bits() == 0 || !p.Addr().IsGlobalUnicast() || p.Addr().Is4In6() {
				return nil, bad
			}
		}
		return []string{"interface:" + target}, nil
	default:
		return nil, bad
	}
}
