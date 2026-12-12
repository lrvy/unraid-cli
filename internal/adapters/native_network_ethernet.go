package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	ethernetUpdate = "network.interface.update"
	vlanAdd        = "network.vlan.add"
	vlanRemove     = "network.vlan.remove"
)

type EthernetChange struct {
	Address   string
	MTU, VLAN int
	Confirm   bool
}

type ethernetPlan struct {
	iface, target string
	index, slot   int
	prefix        netip.Prefix
	before, next  []byte
	previous      map[string]ethernetDevice
	beforeINI     map[string]string
	vlans         map[int]int // VLAN ID -> persisted slot
}

func ethernetVLANs(f map[string]string, index int) (map[int]int, error) {
	count := 1
	if raw := f[fmt.Sprintf("VLANS[%d]", index)]; raw != "" {
		v, e := strconv.Atoi(raw)
		if e != nil || v < 1 || v > 4095 {
			return nil, errTarget
		}
		count = v
	}
	vlans := map[int]int{}
	for j := 1; j < count; j++ {
		raw := f[fmt.Sprintf("VLANID[%d,%d]", index, j)]
		v, e := strconv.Atoi(raw)
		if e != nil || v < 1 || v > 4094 || strconv.Itoa(v) != raw || vlans[v] != 0 {
			return nil, errTarget
		}
		vlans[v] = j
	}
	for k := range f {
		_, rest, ok := strings.Cut(k, fmt.Sprintf("[%d,", index))
		if !ok {
			continue
		}
		slot, e := strconv.Atoi(strings.TrimSuffix(rest, "]"))
		if e != nil || slot < 1 || slot >= count {
			return nil, errTarget
		}
	}
	return vlans, nil
}
func vlanSuffix(i, j int) string {
	if j == 0 {
		return fmt.Sprintf("[%d]", i)
	}
	return fmt.Sprintf("[%d,%d]", i, j)
}
func (p ethernetPlan) configureAddress(f, changes map[string]string, ctx context.Context, address string) (netip.Prefix, error) {
	prefix, e := netip.ParsePrefix(address)
	if e != nil || prefix.String() != address || prefix.Bits() == 0 || !prefix.Addr().IsGlobalUnicast() || prefix.Addr().Is4In6() {
		return netip.Prefix{}, errTarget
	}
	peer, ok := ctx.Value(networkPeerKey{}).(netip.Addr)
	if !ok || prefix.Contains(peer.Unmap()) {
		return netip.Prefix{}, errTarget
	}
	for name, d := range p.previous {
		for _, a := range d.Addresses {
			addr, e := netip.ParseAddr(a.Local)
			if e != nil {
				return netip.Prefix{}, errTarget
			}
			if addr == prefix.Addr() && name != p.target {
				return netip.Prefix{}, errTarget
			}
			if name != p.target && a.Scope == "global" && prefix.Overlaps(netip.PrefixFrom(addr, a.PrefixLen)) {
				return netip.Prefix{}, errTarget
			}
		}
	}
	suffix := vlanSuffix(p.index, p.slot)
	protocol := f["PROTOCOL"+suffix]
	if protocol != "" && protocol != "ipv4" && protocol != "ipv6" && protocol != "ipv4+ipv6" {
		return netip.Prefix{}, errTarget
	}
	iptag := ""
	mask := net.IP(net.CIDRMask(prefix.Bits(), 32)).String()
	proto := "ipv4"
	if prefix.Addr().Is6() {
		iptag = "6"
		mask = strconv.Itoa(prefix.Bits())
		proto = "ipv6"
	}
	if protocol == "" && p.slot == 0 {
		protocol = "ipv4"
	} // default in rc.inet1
	if protocol != "" && protocol != proto {
		proto = "ipv4+ipv6"
	}
	if gw := f["GATEWAY"+iptag+suffix]; gw != "" {
		gateway, e := netip.ParseAddr(gw)
		if e != nil || !prefix.Contains(gateway) && !gateway.IsLinkLocalUnicast() {
			return netip.Prefix{}, errTarget
		}
	}
	changes["PROTOCOL"+suffix] = proto
	changes["USE_DHCP"+iptag+suffix] = "no"
	changes["IPADDR"+iptag+suffix] = prefix.Addr().String()
	changes["NETMASK"+iptag+suffix] = mask
	return prefix, nil
}

