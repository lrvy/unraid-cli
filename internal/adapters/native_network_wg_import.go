package adapters

import (
	"bytes"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
)

const wgImport = "network.wireguard.tunnel.import"

type wgImportDocument struct {
	address   netip.Prefix
	port      int
	publicKey string
	peers     []wgPeer
	plan      wgChangePlan
}

// The existing-disk parser deliberately tolerates additional WebUI settings.
// Imports have a narrower grammar: rebuild both files from validated data, so
// a supplied comment, unknown directive, or hook can never be installed.
func parseWGImport(raw string) (wgImportDocument, error) {
	var out wgImportDocument
	if raw == "" || len(raw) > 64<<10 || strings.ContainsRune(raw, 0) {
		return out, errTarget
	}
	section := ""
	var private, address string
	var lines []string
	for line := range strings.SplitSeq(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.ContainsRune(line, '\r') {
			return out, errTarget
		}
		line = strings.Trim(line, " \t")
		if line == "" || line[0] == '#' {
			continue
		}
		if line == "[Interface]" || line == "[Peer]" {
			section = line
			lines = append(lines, line)
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.Trim(k, " \t")
		v = strings.Trim(v, " \t")
		if !ok || v == "" {
			return out, errTarget
		}
		switch {
		case section == "[Interface]" && k == "PrivateKey":
			private = v
		case section == "[Interface]" && k == "Address":
			address = v
		case section == "[Interface]" && k == "ListenPort":
			port, e := strconv.Atoi(v)
			if e != nil || v != strconv.Itoa(port) {
				return out, errTarget
			}
		case section == "[Peer]" && k == "PublicKey":
		case section == "[Peer]" && k == "AllowedIPs":
			ip, e := netip.ParsePrefix(v)
			if e != nil || v != ip.String() || ip.Bits() != ip.Addr().BitLen() || !wgAddress(ip.Addr()) {
				return out, errTarget
			}
		default:
			return out, errTarget
		}
		lines = append(lines, k+"="+v)
	}
	d, e := wgConfig(wgConf(lines))
	if e != nil || private == "" || d.port < 1 {
		return out, errTarget
	}
	out.plan.conf, out.plan.meta, e = wgBuild(WireGuardChange{Address: address, ListenPort: d.port, PrivateKey: private})
	if e != nil {
		return wgImportDocument{}, errTarget
	}
	out.address, out.port, out.publicKey, out.peers = d.address, d.port, d.pub, d.peers
	seen := map[netip.Addr]bool{d.address.Addr(): true}
	for i, peer := range d.peers {
		if len(peer.ips) != 1 {
			return wgImportDocument{}, errTarget
		}
		ip := peer.ips[0]
		if !d.address.Contains(ip.Addr()) || seen[ip.Addr()] {
			return wgImportDocument{}, errTarget
		}
		seen[ip.Addr()] = true
		out.plan.conf = append(out.plan.conf, wgConf([]string{"", "[Peer]", "PublicKey=" + peer.key, "AllowedIPs=" + ip.String()})...)
		out.plan.meta, e = wgPeerMeta(out.plan.meta, i+1, true, ip.Addr().String())
		if e != nil {
			return wgImportDocument{}, errTarget
		}
	}
	return out, nil
}

// A tunnel grant can remove its own configured peers only when neither native
// file contains state beyond the strictly declarative server import format.
func (n NativeNetwork) wgOwnsPeerConfig(name string, s wgState, d wgDisk) bool {
	subnet, e := wgNetwork(d, s.meta)
	if e != nil {
		return false
	}
	addr := netip.PrefixFrom(d.address.Addr(), subnet.Bits())
	lines := slices.Clone(d.lines)
	for i, line := range lines {
		if strings.HasPrefix(line, "Address=") {
			lines[i] = "Address=" + addr.String()
		}
	}
	imported, e := parseWGImport(strings.Join(lines, "\n"))
	if e != nil || !bytes.Equal(imported.plan.conf, s.config) || !bytes.Equal(imported.plan.meta, s.meta) {
		return false
	}
	entries, e := os.ReadDir(n.path(wgRoot))
	if e != nil {
		return false
	}
	for _, entry := range entries {
		base := entry.Name()
		if base == name+".conf" || base == name+".cfg" {
			continue
		}
		base = strings.TrimPrefix(base, ".")
		if base == name || strings.HasPrefix(base, name+".") || strings.HasPrefix(base, name+"-") || strings.HasPrefix(base, name+"_") {
			return false
		}
	}
	return true
}
