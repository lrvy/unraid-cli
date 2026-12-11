package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const routeManager = "/etc/rc.d/rc.inet1"

// rc.inet1 uses underscores as field separators. Accept only interface names
// that it can represent unambiguously.
var routeInterface = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,14}$`)

func routePrefix(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil || p.Addr().Is4In6() || p.Masked().String() != s {
		return netip.Prefix{}, errTarget
	}
	return p, nil
}

type nativeRoute struct {
	Extra    map[string]json.RawMessage `json:"extra,omitempty"`
	Flags    []string                   `json:"flags,omitempty"`
	Pref     string                     `json:"pref,omitempty"`
	Dst      string                     `json:"dst"`
	Gateway  string                     `json:"gateway"`
	Dev      string                     `json:"dev"`
	Metric   int                        `json:"metric"`
	Type     string                     `json:"type"`
	Protocol string                     `json:"protocol"`
	Scope    string                     `json:"scope"`
	Prefsrc  string                     `json:"prefsrc"`
	Table    string                     `json:"table"`
	From     string                     `json:"from"`
	Src      string                     `json:"src"`
	Tos      string                     `json:"tos"`
	Via      json.RawMessage            `json:"via,omitempty"`
	Encap    json.RawMessage            `json:"encap,omitempty"`
	Nhid     uint32                     `json:"nhid"`
	Nexthops []json.RawMessage          `json:"nexthops,omitempty"`
}

func (n NativeNetwork) routeEntries(ctx context.Context, p netip.Prefix) ([]nativeRoute, error) {
	family := "-6"
	if p.Addr().Is4() {
		family = "-4"
	}
	s, err := n.run.run(ctx, "/sbin/ip", "-j", "-details", family, "route", "show", "table", "main", "exact", p.String())
	if err != nil {
		return nil, err
	}
	var raw []json.RawMessage
	if err := json.Unmarshal([]byte(s), &raw); err != nil || raw == nil {
		return nil, errors.New("invalid native route table")
	}
	rows := make([]nativeRoute, 0, len(raw))
	for _, data := range raw {
		var row nativeRoute
		if err := json.Unmarshal(data, &row); err != nil {
			return nil, err
		}
		if p.Bits() == 0 {
			var remaining map[string]json.RawMessage
			if err := json.Unmarshal(data, &remaining); err != nil {
				return nil, err
			}
			for _, key := range strings.Fields("dst gateway dev metric type protocol scope prefsrc table from src tos via encap nhid nexthops flags pref") {
				delete(remaining, key)
			}
			row.Extra = remaining
		}
		rows = append(rows, row)
		matches := (p.Bits() == 0 && row.Dst == "default") || row.Dst == p.String() ||
			(row.Dst == p.Addr().String() && p.Bits() == p.Addr().BitLen())
		// iproute2 suppresses the table name when a table filter is set.
		if !matches || (row.Table != "" && row.Table != "main") {
			return nil, errors.New("route readback outside requested prefix")
		}
	}
	return rows, nil
}

// RouteVersion also supports absent destinations, for creation plans.
func (n NativeNetwork) RouteVersion(ctx context.Context, key string) (string, error) {
	target, ok := strings.CutPrefix(key, "route:")
	if !ok {
		return "", errTarget
	}
	p, err := routePrefix(target)
	if err != nil {
		return "", err
	}
	rows, err := n.routeEntries(ctx, p)
	if err != nil {
		return "", err
	}
	boot, err := os.ReadFile(n.path("/proc/sys/kernel/random/boot_id"))
	if err != nil || len(strings.TrimSpace(string(boot))) == 0 {
		return "", errors.New("cannot identify route table boot generation")
	}
	records, err := routeRecords(rows)
	if err != nil {
		return "", err
	}
	var peer string
	if p.Bits() == 0 {
		peer, err = n.defaultPeerPath(ctx, p)
		if err != nil {
			return "", err
		}
	}
	return hash(peer + string(boot) + target + "\n" + strings.Join(records, "\n")), nil
}

func routeRecords(rows []nativeRoute) ([]string, error) {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		b, err := json.Marshal(row)
		if err != nil {
			return nil, err
		}
		out = append(out, string(b))
	}
	slices.Sort(out)
	return out, nil
}

func (n NativeNetwork) routeArgument(ctx context.Context, p netip.Prefix, gateway, iface string, metric int, operation string) (string, error) {
	if metric < 1 || metric > 9999 || (gateway == "" && iface == "") {
		return "", errTarget
	}
	if gateway != "" {
		gw, err := netip.ParseAddr(gateway)
		if err != nil || gw.String() != gateway || gw.Is4In6() || gw.Zone() != "" || gw.IsUnspecified() || gw.IsMulticast() || gw.Is4() != p.Addr().Is4() {
			return "", errTarget
		}
		if p.Bits() == 0 && (gw.IsLoopback() || (gw.Is6() && gw.IsLinkLocalUnicast() && iface == "") || gateway == "255.255.255.255") {
			return "", errTarget
		}
	}
	if iface != "" && !routeInterface.MatchString(iface) {
		return "", errTarget
	}
	via, dst := gateway, p.String()
	if p.Bits() == 0 {
		if gateway == "" || strings.Contains(iface, "-") {
			return "", errTarget
		}
		dst = "default"
		if iface != "" {
			via += "-" + iface
		}
	}
	if iface != "" {
		if gateway != "" && p.Bits() != 0 {
			return "", errTarget
		}
		if p.Bits() != 0 {
			via = iface
		}
		s, err := n.run.run(ctx, "/sbin/ip", "-j", "link", "show", "dev", iface)
		var links []struct {
			Name string `json:"ifname"`
		}
		if err != nil || json.Unmarshal([]byte(s), &links) != nil || len(links) != 1 || links[0].Name != iface {
			return "", errTarget
		}
	}
	return strings.Join([]string{via, dst, strconv.Itoa(metric), operation}, "_"), nil
}

func (r nativeRoute) matches(gateway, iface string, metric int) bool {
	return (r.Protocol == "boot" || r.Protocol == "static") && r.Type == "unicast" &&
		r.From == "" && r.Src == "" && r.Tos == "" && len(r.Via) == 0 && len(r.Encap) == 0 &&
		r.Nhid == 0 && len(r.Nexthops) == 0 && r.Metric == metric &&
		r.Gateway == gateway && r.Dev != "" && (iface == "" || r.Dev == iface)
}

// The 7.4.1 WebUI calls rc.inet1, whose static-route branches only change
// the running kernel table. They can exit successfully even when ip failed.
func (n NativeNetwork) ChangeRoute(ctx context.Context, target, gateway, iface string, metric int, add bool) (Reference, error) {
	op, verb := "delete", "del"
	if add {
		op, verb = "add", "add"
	}
	if err := authorize(ctx, "network.routing_rule."+op, "route:"+target); err != nil {
		return Reference{}, err
	}
	p, err := routePrefix(target)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	if p.Bits() == 0 {
		if _, ok := ctx.Value(networkPeerKey{}).(netip.Addr); !ok {
			return Reference{}, ErrNotApplied
		}
	}
	arg, err := n.routeArgument(ctx, p, gateway, iface, metric, verb)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	if p.Bits() == 0 {
		return n.changeDefaultRoute(ctx, p, gateway, iface, metric, add, arg)
	}
	before, err := n.routeEntries(ctx, p)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	// Compare both the requested route and the siblings sharing this prefix.
	// In particular, never delete multiple routes on an ambiguous selector.
	var others []nativeRoute
	matches := 0
	for _, row := range before {
		if row.Metric == metric {
			if add || !row.matches(gateway, iface, metric) {
				return Reference{}, ErrNotApplied
			}
			matches++
		} else {
			others = append(others, row)
		}
	}
	if !add && matches != 1 {
		return Reference{}, ErrNotApplied
	}
	if _, err := n.run.run(ctx, routeManager, arg); err != nil {
		return Reference{}, err
	}
	after, err := n.routeEntries(ctx, p)
	if err != nil {
		return Reference{}, err
	}
	var remaining []nativeRoute
	matches = 0
	for _, row := range after {
		if row.matches(gateway, iface, metric) {
			matches++
		} else {
			remaining = append(remaining, row)
		}
	}
	a, err := routeRecords(others)
	if err != nil {
		return Reference{}, err
	}
	b, err := routeRecords(remaining)
	if err != nil {
		return Reference{}, err
	}
	if (add && matches != 1) || (!add && matches != 0) || !slices.Equal(a, b) {
		return Reference{}, errors.New("route change not verified")
	}
	records, err := routeRecords(after)
	if err != nil {
		return Reference{}, err
	}
	return Reference{Ref: hash(arg + "\n" + strings.Join(records, "\n"))}, nil
}

type routeConnectionKey struct{}
type routeConnection struct{ local, remote netip.AddrPort }

// WithRouteConnection receives the socket endpoints supplied by net/http.
// Request bodies and forwarding headers cannot select the routing lookup.
func WithRouteConnection(ctx context.Context, remote, local string) context.Context {
	r, e := netip.ParseAddrPort(remote)
	l, e2 := netip.ParseAddrPort(local)
	if e != nil || e2 != nil || r.Port() == 0 || l.Port() == 0 {
		return ctx
	}
	return context.WithValue(ctx, routeConnectionKey{}, routeConnection{l, r})
}

func (n NativeNetwork) physicalRouteDevice(dev string, seen map[string]bool) bool {
	if !routeInterface.MatchString(dev) || seen[dev] || len(seen) >= 16 {
		return false
	}
	seen[dev] = true
	defer delete(seen, dev)
	dir := n.path(filepath.Join("/sys/class/net", dev))
	if st, e := os.Stat(filepath.Join(dir, "device")); e == nil && st.IsDir() {
		return true
	}
	var lowers []string
	if ports, e := os.ReadDir(filepath.Join(dir, "brif")); e == nil {
		for _, port := range ports {
			lowers = append(lowers, port.Name())
		}
	} else if slaves, e := file(filepath.Join(dir, "bonding/slaves")); e == nil {
		lowers = strings.Fields(slaves)
	} else {
		// Tunnels and macvlan devices also have lower_* links. Only an
		// explicitly identified 802.1Q VLAN can use this fallback.
		vlan, err := file(n.path(filepath.Join("/proc/net/vlan", dev)))
		if err != nil {
			return false
		}
		for _, line := range strings.Split(vlan, "\n") {
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[0] == "Device:" && routeInterface.MatchString(fields[1]) {
				lowers = append(lowers, fields[1])
			}
		}
		if len(lowers) != 1 {
			return false
		}
		if _, err = os.Stat(filepath.Join(dir, "lower_"+lowers[0])); err != nil {
			return false
		}
	}
	for _, d := range lowers {
		if !n.physicalRouteDevice(d, seen) {
			return false
		}
	}
	return len(lowers) > 0
}

// A FIB lookup with socket addresses and ports cannot reproduce selectors
// such as a firewall mark, VRF, tunnel ID or TOS set on outbound packets.
func (n NativeNetwork) routePolicyKnown(ctx context.Context, family string) bool {
	raw, err := n.run.run(ctx, "/sbin/ip", "-j", family, "rule", "show")
	var rules []map[string]json.RawMessage
	if err != nil || json.Unmarshal([]byte(raw), &rules) != nil || len(rules) == 0 {
		return false
	}
	for _, rule := range rules {
		if rule["table"] == nil {
			return false
		}
		for key := range rule {
			switch key {
			case "priority", "src", "srclen", "dst", "dstlen", "table", "action", "protocol", "ipproto",
				"sport", "sport_start", "sport_end", "sport_mask", "dport", "dport_start", "dport_end", "dport_mask":
			default:
				return false
			}
		}
	}
	return true
}

func (n NativeNetwork) defaultPeerPath(ctx context.Context, p netip.Prefix) (string, error) {
	peer, ok := ctx.Value(networkPeerKey{}).(netip.Addr)
	if !ok || !peer.IsValid() {
		return "", errTarget
	}
	if peer.IsLoopback() {
		return peer.String(), nil
	}
	c, ok := ctx.Value(routeConnectionKey{}).(routeConnection)
	if !ok || peer != c.remote.Addr().Unmap() || peer.Zone() != "" || !peer.IsGlobalUnicast() || peer.Is4() != p.Addr().Is4() {
		return "", errTarget
	}
	local := c.local.Addr().Unmap()
	if !local.IsGlobalUnicast() || local.Is4() != peer.Is4() || local.Zone() != "" {
		return "", errTarget
	}
	family := "-6"
	if peer.Is4() {
		family = "-4"
	}
	if !n.routePolicyKnown(ctx, family) {
		return "", errTarget
	}
	args := []string{"-j", "-details", family, "route", "get", "fibmatch", peer.String(), "from", local.String(), "ipproto", "tcp", "sport", strconv.Itoa(int(c.local.Port())), "dport", strconv.Itoa(int(c.remote.Port()))}
	raw, err := n.run.run(ctx, "/sbin/ip", args...)
	if err != nil {
		return "", err
	}
	var rows []nativeRoute
	if json.Unmarshal([]byte(raw), &rows) != nil || len(rows) != 1 {
		return "", errTarget
	}
	r := rows[0]
	dst, err := netip.ParsePrefix(r.Dst)
	if addr, e := netip.ParseAddr(r.Dst); e == nil {
		dst, err = netip.PrefixFrom(addr, addr.BitLen()), nil
	}
	if err != nil || dst.Bits() == 0 || !dst.Contains(peer) || r.Type != "unicast" || len(r.Flags) != 0 || r.Nhid != 0 || len(r.Nexthops) != 0 || len(r.Via) != 0 || len(r.Encap) != 0 || !n.physicalRouteDevice(r.Dev, map[string]bool{}) {
		return "", errTarget
	}
	b, err := json.Marshal(r)
	// The actual TCP ports select the FIB lookup. Separate CLI invocations
	// can use new client ports while still selecting the identical route.
	return hash(peer.String() + " " + c.local.String() + " " + string(b)), err
}

const routeRecoveryDir = "/boot/config/plugins/unraid-cli/recovery"

var routeRecoveryID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`)