// rc.inet1 removes all matching VLAN links during a port stop. Refuse any
// unconfigured VLAN, unexpected master or dependent device on the physical NIC.
func (p ethernetPlan) checkLinks(n NativeNetwork, ds map[string]ethernetDevice, vlans map[int]int) error {
	base := ds[p.iface]
	if base.Name == "" || base.Master != "" || base.Link != "" || base.Info.Kind != "" || !slices.Contains(base.Flags, "UP") || !slices.Contains(base.Flags, "LOWER_UP") {
		return errTarget
	}
	vhost := "vhost" + strings.TrimPrefix(p.iface, "eth")
	children := map[string]bool{p.iface: true}
	for id := range vlans {
		name := p.iface + "." + strconv.Itoa(id)
		d, ok := ds[name]
		if !ok || d.Info.Kind != "vlan" || d.Info.Data.ID != id || d.Link != p.iface || d.Master != "" || !slices.Contains(d.Flags, "UP") {
			return errTarget
		}
		children[name] = true
	}
	for name, d := range ds {
		if strings.HasPrefix(name, p.iface+".") && !children[name] {
			return errTarget
		}
		if children[name] {
			continue
		}
		if d.Master != "" && children[d.Master] {
			return errTarget
		}
		if children[d.Link] || name == vhost || strings.HasPrefix(name, vhost+".") {
			if !children[d.Link] || !n.idleNativeTap(d, ds) {
				return errTarget
			}
		}
	}
	return nil
}
func (n NativeNetwork) ethernetINI(name string) (map[string]string, error) {
	s, e := file(n.path("/var/local/emhttp/network.ini"))
	if e != nil {
		return nil, e
	}
	section := parseINI(s)[name]
	if section == nil {
		return nil, errTarget
	}
	return section, nil
}

