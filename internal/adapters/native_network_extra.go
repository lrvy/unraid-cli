package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const extraAction = "network.network_extra.update"
const extraConfig = "/boot/config/network-extra.cfg"
const extraRestore = "/boot/config/plugins/unraid-cli/recovery/restore-network-extra.sh"
const showInterfaces = "/usr/local/emhttp/webGui/scripts/show_interfaces"
const extraRollbackLimit = 20 * time.Second

// Same sequence as 7.4.1 reload_services, without replacing any unrelated at
// job. NTP does not consume network-extra.cfg (rc.library.source).
var extraServices = []string{"rpc", "nfsd", "nginx", "sshd", "avahidaemon", "samba"}
var extraInterface = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,14}$`)
var defaultExtra = regexp.MustCompile(`^(br|bond|eth|wlan|wg)[0-9]+(\.[0-9]+)?$`)

type extraSettings struct{ include, exclude []string }

func extraSelector(s string) bool {
	if extraInterface.MatchString(s) && strings.Count(s, ".") <= 1 && !strings.Contains(s, ":") {
		return true
	}
	ip, e := netip.ParseAddr(s)
	return e == nil && ip.IsGlobalUnicast() && !ip.Is4In6() && ip.Zone() == "" && ip.String() == s
}

func (n NativeNetwork) extraFile() ([]byte, error) {
	p := n.path(extraConfig)
	if _, e := os.Lstat(p); errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	return regular(p)
}

// The upstream service scripts source this file in a shell. Accept only its
// two data assignments before invoking even the read-only show helper.
func readExtraConfig(b []byte) (extraSettings, error) {
	var out extraSettings
	seen := map[string]bool{}
	for line := range strings.SplitSeq(string(b), "\n") {
		v := strings.Trim(strings.TrimSuffix(line, "\r"), " \t")
		if v == "" || strings.HasPrefix(v, "#") {
			continue
		}
		k, val, ok := strings.Cut(v, "=")
		if !ok || seen[k] || (k != "include_interfaces" && k != "exclude_interfaces") || len(val) < 2 || val[0] != '"' || val[len(val)-1] != '"' {
			return out, errTarget
		}
		seen[k] = true
		raw := val[1 : len(val)-1]
		if len(raw) > 2048 {
			return out, errTarget
		}
		words := strings.Fields(raw)
		for _, w := range words {
			if !extraSelector(w) {
				return out, errTarget
			}
		}
		if k == "include_interfaces" {
			out.include = words
		} else {
			out.exclude = words
		}
	}
	return out, nil
}

type extraKernel map[string][]string

func (n NativeNetwork) extraKernel(ctx context.Context) (extraKernel, error) {
	out, e := n.run.run(ctx, "/sbin/ip", "-j", "address", "show", "scope", "global", "primary", "-deprecated")
	if e != nil {
		return nil, e
	}
	var rows []struct {
		Ifname   string
		AddrInfo []struct{ Scope, Local string } `json:"addr_info"`
	}
	if json.Unmarshal([]byte(out), &rows) != nil || rows == nil {
		return nil, errTarget
	}
	devices := extraKernel{}
	for _, r := range rows {
		for _, a := range r.AddrInfo {
			// iproute2 on 7.4.1 can emit an empty object for an address
			// removed by the scope and lifetime filters.
			if a.Scope == "" && a.Local == "" {
				continue
			}
			ip, err := netip.ParseAddr(a.Local)
			if err != nil {
				return nil, errTarget
			}
			if a.Scope == "global" && ip.IsGlobalUnicast() {
				devices[r.Ifname] = append(devices[r.Ifname], ip.String())
			}
		}
		slices.Sort(devices[r.Ifname])
	}
	return devices, nil
}

func (k extraKernel) target(s string) (string, []string, error) {
	if a := k[s]; len(a) > 0 {
		return s, a, nil
	}
	var found string
	for d, addrs := range k {
		if slices.Contains(addrs, s) {
			if found != "" {
				return "", nil, errTarget
			}
			found = d
		}
	}
	if found == "" {
		return "", nil, errTarget
	}
	return found, []string{s}, nil
}

type extraTarget struct{ add, remove, incNames, excNames []string }

func (k extraKernel) validate(s extraSettings, peer string) (extraTarget, error) {
	var t extraTarget
	names := map[string]bool{}
	for i, list := range [][]string{s.include, s.exclude} {
		if len(strings.Join(list, " ")) > 2048 {
			return t, errTarget
		}
		for _, sel := range list {
			if !extraSelector(sel) {
				return t, errTarget
			}
			dev, addresses, e := k.target(sel)
			if e != nil || names[dev] || sel != dev && len(k[dev]) != 1 || slices.Contains([]string{"eth0", "wlan0", "br0", "bond0", "lo"}, dev) || (i == 1 && dev == peer) {
				return t, errTarget
			}
			names[dev] = true
			if i == 0 {
				t.incNames = append(t.incNames, dev)
				t.add = append(t.add, addresses...)
			} else {
				t.excNames = append(t.excNames, dev)
				t.remove = append(t.remove, addresses...)
			}
		}
	}
	if peer != "lo" && !defaultExtra.MatchString(peer) && !slices.Contains(t.incNames, peer) {
		return t, errTarget
	}
	return t, nil
}

func (n NativeNetwork) ExtraVersion(ctx context.Context) (string, error) {
	b, e := n.extraFile()
	if e != nil {
		return "", e
	}
	if _, e := readExtraConfig(b); e != nil {
		return "", e
	}
	devices, e := n.extraKernel(ctx)
	if e != nil {
		return "", e
	}
	peer, e := n.peerDevice(ctx)
	if e != nil {
		return "", e
	}
	boot, e := file(n.path("/proc/sys/kernel/random/boot_id"))
	if e != nil || boot == "" {
		return "", errTarget
	}
	listeners, e := n.nginxListenAddrs(ctx)
	if e != nil {
		return "", e
	}
	running, e := n.extraActive()
	if e != nil {
		return "", e
	}
	shown, e := n.run.run(ctx, showInterfaces)
	if e != nil {
		return "", e
	}
	payload, _ := json.Marshal([]any{devices, listeners, running, shown})
	return hash(boot + "\x00" + peer + "\x00" + string(b) + "\x00" + string(payload)), nil
}

func extraSetMatches(have, include, exclude []string) bool {
	for _, v := range include {
		if !slices.Contains(have, v) {
			return false
		}
	}
	for _, v := range exclude {
		if slices.Contains(have, v) {
			return false
		}
	}
	return true
}

var nginxSocketOwner = regexp.MustCompile(`\("nginx",pid=([1-9][0-9]*),`)

func (n NativeNetwork) nginxListenAddrs(ctx context.Context) ([]string, error) {
	// The Unraid rc script records the WebUI master PID. A container's nginx
	// on another address or an unrelated port cannot prove a WebUI binding.
	master, err := file(n.path("/var/run/nginx.pid"))
	if err != nil || strings.Trim(master, "0123456789") != "" || master == "" || master[0] == '0' {
		return nil, errTarget
	}
	comm, err := file(n.path(filepath.Join("/proc", master, "comm")))
	if err != nil || comm != "nginx" {
		return nil, errTarget
	}
	ini, err := file(n.path("/var/local/emhttp/nginx.ini"))
	if err != nil {
		return nil, err
	}
	config := parseINI(ini)[""]
	publicPort := config["NGINX_PORT"]
	switch config["NGINX_USESSL"] {
	case "no":
	case "yes", "auto":
		publicPort = config["NGINX_PORTSSL"]
	default:
		return nil, errTarget
	}
	if !validManagementField("PORT", publicPort) {
		return nil, errTarget
	}
	raw, err := n.run.run(ctx, "/sbin/ss", "-H", "-ltnp")
	if err != nil {
		return nil, err
	}
	unique := map[string]bool{}
	for line := range strings.SplitSeq(raw, "\n") {
		owners := nginxSocketOwner.FindAllStringSubmatch(line, -1)
		if len(owners) == 0 {
			continue
		}
		cols := strings.Fields(line)
		if len(cols) < 6 || cols[0] != "LISTEN" {
			return nil, errTarget
		}
		host, port, err := net.SplitHostPort(cols[3])
		if err != nil {
			return nil, errTarget
		}
		if port != publicPort {
			continue
		}
		hostOwned := false
		for _, owner := range owners {
			if owner[1] == master {
				hostOwned = true
				break
			}
			status, err := file(n.path(filepath.Join("/proc", owner[1], "status")))
			if err != nil {
				return nil, err
			}
			for line := range strings.SplitSeq(status, "\n") {
				if parent, ok := strings.CutPrefix(line, "PPid:"); ok && strings.TrimSpace(parent) == master {
					hostOwned = true
				}
			}
		}
		if !hostOwned {
			continue
		}
		a, err := netip.ParseAddr(host)
		if err != nil || a.IsUnspecified() {
			return nil, errTarget
		}
		if !a.IsLoopback() {
			unique[a.Unmap().String()] = true
		}
	}
	if len(unique) == 0 {
		return nil, errTarget
	}
	return slices.Sorted(maps.Keys(unique)), nil
}

func (n NativeNetwork) extraActive() (map[string]bool, error) {
	procs, err := os.ReadDir(n.path("/proc"))
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, entry := range procs {
		if !entry.IsDir() || strings.Trim(entry.Name(), "0123456789") != "" {
			continue
		}
		name, e := file(n.path(filepath.Join("/proc", entry.Name(), "comm")))
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return nil, e
		}
		if slices.Contains([]string{"rpcbind", "rpc.mountd", "avahi-daemon", "smbd", "sshd", "nginx"}, name) {
			out[name] = true
		}
	}
	return out, nil
}

func sortedAddresses(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

func (n NativeNetwork) extraServiceConfig(service string, addresses, names []string) bool {
	if service == "nginx" {
		return true
	}
	var path, key, flag string
	switch service {
	case "rpcbind":
		path = "/etc/default/rpc"
		key = "RPCBIND_OPTS"
		flag = "-h"
	case "rpc.mountd":
		path = "/etc/default/nfs"
		key = "RPC_NFSD_BIND"
		flag = "-H"
	case "avahi-daemon":
		path = "/etc/avahi/avahi-daemon.conf"
		key = "allow-interfaces"
	case "smbd":
		path = "/etc/samba/smb-names.conf"
		key = "interfaces"
	case "sshd":
		path = "/etc/ssh/sshd_config"
	default:
		return false
	}
	raw, e := file(n.path(path))
	if e != nil {
		return false
	}
	var have []string
	if service == "sshd" {
		for line := range strings.SplitSeq(raw, "\n") {
			f := strings.Fields(line)
			if len(f) >= 2 && f[0] == "ListenAddress" {
				have = append(have, f[1])
			}
		}
	} else {
		// The native rc scripts generate one assignment. Avahi's INI
		// assignment belongs to the server section.
		section := ""
		if service == "avahi-daemon" {
			section = "server"
		}
		value := parseINI(raw)[section][key]
		if service == "avahi-daemon" {
			return slices.Equal(sortedAddresses(strings.Split(value, ",")), sortedAddresses(names))
		}
		f := strings.Fields(value)
		if flag != "" {
			for i := 0; i < len(f); i += 2 {
				if i+1 >= len(f) || f[i] != flag {
					return false
				}
				have = append(have, f[i+1])
			}
		} else {
			have = f
		}
	}
	var got []string
	for _, s := range have {
		s, _, _ = strings.Cut(s, "/")
		ip, e := netip.ParseAddr(s)
		if e != nil {
			return false
		}
		if !ip.IsLoopback() {
			got = append(got, ip.String())
		}
	}
	want := slices.Clone(addresses)
	if service == "smbd" {
		conf, e := file(n.path(ident))
		if e != nil {
			return false
		}
		if parseINI(conf)[""]["USE_NETBIOS"] == "yes" {
			want = slices.DeleteFunc(want, func(s string) bool { return strings.Contains(s, ":") })
		}
	}
	return slices.Equal(sortedAddresses(got), sortedAddresses(want))
}

// The 7.4.1 show_interfaces and Avahi helpers can append a selected IP
// after its interface name. Accept the repeated address only when the output
// also contains the unambiguous kernel interface that owns it.
func (k extraKernel) bindingNames(selectors []string) ([]string, bool) {
	var names []string
	for _, selector := range selectors {
		dev, _, err := k.target(selector)
		if err != nil || !slices.Contains(selectors, dev) {
			return nil, false
		}
		if dev == selector {
			names = append(names, dev)
		}
	}
	return names, true
}

func (n NativeNetwork) extraReadback(ctx context.Context, peer string, k extraKernel, t extraTarget, previously map[string]bool) bool {
	dev, e := n.peerDevice(ctx)
	if e != nil || dev != peer {
		return false
	}
	actual, e := n.run.run(ctx, showInterfaces)
	if e != nil {
		return false
	}
	selectors := strings.Fields(actual)
	names, ok := k.bindingNames(selectors)
	if !ok || !extraSetMatches(names, t.incNames, t.excNames) || peer != "lo" && !slices.Contains(names, peer) {
		return false
	}
	raw, e := file(n.path("/var/local/emhttp/nginx.ini"))
	if e != nil {
		return false
	}
	active := strings.Fields(parseINI(raw)[""]["NGINX_BIND"])
	var expect []string
	for _, name := range names {
		if len(k[name]) == 0 {
			return false
		}
		expect = append(expect, k[name]...)
	}
	if !slices.Equal(sortedAddresses(expect), sortedAddresses(active)) || !extraSetMatches(active, t.add, t.remove) || len(active) == 0 {
		return false
	}
	sockets, e := n.nginxListenAddrs(ctx)
	if e != nil || !slices.Equal(sockets, sortedAddresses(active)) {
		return false
	}
	if peer != "lo" {
		connected := false
		for _, addr := range k[peer] {
			if slices.Contains(sockets, addr) {
				connected = true
			}
		}
		if !connected {
			return false
		}
	}
	running, e := n.extraActive()
	if e != nil {
		return false
	}
	for name := range previously {
		if !running[name] {
			return false
		}
	}
	for name := range running {
		if !n.extraServiceConfig(name, active, selectors) {
			return false
		}
	}
	return true
}

func renderExtra(s extraSettings) []byte {
	return []byte("include_interfaces=\"" + strings.Join(s.include, " ") + "\"\nexclude_interfaces=\"" + strings.Join(s.exclude, " ") + "\"\n")
}
func extraRecoveryScript(s extraSettings) string {
	// Native selectors have been validated as interface names or IPs.
	return "#!/bin/sh\nset -eu\numask 077\ntmp=$(mktemp /boot/config/.network-extra-XXXXXX)\ntrap 'rm -f \"$tmp\"' EXIT\ncat >\"$tmp\" <<'UNRAID_NETWORK_EXTRA'\n" + string(renderExtra(s)) + "UNRAID_NETWORK_EXTRA\nmv \"$tmp\" /boot/config/network-extra.cfg\nfor svc in " + strings.Join(extraServices, " ") + "; do /etc/rc.d/rc.$svc update; done\n"
}

func (n NativeNetwork) UpdateExtra(ctx context.Context, include, exclude []string) (Reference, error) {
	if e := authorize(ctx, extraAction, "host"); e != nil {
		return Reference{}, e
	}
	before, e := n.extraFile()
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	old, e := readExtraConfig(before)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	k, e := n.extraKernel(ctx)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	peer, e := n.peerDevice(ctx)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	want := extraSettings{include, exclude}
	t, e := k.validate(want, peer)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	// Do not start a cross-service reload with an unknown management listener.
	if _, e := n.nginxListenAddrs(ctx); e != nil {
		return Reference{}, ErrNotApplied
	}
	beforeProcs, e := n.extraActive()
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	data := renderExtra(want)
	if bytes.Equal(before, data) && n.extraReadback(ctx, peer, k, t, beforeProcs) {
		return Reference{Ref: "network-extra:" + hash(string(data)) + ":nginx-listeners"}, nil
	}
	if e = disk.Write(n.path(extraRestore), []byte(extraRecoveryScript(old))); e != nil {
		return Reference{}, ErrNotApplied
	}
	if check, e := n.extraFile(); e != nil || !bytes.Equal(check, before) {
		return Reference{}, ErrNotApplied
	}
	if e = disk.Write(n.path(extraConfig), data); e != nil {
		return Reference{}, e
	}
	// Every failure after the rejected bytes reached disk restores the
	// observed configuration before the error is reported.
	for _, svc := range extraServices {
		if _, e = n.run.run(ctx, filepath.Join("/etc/rc.d", "rc."+svc), "update"); e != nil {
			if n.restoreExtra(ctx, before, data) {
				return Reference{}, ErrNotApplied
			}
			return Reference{}, fmt.Errorf("network extra reload of %s failed and the previous configuration could not be verified: %w", svc, e)
		}
	}
	verifyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		check, e := n.extraFile()
		if e == nil && bytes.Equal(check, data) && n.extraReadback(verifyCtx, peer, k, t, beforeProcs) {
			return Reference{Ref: "network-extra:" + hash(string(data)) + ":nginx-listeners"}, nil
		}
		select {
		case <-verifyCtx.Done():
			if n.restoreExtra(ctx, before, data) {
				return Reference{}, ErrNotApplied
			}
			return Reference{}, fmt.Errorf("network extra readback timed out and the previous configuration could not be verified: %w", verifyCtx.Err())
		case <-tick.C:
		}
	}
}

// restoreExtra puts a failed network-extra update back to its observed
// configuration: it writes the original bytes back and reloads every service
// again so the running daemons no longer follow the rejected file, then checks
// that the file is unchanged and the listeners still reflect it. The write and
// reloads use a fresh deadline because the caller's context may already be
// expired or cancelled (a timeout is one of the failure modes being rolled
// back). It never touches the file unless it still holds the rejected data:
// an independent administrator's edit is reported as "not restored" instead
// of being overwritten.
func (n NativeNetwork) restoreExtra(ctx context.Context, before, rejected []byte) bool {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), extraRollbackLimit)
	defer cancel()
	now, e := n.extraFile()
	if e != nil || !bytes.Equal(now, rejected) || disk.Write(n.path(extraConfig), before) != nil {
		return false
	}
	for _, svc := range extraServices {
		if _, e = n.run.run(rollback, filepath.Join("/etc/rc.d", "rc."+svc), "update"); e != nil {
			return false
		}
	}
	old, e := readExtraConfig(before)
	if e != nil {
		return false
	}
	back, e := n.extraFile()
	if e != nil || !bytes.Equal(back, before) {
		return false
	}
	// The reload re-reads every listener from the restored file. Verify the
	// same evidence as an applied update, when the restore deadline allows.
	k, e := n.extraKernel(rollback)
	if e != nil {
		return false
	}
	peer, e := n.peerDevice(rollback)
	if e != nil {
		return false
	}
	t, e := k.validate(old, peer)
	if e != nil {
		return false
	}
	return n.extraReadback(rollback, peer, k, t, nil)
}
