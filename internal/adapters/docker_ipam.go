package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

type dockerIPAMLink struct {
	Name      string   `json:"ifname"`
	Index     int      `json:"ifindex"`
	MAC       string   `json:"address"`
	Master    string   `json:"master"`
	Flags     []string `json:"flags"`
	Addresses []struct {
		Local, Scope                                string
		Length                                      int `json:"prefixlen"`
		Secondary, Deprecated, Tentative, DADFailed bool
	} `json:"addr_info"`
}

type dockerIPAMRoute struct{ Dst, Dev, Gateway, Type string }

type dockerIPAMState struct {
	Config, NetworkFile, NetworkINI, WirelessINI string
	Mode                                         uint32
	UID, GID                                     int
	Array                                        string
	Links                                        []dockerIPAMLink
	V4, V6                                       []dockerIPAMRoute
}

func (d *Docker) ipamInventory(ctx context.Context, s *dockerIPAMState) error {
	for _, cmd := range []struct {
		args []string
		out  any
	}{
		{[]string{"-j", "address", "show"}, &s.Links},
		{[]string{"-j", "-4", "route", "show"}, &s.V4},
		{[]string{"-j", "-6", "route", "show"}, &s.V6},
	} {
		b, err := d.run.run(ctx, "/sbin/ip", cmd.args...)
		if err != nil || json.Unmarshal([]byte(b), cmd.out) != nil {
			return errTarget
		}
	}
	if s.Links == nil || s.V4 == nil || s.V6 == nil {
		return errTarget
	}
	return nil
}

func (s dockerIPAMState) link(name string) (dockerIPAMLink, error) {
	var link dockerIPAMLink
	names := map[string]bool{}
	for _, iface := range s.Links {
		if names[iface.Name] {
			return link, errTarget
		}
		names[iface.Name] = true
		if iface.Name == name {
			link = iface
		}
	}
	if link.Index <= 0 || link.MAC == "" || link.Master != "" || name == "wlan0" && !slices.Contains(link.Flags, "LOWER_UP") {
		return link, errTarget
	}
	// The settings page presents the bridge instead of its bond or Ethernet
	// port, and the bond instead of its Ethernet port.
	if rest, ok := strings.CutPrefix(name, "eth"); ok && (names["br"+rest] || names["bond"+rest]) {
		return link, errTarget
	}
	if rest, ok := strings.CutPrefix(name, "bond"); ok && names["br"+rest] {
		return link, errTarget
	}
	return link, nil
}

func (l dockerIPAMLink) global(family string, primary bool) []netip.Prefix {
	var addresses []netip.Prefix
	for _, a := range l.Addresses {
		ip, e := netip.ParseAddr(a.Local)
		if e != nil || a.Scope != "global" || !ip.IsGlobalUnicast() || ip.Is4() != (family == "ipv4") || primary && (a.Secondary || a.Deprecated || a.Tentative || a.DADFailed) {
			continue
		}
		if p := netip.PrefixFrom(ip, a.Length); p.IsValid() {
			addresses = append(addresses, p)
		}
	}
	return addresses
}

func (s dockerIPAMState) routes(name, family string) (subnets []string, gateway string, err error) {
	routes := s.V4
	if family == "ipv6" {
		routes = s.V6
	}
	for _, r := range routes {
		if r.Dev != name {
			continue
		}
		if r.Dst == "default" {
			if gateway == "" {
				gateway = r.Gateway
			}
			continue
		}
		if family == "ipv6" && strings.HasPrefix(r.Dst, "fe80") {
			continue
		}
		p, e := netip.ParsePrefix(r.Dst)
		if e != nil || p != p.Masked() || r.Type != "" && r.Type != "unicast" {
			return nil, "", errTarget
		}
		subnets = append(subnets, p.String())
	}
	slices.Sort(subnets)
	return slices.Compact(subnets), gateway, nil
}