func (n NativeNetwork) ethernetPlan(ctx context.Context, action, iface string, in EthernetChange) (p ethernetPlan, err error) {
	p.iface = iface
	p.target = iface
	if !ethernetName.MatchString(iface) || !ethernetRuleName.MatchString(iface) {
		return p, errTarget
	}
	if in.MTU < 0 || in.MTU > 9198 || in.MTU > 0 && in.MTU < 68 {
		return p, errTarget
	}
	if action == ethernetUpdate {
		if !in.Confirm || in.VLAN != 0 || in.Address == "" && in.MTU == 0 {
			return p, errTarget
		}
	} else if action == vlanAdd || action == vlanRemove {
		if in.VLAN < 1 || in.VLAN > 4094 || in.MTU != 0 || action == vlanRemove && (in.Address != "" || !in.Confirm) {
			return p, errTarget
		}
		p.target = iface + "." + strconv.Itoa(in.VLAN)
	} else {
		return p, errTarget
	}
	hardware, e := os.Stat(n.path("/sys/class/net/" + iface + "/device"))
	if e != nil || !hardware.IsDir() {
		return p, errTarget
	}
	p.before, err = regular(n.path(ethernetConfig))
	if err != nil {
		return p, err
	}
	p.index, err = n.ethernetIndex(p.before, iface)
	if err != nil {
		return p, err
	}
	f, err := ethernetFields(p.before)
	if err != nil {
		return p, err
	}
	suffix := vlanSuffix(p.index, 0)
	if f["IFNAME"+suffix] != iface || f["BONDNICS"+suffix] != "" || f["BRNICS"+suffix] != "" {
		return p, errTarget
	}
	p.vlans, err = ethernetVLANs(f, p.index)
	if err != nil {
		return p, err
	}
	p.previous, err = n.ethernetDevices(ctx)
	if err != nil || p.checkLinks(n, p.previous, p.vlans) != nil {
		return p, errTarget
	}
	p.beforeINI, err = n.ethernetINI(iface)
	if err != nil {
		return p, err
	}
	for id, j := range p.vlans {
		if p.beforeINI[fmt.Sprintf("VLANID:%d", j)] != strconv.Itoa(id) {
			return p, errTarget
		}
	}
	changes := map[string]string{}
	var remove []string
	switch action {
	case ethernetUpdate:
		if in.MTU != 0 {
			changes["MTU"+suffix] = strconv.Itoa(in.MTU)
			changes["USE_MTU"+suffix] = "on"
		}
	case vlanAdd:
		if p.vlans[in.VLAN] != 0 {
			return p, errTarget
		}
		p.slot = len(p.vlans) + 1
		slot := vlanSuffix(p.index, p.slot)
		changes["VLANID"+slot] = strconv.Itoa(in.VLAN)
		changes["VLANS"+suffix] = strconv.Itoa(p.slot + 1)
		changes["PROTOCOL"+slot] = "ipv4"
	case vlanRemove:
		p.slot = p.vlans[in.VLAN]
		if p.slot == 0 {
			return p, errTarget
		}
		for j := p.slot; j <= len(p.vlans); j++ {
			from := vlanSuffix(p.index, j)
			for k, v := range f {
				if strings.HasSuffix(k, from) {
					remove = append(remove, k)
					if j > p.slot {
						changes[strings.TrimSuffix(k, from)+vlanSuffix(p.index, j-1)] = v
					}
				}
			}
		}
		if len(p.vlans) == 1 {
			remove = append(remove, "VLANS"+suffix)
		} else {
			changes["VLANS"+suffix] = strconv.Itoa(len(p.vlans))
		}
	}
	if in.Address != "" {
		p.prefix, err = p.configureAddress(f, changes, ctx, in.Address)
		if err != nil {
			return p, err
		}
	}
	mtu := p.previous[iface].MTU
	if in.MTU > 0 {
		mtu = in.MTU
	}
	if mtu < 1280 {
		for _, proto := range []string{f["PROTOCOL"+suffix], changes["PROTOCOL"+vlanSuffix(p.index, p.slot)]} {
			if strings.Contains(proto, "ipv6") {
				return p, errTarget
			}
		}
	}
	p.next, err = ethernetPatch(p.before, changes, remove)
	return p, err
}
func (n NativeNetwork) ChangeEthernet(ctx context.Context, action, iface string, in EthernetChange) (Reference, error) {
	if e := authorize(ctx, action, "interface:"+iface); e != nil {
		return Reference{}, e
	}
	p, e := n.ethernetPlan(ctx, action, iface, in)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	beforeVersion := func(c context.Context) error {
		ds, e := n.ethernetDevices(c)
		if e != nil || p.checkLinks(n, ds, p.vlans) != nil {
			return errTarget
		}
		for name, old := range p.previous {
			if name == iface || strings.HasPrefix(name, iface+".") {
				if ds[name].stable() != old.stable() {
					return errTarget
				}
			}
		}
		ini, e := n.ethernetINI(iface)
		if e != nil {
			return e
		}
		for k, v := range p.beforeINI {
			if ini[k] != v {
				return errTarget
			}
		}
		return nil
	}
	after := func(c context.Context) error {
		ds, e := n.ethernetDevices(c)
		if e != nil {
			return e
		}
		f, e := ethernetFields(p.next)
		if e != nil {
			return e
		}
		vlans, e := ethernetVLANs(f, p.index)
		if e != nil || p.checkLinks(n, ds, vlans) != nil {
			return errTarget
		}
		ini, e := n.ethernetINI(iface)
		if e != nil {
			return e
		}
		for id, j := range vlans {
			if ini[fmt.Sprintf("VLANID:%d", j)] != strconv.Itoa(id) {
				return errTarget
			}
		}
		for k, v := range ini {
			if strings.HasPrefix(k, "VLANID:") {
				id, err := strconv.Atoi(v)
				slot, err2 := strconv.Atoi(strings.TrimPrefix(k, "VLANID:"))
				if err != nil || err2 != nil || slot <= 0 || vlans[id] != slot {
					return errTarget
				}
			}
		}
		if in.MTU != 0 && (ds[iface].MTU != in.MTU || ini["MTU"] != strconv.Itoa(in.MTU)) {
			return errTarget
		}
		if p.prefix.IsValid() {
			tag := ""
			if p.prefix.Addr().Is6() {
				tag = "6"
			}
			if ini[fmt.Sprintf("IPADDR%s:%d", tag, p.slot)] != p.prefix.Addr().String() {
				return errTarget
			}
			if e = n.ethernetAddressReady(c, ds, p.target, p.prefix); e != nil {
				return e
			}
		}
		return nil
	}
	if action == vlanRemove && n.vlanIdle(ctx, p.previous[p.target]) != nil {
		return Reference{}, ErrNotApplied
	}
	if bytes.Equal(p.before, p.next) {
		if n.ethernetSafe(ctx, iface, []string{iface}) != nil || after(ctx) != nil {
			return Reference{}, ErrNotApplied
		}
		return Reference{Ref: iface}, nil
	}
	return n.applyEthernet(ctx, iface, p.before, p.next, []string{iface}, []string{iface}, after, beforeVersion)
}

