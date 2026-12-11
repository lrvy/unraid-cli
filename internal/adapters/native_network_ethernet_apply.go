package adapters

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const inet1Tool = "/etc/rc.d/rc.inet1"
const networkINITool = "/usr/local/sbin/create_network_ini"

type ethernetAddress struct {
	Local     string
	PrefixLen int
	Scope     string
	Tentative bool
	DADFailed bool
}

func (a *ethernetAddress) UnmarshalJSON(b []byte) error {
	var v struct {
		Local     string
		PrefixLen int `json:"prefixlen"`
		Scope     string
		Tentative bool
		DADFailed bool `json:"dadfailed"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*a = ethernetAddress{v.Local, v.PrefixLen, v.Scope, v.Tentative, v.DADFailed}
	return nil
}

type ethernetDevice struct {
	Name       string   `json:"ifname"`
	Index      int      `json:"ifindex"`
	MAC        string   `json:"address"`
	MTU        int      `json:"mtu"`
	Flags      []string `json:"flags"`
	Master     string   `json:"master"`
	Link       string   `json:"link"`
	LowerIndex int      `json:"link_index"`
	Info       struct {
		Kind string `json:"info_kind"`
		Data struct {
			ID   int             `json:"id"`
			Mode json.RawMessage `json:"mode"`
		} `json:"info_data"`
	} `json:"linkinfo"`
	Addresses []ethernetAddress `json:"addr_info"`
}

// rc.inet1 creates a bridge-mode macvtap for each unbridged Ethernet port,
// bond and VLAN. It derives the same MAC for all VLANs on that base port.
func (n NativeNetwork) idleNativeTap(tap ethernetDevice, links map[string]ethernetDevice) bool {
	parent, ok := links[tap.Link]
	if !ok || parent.Master != "" || tap.Info.Kind != "macvtap" || string(tap.Info.Data.Mode) != `"bridge"` || tap.Master != "" || len(tap.Addresses) != 0 {
		return false
	}
	base, vlan, tagged := strings.Cut(parent.Name, ".")
	if !ethernetName.MatchString(base) || (!strings.HasPrefix(base, "eth") && !strings.HasPrefix(base, "bond")) {
		return false
	}
	name := "vhost" + strings.TrimLeft(base, "ethbond")
	expected := name
	if tagged {
		expected += "." + vlan
	}
	if tap.Name != expected {
		return false
	}
	host, err := file(n.path("/proc/sys/kernel/hostname"))
	if err != nil || host == "" {
		return false
	}
	// Match the upstream echo/MD5 construction used for link identity.
	sum := md5.Sum([]byte(host + "-" + name + "\n"))
	if tap.MAC != net.HardwareAddr(append([]byte{2}, sum[:5]...)).String() {
		return false
	}
	for _, device := range links {
		if device.Link == tap.Name || device.Master == tap.Name {
			return false
		}
	}
	return true
}

func (d ethernetDevice) stable() string {
	var ips []string
	for _, a := range d.Addresses {
		if a.Scope == "global" {
			ips = append(ips, fmt.Sprintf("%s/%d:%t:%t", a.Local, a.PrefixLen, a.Tentative, a.DADFailed))
		}
	}
	slices.Sort(ips)
	return fmt.Sprintf("%s|%s|%d|%s|%s|%s|%d|%t|%v", d.Name, d.MAC, d.MTU, d.Master, d.Link, d.Info.Kind, d.Info.Data.ID, slices.Contains(d.Flags, "UP"), ips)
}
func (n NativeNetwork) ethernetDevices(ctx context.Context) (map[string]ethernetDevice, error) {
	raw, e := n.run.run(ctx, "/sbin/ip", "-j", "-d", "address", "show")
	if e != nil {
		return nil, e
	}
	var rows []ethernetDevice
	if e = json.Unmarshal([]byte(raw), &rows); e != nil || len(rows) == 0 {
		return nil, errTarget
	}
	out := map[string]ethernetDevice{}
	for _, d := range rows {
		if d.Name == "" || d.Index <= 0 || d.MTU <= 0 || out[d.Name].Name != "" {
			return nil, errTarget
		}
		out[d.Name] = d
	}
	// iproute2 may expose only the parent index. Resolve it in this netns.
	names := make(map[int]string, len(out))
	for name, d := range out {
		if names[d.Index] != "" {
			return nil, errTarget
		}
		names[d.Index] = name
	}
	for name, d := range out {
		if d.Link == "" && d.LowerIndex != 0 {
			d.Link = names[d.LowerIndex]
			if d.Link == "" {
				d.Link = fmt.Sprintf("ifindex:%d", d.LowerIndex)
			}
			out[name] = d
		}
	}
	return out, nil
}
func (n NativeNetwork) EthernetVersion(ctx context.Context, key string) (string, error) {
	name, ok := strings.CutPrefix(key, "interface:")
	if !ok || !ethernetRuleName.MatchString(name) || !ethernetName.MatchString(name) {
		return "", errTarget
	}
	before, e := regular(n.path(ethernetConfig))
	if e != nil {
		return "", e
	}
	boot, e := file(n.path("/proc/sys/kernel/random/boot_id"))
	if e != nil || boot == "" {
		return "", errTarget
	}
	devs, e := n.ethernetDevices(ctx)
	if e != nil {
		return "", e
	}
	d, ok := devs[name]
	if !ok {
		return "", errTarget
	}
	var active []string
	for id, dev := range devs {
		if id == name || strings.HasPrefix(id, name+".") || id == d.Master && d.Master != "" {
			active = append(active, dev.stable())
		}
	}
	slices.Sort(active)
	return hash(fmt.Sprintf("%s\n%s\n%d\n%s", boot, disk.Hash(before), d.Index, strings.Join(active, "\n"))), nil
}
func (n NativeNetwork) ethernetSafe(ctx context.Context, iface string, affected []string) error {
	if !ethernetRuleName.MatchString(iface) || !ethernetName.MatchString(iface) {
		return errTarget
	}
	peer, e := n.peerDevice(ctx)
	if e != nil {
		return e
	}
	blocked := map[string]bool{}
	for _, name := range append(slices.Clone(affected), iface) {
		if !ethernetName.MatchString(name) {
			return errTarget
		}
		num := strings.TrimLeft(name, "ethbondr")
		for _, p := range []string{name, "vhost" + num} {
			blocked[p] = true
			if peer == p || strings.HasPrefix(peer, p+".") {
				return errTarget
			}
		}
	}
	// A bridge, bond or VLAN can carry this TCP session through differently
	// named ports. Unknown tunnel underlays cannot establish independence.
	if peer != "lo" {
		devices, e := n.ethernetDevices(ctx)
		if e != nil {
			return e
		}
		queue := []string{peer}
		seen := map[string]bool{}
		for len(queue) > 0 {
			name := queue[0]
			queue = queue[1:]
			if seen[name] {
				continue
			}
			seen[name] = true
			d, ok := devices[name]
			if !ok || blocked[name] {
				return errTarget
			}
			switch d.Info.Kind {
			case "", "bridge", "bond", "vlan", "macvtap", "macvlan":
			default:
				return errTarget
			}
			if d.Link != "" {
				queue = append(queue, d.Link)
			}
			for member, port := range devices {
				if port.Master == name {
					queue = append(queue, member)
				}
			}
		}
	}
	// The native settings page requires libvirt and Docker to be stopped.
	procs, e := os.ReadDir(n.path("/proc"))
	if e != nil {
		return e
	}
	for _, p := range procs {
		if _, e := strconv.Atoi(p.Name()); e != nil {
			continue
		}
		comm, e := file(n.path("/proc/" + p.Name() + "/comm"))
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		if comm == "dockerd" || comm == "libvirtd" || comm == "virtqemud" {
			return errTarget
		}
	}
	if iface == "eth0" {
		files, e := filepath.Glob(n.path("/etc/wireguard/*.conf"))
		if e != nil || len(files) > 0 {
			return errTarget
		}
	}
	return nil
}
func (n NativeNetwork) ethernetConfigIs(want []byte) bool {
	now, err := regular(n.path(ethernetConfig))
	return err == nil && bytes.Equal(now, want)
}
func (n NativeNetwork) etherRun(ctx context.Context, names []string, suffix string) error {
	for _, name := range names {
		if _, e := n.run.run(ctx, inet1Tool, name+suffix); e != nil {
			return e
		}
	}
	return nil
}
func (n NativeNetwork) etherINI(ctx context.Context, name string) error {
	_, e := n.run.run(ctx, networkINITool, name)
	return e
}

func (n NativeNetwork) etherRecovery(iface string, before, next []byte, stop, start []string) (string, error) {
	// Each transaction owns a fresh private directory. An older restore script
	// checks both hashes before acting, even if the administrator runs it twice.
	base := "/boot/config/plugins/unraid-cli/recovery"
	root := n.path("/boot/config")
	for _, component := range []string{"plugins", "unraid-cli", "recovery"} {
		root = filepath.Join(root, component)
		if err := os.Mkdir(root, 0700); err != nil && !os.IsExist(err) {
			return "", err
		}
		st, e := os.Lstat(root)
		if e != nil || !st.IsDir() {
			return "", errTarget
		}
	}
	relative := base + "/ethernet-" + iface + "-" + disk.ID()
	if e := os.Mkdir(n.path(relative), 0700); e != nil {
		return "", e
	}
	backup := relative + "/network.cfg"
	if e := disk.Write(n.path(backup), before); e != nil {
		return "", e
	}
	var script strings.Builder
	fmt.Fprintf(&script, "#!/bin/sh\nset -eu\nexec 9>/run/unraid-cli-ethernet.lock\nflock -n 9\ncd /boot/config\nold=%s\nnew=%s\nbackup='%s'\n[ \"$(sha256sum \"$backup\" | cut -d' ' -f1)\" = \"$old\" ]\nhash=$(sha256sum network.cfg | cut -d' ' -f1)\n[ \"$hash\" = \"$old\" ] || [ \"$hash\" = \"$new\" ]\nif [ \"$hash\" = \"$new\" ]; then\n", disk.Hash(before), disk.Hash(next), backup)
	for _, name := range start {
		fmt.Fprintf(&script, "%s %s_stop || :\n", inet1Tool, name)
	}
	script.WriteString("tmp=$(mktemp /boot/config/.network.cfg.XXXXXX)\ntrap 'rm -f \"$tmp\"' EXIT\ncp \"$backup\" \"$tmp\"\nmv -f \"$tmp\" network.cfg\nsync\nfi\n")
	for _, name := range stop {
		fmt.Fprintf(&script, "%s %s_start\n", inet1Tool, name)
	}
	fmt.Fprintf(&script, "%s %s\n", networkINITool, stop[0])
	path := relative + "/restore.sh"
	return path, disk.Write(n.path(path), []byte(script.String()))
}
func (n NativeNetwork) applyEthernet(ctx context.Context, iface string, before, next []byte, stop, start []string, verify func(context.Context) error, verifyRestored func(context.Context) error) (Reference, error) {
	if len(stop) == 0 || len(start) == 0 || !ethernetName.MatchString(iface) || verify == nil || verifyRestored == nil {
		return Reference{}, ErrNotApplied
	}
	all := append(slices.Clone(stop), start...)
	if e := n.ethernetSafe(ctx, iface, all); e != nil {
		return Reference{}, ErrNotApplied
	}
	fd, e := syscall.Open(n.path("/run/unraid-cli-ethernet.lock"), syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	defer syscall.Close(fd)
	if syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return Reference{}, ErrNotApplied
	}
	if !n.ethernetConfigIs(before) || verifyRestored(ctx) != nil || n.ethernetGateways(ctx, before, all) != nil || n.ethernetGateways(ctx, next, all) != nil {
		return Reference{}, ErrNotApplied
	}
	peer, e := n.peerDevice(ctx)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	recovery, e := n.etherRecovery(iface, before, next, stop, start)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	if !n.ethernetConfigIs(before) || n.ethernetSafe(ctx, iface, all) != nil {
		return Reference{}, ErrNotApplied
	}
	e = n.etherRun(ctx, stop, "_stop")
	if e == nil && n.ethernetConfigIs(before) {
		e = disk.Write(n.path(ethernetConfig), next)
	} else if e == nil {
		e = errTarget
	}
	if e == nil {
		e = n.etherRun(ctx, start, "_start")
	}
	if e == nil {
		e = n.etherINI(ctx, start[0])
	}
	if e == nil && n.ethernetConfigIs(next) && verify(ctx) == nil && n.ethernetGateways(ctx, next, nil) == nil {
		if now, err := n.peerDevice(ctx); err == nil && now == peer {
			return Reference{Ref: recovery}, nil
		}
	}
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if n.ethernetConfigIs(next) {
		_ = n.etherRun(rollback, start, "_stop")
		if !n.ethernetConfigIs(next) || disk.Write(n.path(ethernetConfig), before) != nil {
			return Reference{}, fmt.Errorf("network configuration changed; inspect local recovery at %s", recovery)
		}
	}
	if n.ethernetConfigIs(before) && n.etherRun(rollback, stop, "_start") == nil && n.etherINI(rollback, stop[0]) == nil && verifyRestored(rollback) == nil && n.ethernetGateways(rollback, before, nil) == nil {
		if dev, err := n.peerDevice(rollback); err == nil && dev == peer {
			return Reference{}, ErrNotApplied
		}
	}
	return Reference{}, fmt.Errorf("network recovery needs local verification; run sh %s", recovery)
}

// rc.inet1 <port>_start calls gateway_up for every configured port. Check that
// starting this one cannot silently repair a different interface's default.
func (n NativeNetwork) ethernetGateways(ctx context.Context, config []byte, affected []string) error {
	fields, err := ethernetFields(config)
	if err != nil {
		return err
	}
	for key, value := range fields {
		k, index, ok := strings.Cut(key, "[")
		if !ok || (k != "GATEWAY" && k != "GATEWAY6") || value == "" {
			continue
		}
		parts := strings.Split(strings.TrimSuffix(index, "]"), ",")
		dev := fields["IFNAME["+parts[0]+"]"]
		if !ethernetName.MatchString(dev) {
			return errTarget
		}
		if slices.Contains(affected, dev) {
			continue
		}
		if len(parts) > 1 {
			vid, err := strconv.Atoi(fields["VLANID["+index])
			if err != nil || vid < 1 || vid > 4094 {
				return errTarget
			}
			dev += "." + strconv.Itoa(vid)
		}
		suffix := "[" + index
		proto := fields["PROTOCOL"+suffix]
		if proto == "" {
			proto = "ipv4"
		}
		family, metric := "-4", fields["METRIC"+suffix]
		if k == "GATEWAY6" {
			if proto == "ipv4" {
				continue
			}
			family = "-6"
			metric = fields["METRIC6"+suffix]
		} else if proto == "ipv6" {
			continue
		}
		gw, e := netip.ParseAddr(value)
		if e != nil || gw.Zone() != "" || gw.Is4() != (family == "-4") {
			return errTarget
		}
		if metric == "" {
			metric = "1"
		}
		m, e := strconv.Atoi(metric)
		if e != nil || m < 0 {
			return errTarget
		}
		raw, e := n.run.run(ctx, "/sbin/ip", "-j", family, "route", "show", "default", "via", gw.String(), "dev", dev)
		if e != nil {
			return e
		}
		var rows []struct {
			Dev, Gateway, Dst string
			Metric            int
		}
		if json.Unmarshal([]byte(raw), &rows) != nil {
			return errTarget
		}
		found := false
		for _, r := range rows {
			addr, e := netip.ParseAddr(r.Gateway)
			if e == nil && addr == gw && r.Dev == dev && r.Dst == "default" && r.Metric == m {
				found = true
			}
		}
		if !found {
			return errTarget
		}
	}
	return nil
}