type defaultRouteBackup struct {
	ID, Boot, Target, Gateway, Device string
	Metric                            int
	Added, Restored                   bool
	Before, After                     []nativeRoute
}

func (r nativeRoute) reversible() bool {
	return r.Gateway != "" && routeInterface.MatchString(r.Dev) && r.Prefsrc == "" && len(r.Flags) == 0 && (r.Scope == "" || r.Scope == "global") && (r.Pref == "" || r.Pref == "medium") && len(r.Extra) == 0
}

func (j defaultRouteBackup) split(rows []nativeRoute) (rest []nativeRoute, match *nativeRoute, ok bool) {
	for i, r := range rows {
		if r.Metric != j.Metric {
			rest = append(rest, r)
			continue
		}
		if match != nil || !r.matches(j.Gateway, j.Device, j.Metric) || !r.reversible() {
			return nil, nil, false
		}
		match = &rows[i]
	}
	return rest, match, true
}

func sameRouteRecords(a, b []nativeRoute) bool {
	x, e := routeRecords(a)
	y, e2 := routeRecords(b)
	return e == nil && e2 == nil && slices.Equal(x, y)
}

// Check the complete main-table prefix before applying the inverse operation.
// A concurrent administration change must not be overwritten by recovery.
func (j defaultRouteBackup) changed(rows []nativeRoute) (*nativeRoute, bool) {
	original, old, ok := j.split(j.Before)
	if !ok {
		return nil, false
	}
	current, now, ok := j.split(rows)
	if !ok || !sameRouteRecords(original, current) {
		return nil, false
	}
	if j.Added {
		return now, old == nil && now != nil && now.Protocol == "boot"
	}
	return old, old != nil && now == nil
}