// rc.docker consults network.cfg after the live default route and before the
// DockerMan gateway override. Read literal native assignments without sourcing
// the file. Match the indexed port or VLAN using the release's alias order.
func configuredDockerIPAM(raw []byte, name string) (map[string]string, error) {
	f, err := ethernetFields(raw)
	if err != nil {
		return nil, err
	}
	count := 1
	if v := f["SYSNICS"]; v != "" {
		count, err = strconv.Atoi(v)
		if err != nil || count < 1 || count > 4096 {
			return nil, errTarget
		}
	}
	base, vlan, tagged := strings.Cut(name, ".")
	for i := 0; i < count; i++ {
		at := fmt.Sprintf("[%d]", i)
		iface := f["IFNAME"+at]
		if iface == "" {
			iface = fmt.Sprintf("eth%d", i)
		}
		eth := strings.NewReplacer("br", "eth", "bond", "eth").Replace(iface)
		aliases := []string{iface, eth, f["BRNAME"+at], f["BONDNAME"+at]}
		if i == 0 && f["BRIDGING"] == "yes" {
			aliases = append(aliases, "br0")
		}
		if i == 0 && f["BONDING"] == "yes" {
			aliases = append(aliases, "bond0")
		}
		if !slices.Contains(aliases, base) {
			continue
		}
		if tagged {
			n, _ := strconv.Atoi(f["VLANS"+at])
			if n < 0 || n > 4095 {
				return nil, errTarget
			}
			at = ""
			for j := 1; j < n; j++ {
				index := fmt.Sprintf("[%d,%d]", i, j)
				if f["VLANID"+index] == vlan {
					at = index
					break
				}
			}
			if at == "" {
				continue
			}
		}
		return map[string]string{"gateway4": f["GATEWAY"+at], "gateway6": f["GATEWAY6"+at], "protocol": f["PROTOCOL"+at]}, nil
	}
	return map[string]string{}, nil
}

func dockerIPAMProtocol(name, fallback string, ini, wireless []byte) string {
	if strings.HasPrefix(name, "wlan") {
		if parseINI(string(wireless))[""]["IP6"] != "" {
			return "ipv4+ipv6"
		}
		return "ipv4"
	}
	base, tag, tagged := strings.Cut(name, ".")
	section := strings.NewReplacer("br", "eth", "bond", "eth").Replace(base)
	fields := parseINI(string(ini))[section]
	key := "PROTOCOL:0"
	if tagged {
		key = ""
		for k, v := range fields {
			if strings.HasPrefix(k, "VLANID:") && v == tag {
				key = strings.Replace(k, "VLANID:", "PROTOCOL:", 1)
				break
			}
		}
	}
	if p := fields[key]; p != "" {
		return p
	}
	if fallback != "" {
		return fallback
	}
	return "ipv4"
}

func dockerIPAMFamilyMask(old, family string, enabled bool) (string, error) {
	if !slices.Contains([]string{"", "4", "6", "46", "64", "no"}, old) {
		return "", errTarget
	}
	digit := strings.TrimPrefix(family, "ipv")
	active := old
	if active == "" {
		active = "46"
	}
	if strings.Contains(active, digit) == enabled {
		return old, nil
	}
	next := ""
	for _, c := range []string{"4", "6"} {
		if c == digit && enabled || c != digit && strings.Contains(active, c) {
			next += c
		}
	}
	if next == "" {
		next = "no"
	}
	return next, nil
}

// rc.docker tests the literal interface name followed by a space. A final
// token without that delimiter is inactive; keep unrelated tokens that way.
func ipamCustomList(raw, name string, manual bool) (string, []string, bool, error) {
	tokens := strings.Split(raw, " ")
	var active []string
	inactive := ""
	for index, token := range tokens {
		if token == "" {
			continue
		}
		if !catalog.ValidDockerIPAMInterface(token) || slices.Contains(active, token) {
			return "", nil, false, errTarget
		}
		if index == len(tokens)-1 {
			inactive = token
		} else {
			active = append(active, token)
		}
	}
	wasManual := slices.Contains(active, name)
	if manual == wasManual {
		return raw, active, false, nil
	}
	if manual {
		active = append(active, name)
		if inactive == name {
			inactive = ""
		}
	} else {
		active = slices.DeleteFunc(active, func(v string) bool { return v == name })
	}
	next := strings.Join(active, " ")
	if len(active) > 0 {
		next += " "
	}
	return next + inactive, active, true, nil
}

type dockerIPAMEdit struct {
	file    powerFile
	data    []byte
	state   dockerIPAMState
	version string
}