// Check service endpoints, device-bound policy rules, and non-kernel routes
// before removing the VLAN. Connected and local routes disappear with its IPs.
func (n NativeNetwork) vlanIdle(ctx context.Context, d ethernetDevice) error {
	addresses := map[netip.Addr]bool{}
	for _, a := range d.Addresses {
		addr, e := netip.ParseAddr(a.Local)
		if e != nil {
			return errTarget
		}
		addresses[addr.Unmap()] = true
	}
	raw, e := n.run.run(ctx, "/sbin/ss", "-H", "-n", "-a", "-t", "-u")
	if e != nil {
		return e
	}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		cols := strings.Fields(line)
		if len(cols) < 6 {
			return errTarget
		}
		host, _, err := net.SplitHostPort(cols[4])
		if err != nil {
			return errTarget
		}
		if host == "*%"+d.Name {
			return errTarget
		}
		if host == "*" || strings.HasPrefix(host, "*%") {
			continue
		}
		addr, err := netip.ParseAddr(host)
		if err != nil {
			return errTarget
		}
		if addr.Zone() == d.Name || addresses[addr.WithZone("").Unmap()] {
			return errTarget
		}
	}
	for _, family := range []string{"-4", "-6"} {
		for _, what := range []string{"route", "rule"} {
			args := []string{"-j", family, what, "show"}
			if what == "route" {
				args = append(args, "table", "all")
			}
			raw, e = n.run.run(ctx, "/sbin/ip", args...)
			if e != nil {
				return e
			}
			var rows []struct {
				Dev, Gateway, Protocol, IIF, OIF, IifName, OifName string
				Nexthops                                           []struct{ Dev string }
			}
			if json.Unmarshal([]byte(raw), &rows) != nil || rows == nil {
				return errTarget
			}
			for _, r := range rows {
				if r.Dev == d.Name && (r.Protocol != "kernel" || r.Gateway != "") || r.IIF == d.Name || r.OIF == d.Name || r.IifName == d.Name || r.OifName == d.Name {
					return errTarget
				}
				for _, h := range r.Nexthops {
					if h.Dev == d.Name {
						return errTarget
					}
				}
			}
		}
	}
	return nil
}

// A successful IPv6 add may still be undergoing duplicate address detection.
func (n NativeNetwork) ethernetAddressReady(ctx context.Context, devices map[string]ethernetDevice, target string, prefix netip.Prefix) error {
	limit, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		tentative := false
		for _, a := range devices[target].Addresses {
			ip, e := netip.ParseAddr(a.Local)
			if e != nil {
				return errTarget
			}
			if ip == prefix.Addr() && a.PrefixLen == prefix.Bits() {
				if a.DADFailed {
					return errTarget
				}
				if !a.Tentative {
					return nil
				}
				tentative = true
			}
		}
		if !tentative {
			return errTarget
		}
		select {
		case <-limit.Done():
			return limit.Err()
		case <-time.After(100 * time.Millisecond):
		}
		var e error
		devices, e = n.ethernetDevices(limit)
		if e != nil {
			return e
		}
	}
}