func (n NativeNetwork) routeLock(p netip.Prefix) (func(), error) {
	family := "6"
	if p.Addr().Is4() {
		family = "4"
	}
	fd, err := syscall.Open(n.path("/run/unraid-cli-default-route"+family+".lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return func() { syscall.Close(fd) }, nil
}

func (n NativeNetwork) latestRoute(p netip.Prefix) string {
	family := "6"
	if p.Addr().Is4() {
		family = "4"
	}
	return n.path("/run/unraid-cli-default-route" + family + ".last")
}
func (n NativeNetwork) routeJournal(id string) string {
	return n.path(filepath.Join(routeRecoveryDir, "route-"+id, "route.json"))
}
func (n NativeNetwork) recordDefaultRoute(j defaultRouteBackup) (string, error) {
	dir := filepath.Dir(n.routeJournal(j.ID))
	if err := ensureMgmtDir(dir); err != nil {
		return "", err
	}
	if err := disk.Save(n.routeJournal(j.ID), j); err != nil {
		return "", err
	}
	restore := filepath.Join(routeRecoveryDir, "route-"+j.ID, "restore.sh")
	script := "#!/bin/sh\nexec /usr/local/sbin/unraid-agent route-restore " + j.ID + "\n"
	if err := disk.Write(n.path(restore), []byte(script)); err != nil {
		return "", err
	}
	return restore, nil
}

// Without an explicit interface, pin the gateway's current directly connected
// device before dispatch so an interrupted add can only undo that exact route.
func (n NativeNetwork) gatewayDevice(ctx context.Context, p netip.Prefix, gateway string) (string, error) {
	family := "-6"
	if p.Addr().Is4() {
		family = "-4"
	}
	raw, err := n.run.run(ctx, "/sbin/ip", "-j", "-details", family, "route", "get", "fibmatch", gateway)
	var paths []nativeRoute
	if err != nil || json.Unmarshal([]byte(raw), &paths) != nil || len(paths) != 1 {
		return "", errTarget
	}
	r := paths[0]
	if r.Type != "unicast" || r.Gateway != "" || !routeInterface.MatchString(r.Dev) || strings.Contains(r.Dev, "-") || len(r.Encap) != 0 || r.Nhid != 0 || len(r.Nexthops) != 0 || len(r.Via) != 0 || len(r.Flags) != 0 {
		return "", errTarget
	}
	dst, err := netip.ParsePrefix(r.Dst)
	gw := netip.MustParseAddr(gateway)
	if (err != nil || dst.Bits() == 0 || !dst.Contains(gw)) && r.Dst != gateway {
		return "", errTarget
	}
	return r.Dev, nil
}

func (n NativeNetwork) changeDefaultRoute(ctx context.Context, p netip.Prefix, gw, dev string, metric int, add bool, arg string) (Reference, error) {
	lock, err := n.routeLock(p)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	defer lock()
	path, err := n.defaultPeerPath(ctx, p)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	boot, err := file(n.path("/proc/sys/kernel/random/boot_id"))
	if err != nil || boot == "" {
		return Reference{}, ErrNotApplied
	}
	before, err := n.routeEntries(ctx, p)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	if add && dev == "" {
		dev, err = n.gatewayDevice(ctx, p, gw)
		if err != nil {
			return Reference{}, ErrNotApplied
		}
	}
	for _, r := range before {
		if _, expires := r.Extra["expires"]; expires {
			// A ticking lifetime cannot supply a stable restoration snapshot.
			return Reference{}, ErrNotApplied
		}
	}
	j := defaultRouteBackup{ID: disk.ID(), Boot: boot, Target: p.String(), Gateway: gw, Device: dev, Metric: metric, Added: add, Before: before}
	_, candidate, ok := j.split(before)
	if !ok || add != (candidate == nil) {
		return Reference{}, ErrNotApplied
	}
	recovery, err := n.recordDefaultRoute(j)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	again, e := n.routeEntries(ctx, p)
	peer, e2 := n.defaultPeerPath(ctx, p)
	if e != nil || e2 != nil || path != peer || !sameRouteRecords(before, again) {
		return Reference{}, ErrNotApplied
	}
	if err = disk.Write(n.latestRoute(p), []byte(j.ID)); err != nil {
		return Reference{}, ErrNotApplied
	}
	_, err = n.run.run(ctx, routeManager, arg)
	if err == nil {
		after, e := n.routeEntries(ctx, p)
		peer, e2 := n.defaultPeerPath(ctx, p)
		if _, ok := j.changed(after); e == nil && e2 == nil && ok && path == peer {
			j.After = after
			if err = disk.Save(n.routeJournal(j.ID), j); err == nil {
				return Reference{Ref: recovery}, nil
			}
		}
	}
	recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if _, err = n.restoreDefaultRoute(recoverCtx, j, p); err != nil {
		return Reference{}, fmt.Errorf("default route needs local recovery: sh %s", recovery)
	}
	return Reference{}, errors.New("default route change failed and prior route table was verified")
}

func (n NativeNetwork) restoreDefaultRoute(ctx context.Context, j defaultRouteBackup, p netip.Prefix) (Reference, error) {
	latest, e := regular(n.latestRoute(p))
	if e != nil || string(latest) != j.ID {
		return Reference{}, errTarget
	}
	boot, err := file(n.path("/proc/sys/kernel/random/boot_id"))
	if err != nil || j.Boot == "" || j.Boot != boot {
		return Reference{}, errTarget
	}
	current, err := n.routeEntries(ctx, p)
	if err != nil {
		return Reference{}, err
	}
	if !sameRouteRecords(current, j.Before) {
		if j.Restored || (j.After != nil && !sameRouteRecords(j.After, current)) {
			return Reference{}, errTarget
		}
		row, ok := j.changed(current)
		if !ok {
			return Reference{}, errTarget
		}
		family, op := "-6", "add"
		if p.Addr().Is4() {
			family = "-4"
		}
		if j.Added {
			op = "del"
		}
		if _, err := n.run.run(ctx, "/sbin/ip", family, "route", op, "default", "via", row.Gateway, "dev", row.Dev, "proto", row.Protocol, "metric", strconv.Itoa(row.Metric)); err != nil {
			return Reference{}, err
		}
		current, err = n.routeEntries(ctx, p)
		if err != nil || !sameRouteRecords(current, j.Before) {
			return Reference{}, errors.New("default route recovery not verified")
		}
	}
	j.Restored = true
	if err := disk.Save(n.routeJournal(j.ID), j); err != nil {
		return Reference{}, err
	}
	return Reference{Ref: hash(j.ID + " " + boot)}, nil
}

// RecoverDefaultRoute is a local-console command. The journal identifies the
// boot and exact reversible route; no caller can supply an arbitrary command.
func (n NativeNetwork) RecoverDefaultRoute(ctx context.Context, id string) (Reference, error) {
	if !routeRecoveryID.MatchString(id) {
		return Reference{}, errTarget
	}
	var j defaultRouteBackup
	b, err := regular(n.routeJournal(id))
	if err != nil || json.Unmarshal(b, &j) != nil || j.ID != id {
		return Reference{}, errTarget
	}
	p, err := routePrefix(j.Target)
	if err != nil || p.Bits() != 0 {
		return Reference{}, errTarget
	}
	lock, err := n.routeLock(p)
	if err != nil {
		return Reference{}, err
	}
	defer lock()
	// Reread under the lock, including a previous recovery's completion.
	b, err = regular(n.routeJournal(id))
	if err != nil || json.Unmarshal(b, &j) != nil || j.ID != id || j.Target != p.String() {
		return Reference{}, errTarget
	}
	if _, err = n.routeArgument(ctx, p, j.Gateway, j.Device, j.Metric, "add"); err != nil {
		return Reference{}, errTarget
	}
	return n.restoreDefaultRoute(ctx, j, p)
}