func (d *Docker) prepareDockerIPAM(ctx context.Context, in map[string]any) (dockerIPAMEdit, error) {
	var e dockerIPAMEdit
	a, _ := catalog.Find("docker.settings.ipam", "update")
	if _, err := a.Targets(in); err != nil {
		return e, errTarget
	}
	daemon, err := d.dockerRunning(ctx)
	if err != nil || daemon {
		return e, errTarget
	}
	e.file, err = readPowerFile(d.localPath(dockerSettings), false)
	if err != nil {
		return e, err
	}
	cfg := parseINI(string(e.file.bytes))[""]
	varfile, err := regular(d.localPath("/var/local/emhttp/var.ini"))
	if err != nil {
		return e, err
	}
	fs := parseINI(string(varfile))[""]["fsState"]
	if fs != "Stopped" && fs != "Started" || cfg["DOCKER_ENABLED"] != "no" && (cfg["DOCKER_ENABLED"] != "yes" || fs == "Started") {
		return e, errTarget
	}
	e.state.Config = disk.Hash(e.file.bytes)
	e.state.Mode, e.state.UID, e.state.GID = uint32(e.file.mode), e.file.uid, e.file.gid
	e.state.Array = fs
	read := func(path string, digest *string) ([]byte, error) {
		f, err := readPowerFile(d.localPath(path), true)
		if err == nil && f.exists {
			*digest = disk.Hash(f.bytes)
		}
		return f.bytes, err
	}
	netcfg, err := read(ethernetConfig, &e.state.NetworkFile)
	if err != nil {
		return e, err
	}
	ini, err := read("/var/local/emhttp/network.ini", &e.state.NetworkINI)
	if err != nil {
		return e, err
	}
	wifi, err := read("/var/local/emhttp/wireless.ini", &e.state.WirelessINI)
	if err != nil {
		return e, err
	}
	if err = d.ipamInventory(ctx, &e.state); err != nil {
		return e, err
	}
	name := in["target"].(string)
	link, err := e.state.link(name)
	if err != nil {
		return e, err
	}
	defaults, err := configuredDockerIPAM(netcfg, name)
	if err != nil {
		return e, err
	}
	protocol := dockerIPAMProtocol(name, defaults["protocol"], ini, wifi)
	changes, err := e.state.ipamChanges(in, cfg, link, defaults, protocol)
	if err != nil {
		return e, err
	}
	e.data, err = patchSystemSection(e.file.bytes, "", changes)
	if err != nil {
		return e, err
	}
	e.version = e.state.generation()
	return e, nil
}

func (s dockerIPAMState) generation() string { b, _ := json.Marshal(s); return disk.Hash(b) }

func (s dockerIPAMState) ipamChanges(in map[string]any, cfg map[string]string, l dockerIPAMLink, defaults map[string]string, protocol string) (map[string]string, error) {
	family := in["family"].(string)
	on := in["enabled"].(bool)
	suffix := "_" + strings.ToUpper(strings.ReplaceAll(l.Name, ".", "_"))
	p4, _, err := s.routes(l.Name, "ipv4")
	if err != nil {
		return nil, err
	}
	manual := len(l.global("ipv4", true)) == 0 || len(p4) == 0
	subnets, routeGW, err := s.routes(l.Name, family)
	if err != nil {
		return nil, err
	}
	v6 := family == "ipv6"
	tag, digit, other := "", "4", "6"
	if v6 {
		tag, digit, other = "6", "6", ""
	}
	gwKey, netKey, poolKey := "DOCKER_GATEWAY"+tag+suffix, "DOCKER_SUBNET"+tag+suffix, "DOCKER_RANGE"+suffix
	autoKey := "DOCKER_AUTO" + suffix
	var changes = map[string]string{}
	nextList, custom, modeChanged, err := ipamCustomList(cfg["DOCKER_CUSTOM_NETWORKS"], l.Name, manual)
	if err != nil {
		return nil, err
	}
	if modeChanged {
		// rc.docker selects manual/auto per link, across both families.
		// Do not silently activate or discard the other family's settings.
		otherFamily := "ipv6"
		if v6 {
			otherFamily = "ipv4"
		}
		if cfg["DOCKER_SUBNET"+other+suffix] != "" || len(l.global(otherFamily, true)) != 0 {
			return nil, errTarget
		}
		changes["DOCKER_CUSTOM_NETWORKS"] = nextList
	}
	if manual {
		if on && protocol != family && protocol != "ipv4+ipv6" {
			return nil, errTarget
		}
	} else {
		mask, err := dockerIPAMFamilyMask(cfg[autoKey], family, on)
		if err != nil {
			return nil, err
		}
		if mask != cfg[autoKey] {
			changes[autoKey] = mask
		}
		poolKey = "DOCKER_DHCP" + suffix
	}
	if !on {
		changes[gwKey] = ""
		if manual {
			changes[netKey] = ""
		}
		if !v6 {
			changes[poolKey] = ""
		}
		return changes, nil
	}
	subnet, hasSubnet := in["subnet"].(string)
	gateway, pool := cfg[gwKey], cfg[poolKey]
	if v6 {
		pool = ""
	}
	if val, ok := in["gateway"].(string); ok {
		gateway = val
		changes[gwKey] = val
	}
	if val, ok := in["pool"].(string); ok {
		pool = val
		changes[poolKey] = val
	}
	effective := gateway
	if manual {
		if !hasSubnet {
			subnet = cfg[netKey]
		} else {
			changes[netKey] = subnet
		}
		p, e := netip.ParsePrefix(subnet)
		if e != nil || !v6 && (p.Bits() < 16 || p.Bits() > 30) || v6 && (p.Bits() < 64 || p.Bits() > 120 || p.Bits()%8 != 0) {
			return nil, errTarget
		}
		if pool != "" {
			r, e := netip.ParsePrefix(pool)
			if e != nil || r.Bits() < 25 || r.Bits() > 30 {
				return nil, errTarget
			}
		}
	} else {
		if len(l.global(family, true)) == 0 || len(subnets) == 0 {
			return nil, errTarget
		}
		if !hasSubnet && len(subnets) == 1 {
			subnet = subnets[0]
		}
		if !slices.Contains(subnets, subnet) {
			return nil, errTarget
		}
		if routeGW == "" {
			routeGW = defaults["gateway"+digit]
		}
		if routeGW != "" {
			if gateway != "" && gateway != routeGW {
				return nil, errTarget
			}
			effective = routeGW
			if v6 && strings.HasPrefix(effective, "fe80:") {
				effective = ""
			} // rc.docker omits link-local gateways
		}
	}
	if effective == "" && !v6 {
		p, e := netip.ParsePrefix(subnet)
		if e != nil {
			return nil, errTarget
		}
		effective = p.Masked().Addr().Next().String()
	}
	if !catalog.ValidDockerIPAM(family, subnet, effective, pool) {
		return nil, errTarget
	}
	network, _ := netip.ParsePrefix(subnet)
	poolCIDR, _ := netip.ParsePrefix(pool)
	gw, _ := netip.ParseAddr(effective)
	for _, iface := range s.Links {
		eligible := catalog.ValidDockerIPAMInterface(iface.Name) && iface.Master == ""
		for _, p := range iface.global(family, false) {
			if p.Addr() == gw || poolCIDR.Contains(p.Addr()) || eligible && iface.Name != l.Name && network.Overlaps(p) {
				return nil, errTarget
			}
		}
		if eligible && iface.Name != l.Name && !slices.Contains(custom, iface.Name) && len(iface.global(family, true)) != 0 {
			mask := cfg["DOCKER_AUTO_"+strings.ToUpper(strings.ReplaceAll(iface.Name, ".", "_"))]
			if mask != "" && !strings.Contains(mask, digit) {
				continue
			}
			others, _, err := s.routes(iface.Name, family)
			if err != nil {
				return nil, err
			}
			for _, raw := range others {
				p, _ := netip.ParsePrefix(raw)
				if network.Overlaps(p) {
					return nil, errTarget
				}
			}
		}
	}
	for _, name := range custom {
		if name == l.Name {
			continue
		}
		key := "DOCKER_SUBNET" + tag + "_" + strings.ToUpper(strings.ReplaceAll(name, ".", "_"))
		if p, e := netip.ParsePrefix(cfg[key]); e == nil && p.Overlaps(network) {
			return nil, errTarget
		}
	}
	return changes, nil
}

func (d *Docker) DockerIPAMVersion(ctx context.Context, in map[string]any) (string, error) {
	e, err := d.prepareDockerIPAM(ctx, in)
	return e.version, err
}

func (d *Docker) UpdateDockerIPAM(ctx context.Context, in map[string]any, approved string) (Reference, error) {
	name, _ := in["target"].(string)
	if authorize(ctx, catalog.DockerIPAMUpdate, "docker-interface:"+name) != nil || approved == "" {
		return Reference{}, ErrNotApplied
	}
	e, err := d.prepareDockerIPAM(ctx, in)
	if err != nil || e.version != approved {
		return Reference{}, ErrNotApplied
	}
	if err = e.file.write(e.data); err != nil {
		return Reference{}, err
	}
	if _, err = d.run.run(ctx, "/usr/local/sbin/emcmd", "cmdStatus=Apply"); err != nil {
		return Reference{}, err
	}
	after, err := d.prepareDockerIPAM(ctx, in)
	e.state.Config = disk.Hash(e.data)
	if err != nil || !bytes.Equal(after.file.bytes, e.data) || after.version != e.state.generation() {
		return Reference{}, errTarget
	}
	return Reference{Ref: after.version}, nil
}
