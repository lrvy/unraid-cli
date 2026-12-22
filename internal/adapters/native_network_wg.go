package adapters

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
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

const wgTool = "/usr/bin/wg"
const wgRoot = "/boot/config/wireguard"
const wgCreate = "network.wireguard.tunnel.create"
const wgUpdate = "network.wireguard.tunnel.update"
const wgDelete = "network.wireguard.tunnel.delete"
const wgAddPeer = "network.wireguard.peer.add"
const wgDeletePeer = "network.wireguard.peer.delete"

// Only the credential channel supplies PrivateKey or Config. No serialized form of this
// type is used in receipts, commands, or an adapter error.
type WireGuardChange struct {
	Address, PublicKey, AllowedIP string
	PrivateKey                    string `json:"-"`
	Config                        string `json:"-"`
	ListenPort                    int
	Confirm                       bool
}

var wgName = regexp.MustCompile(`^wg(0|[1-9][0-9]?)$`)

func validWGName(name string) bool {
	if !wgName.MatchString(name) {
		return false
	}
	// rc.wireguard derives 172.31.(200+N).0/24 for the corresponding Docker table.
	id, _ := strconv.Atoi(name[2:])
	return id <= 55
}
func wgKey(s string) ([]byte, error) {
	b, e := base64.StdEncoding.Strict().DecodeString(s)
	if e != nil || len(b) != 32 || bytes.Equal(b, make([]byte, 32)) || base64.StdEncoding.EncodeToString(b) != s {
		return nil, errTarget
	}
	return b, nil
}
func wgPublicKey(s string) (string, error) {
	b, e := wgKey(s)
	if e != nil {
		return "", e
	}
	k, e := ecdh.X25519().NewPrivateKey(b)
	if e != nil {
		return "", errTarget
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

type wgPeer struct {
	key        string
	ips        []netip.Prefix
	start, end int
}
type wgDisk struct {
	lines          []string
	peers          []wgPeer
	port, portLine int
	address        netip.Prefix
	pub            string
}

func wgConfig(b []byte) (wgDisk, error) {
	var d wgDisk
	d.portLine = -1
	if len(b) == 0 || bytes.ContainsRune(b, '\r') || bytes.ContainsRune(b, 0) {
		return d, errTarget
	}
	d.lines = strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	section := ""
	var p *wgPeer
	seen := map[string]bool{}
	for i, raw := range d.lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if line == "[Interface]" && section == "" {
			section = "interface"
			continue
		}
		if line == "[Peer]" && section != "" {
			if p != nil {
				p.end = i
			}
			d.peers = append(d.peers, wgPeer{start: i, end: len(d.lines)})
			p = &d.peers[len(d.peers)-1]
			section = "peer"
			seen = map[string]bool{}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if !ok || section == "" || k == "" || v == "" {
			return d, errTarget
		}
		if seen[k] && k != "PostUp" && k != "PostDown" && k != "PreUp" && k != "PreDown" {
			return d, errTarget
		}
		seen[k] = true
		switch section {
		case "interface":
			switch k {
			case "PrivateKey":
				pk, e := wgPublicKey(v)
				if e != nil {
					return d, e
				}
				d.pub = pk
			case "ListenPort":
				port, e := strconv.Atoi(v)
				if e != nil || port < 1 || port > 65535 {
					return d, errTarget
				}
				d.port = port
				d.portLine = i
			case "Address":
				// Address-only forms from the WebUI obtain their subnet from .cfg.
				address, e := netip.ParsePrefix(v)
				if e != nil {
					ip, e := netip.ParseAddr(v)
					if e != nil {
						return d, errTarget
					}
					address = netip.PrefixFrom(ip, ip.BitLen())
				}
				if !wgAddress(address.Addr()) {
					return d, errTarget
				}
				d.address = address
			case "SaveConfig":
				if !strings.EqualFold(v, "false") {
					return d, errTarget
				}
			}
		case "peer":
			switch k {
			case "PublicKey":
				if _, e := wgKey(v); e != nil {
					return d, e
				}
				p.key = v
			case "AllowedIPs":
				for _, ip := range strings.Split(v, ",") {
					network, e := netip.ParsePrefix(strings.TrimSpace(ip))
					if e != nil {
						return d, errTarget
					}
					p.ips = append(p.ips, network.Masked())
				}
			}
		}
	}
	if d.pub == "" || !d.address.IsValid() {
		return d, errTarget
	}
	keys := map[string]bool{d.pub: true}
	for _, p := range d.peers {
		if p.key == "" || keys[p.key] {
			return d, errTarget
		}
		keys[p.key] = true
	}
	return d, nil
}
func wgAddress(ip netip.Addr) bool {
	return ip.IsValid() && ip.IsGlobalUnicast() && !ip.Is4In6() && ip.Zone() == ""
}
func wgConf(lines []string) []byte { return []byte(strings.Join(lines, "\n") + "\n") }

type wgRunning struct {
	Up        bool
	PublicKey string
	Port      int
	Peers     map[string][]string
}

func (n NativeNetwork) wgLive(ctx context.Context, name string) (wgRunning, error) {
	var r wgRunning
	list, e := n.run.run(ctx, wgTool, "show", "interfaces")
	if e != nil {
		return r, e
	}
	if !slices.Contains(strings.Fields(list), name) {
		return r, nil
	}
	r.Up = true
	pk, e := n.run.run(ctx, wgTool, "show", name, "public-key")
	if e != nil {
		return r, e
	}
	r.PublicKey = strings.TrimSpace(pk)
	if _, e = wgKey(r.PublicKey); e != nil {
		return r, e
	}
	port, e := n.run.run(ctx, wgTool, "show", name, "listen-port")
	if e != nil {
		return r, e
	}
	r.Port, e = strconv.Atoi(strings.TrimSpace(port))
	if e != nil || r.Port < 1 || r.Port > 65535 {
		return r, errTarget
	}
	rows, e := n.run.run(ctx, wgTool, "show", name, "allowed-ips")
	if e != nil {
		return r, e
	}
	r.Peers = map[string][]string{}
	for _, row := range strings.Split(strings.TrimSpace(rows), "\n") {
		if row == "" {
			continue
		}
		f := strings.Fields(row)
		if len(f) < 2 {
			return r, errTarget
		}
		if _, e := wgKey(f[0]); e != nil {
			return r, e
		}
		if _, dup := r.Peers[f[0]]; dup {
			return r, errTarget
		}
		r.Peers[f[0]] = []string{}
		for _, v := range f[1:] {
			if v == "(none)" && len(f) == 2 {
				continue
			}
			ip, e := netip.ParsePrefix(v)
			if e != nil {
				return r, errTarget
			}
			r.Peers[f[0]] = append(r.Peers[f[0]], ip.Masked().String())
		}
		slices.Sort(r.Peers[f[0]])
	}
	return r, nil
}

type wgState struct {
	config, meta []byte
	boot         string
	live         wgRunning
}

func wgOptional(path string) ([]byte, error) {
	info, e := os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	if e != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errTarget
	}
	return regular(path)
}
func (n NativeNetwork) wgState(ctx context.Context, name string) (wgState, error) {
	var s wgState
	if !validWGName(name) {
		return s, errTarget
	}
	root := n.path(wgRoot)
	if p, e := filepath.EvalSymlinks(root); e != nil || p != root {
		return s, errTarget
	}
	if p, e := filepath.EvalSymlinks(n.path("/etc/wireguard")); e != nil || p != root {
		return s, errTarget
	}
	var e error
	s.config, e = wgOptional(filepath.Join(root, name+".conf"))
	if e != nil {
		return s, e
	}
	s.meta, e = wgOptional(filepath.Join(root, name+".cfg"))
	if e != nil {
		return s, e
	}
	s.boot, e = file(n.path("/proc/sys/kernel/random/boot_id"))
	if e != nil || s.boot == "" {
		return s, errTarget
	}
	s.live, e = n.wgLive(ctx, name)
	if e != nil {
		return s, e
	}
	_, e = os.Stat(n.path("/sys/class/net/" + name))
	if (e == nil) != s.live.Up || e != nil && !errors.Is(e, os.ErrNotExist) {
		return s, errTarget
	}
	return s, nil
}
func (s wgState) generation() string {
	b, _ := json.Marshal(s.live)
	return hash(strings.Join([]string{s.boot, strconv.FormatBool(s.config != nil), disk.Hash(s.config), strconv.FormatBool(s.meta != nil), disk.Hash(s.meta), string(b)}, "\n"))
}
func (n NativeNetwork) WireGuardVersion(ctx context.Context, key string) (string, error) {
	name, ok := strings.CutPrefix(key, "tunnel:")
	if !ok {
		return "", errTarget
	}
	s, e := n.wgState(ctx, name)
	if e != nil {
		return "", e
	}
	return s.generation(), nil
}

func (n NativeNetwork) wgLock(name string) (func(), error) {
	path := n.path("/run/unraid-cli-wireguard-" + name + ".lock")
	fd, e := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		syscall.Close(fd)
		return nil, e
	}
	return func() { syscall.Flock(fd, syscall.LOCK_UN); syscall.Close(fd) }, nil
}

// Preserve all unrelated native bytes and refuse a last-moment out-of-band
// change. Exclusive creation never replaces a concurrent creator's file.
func wgStore(path string, old, next []byte) error {
	observed, e := wgOptional(path)
	if e != nil || !bytes.Equal(old, observed) || (old == nil) != (observed == nil) {
		return errTarget
	}
	switch {
	case next == nil:
		if old == nil {
			return nil
		}
		return os.Remove(path)
	case old == nil:
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		_, w := f.Write(next)
		s := f.Sync()
		c := f.Close()
		return errors.Join(w, s, c)
	default:
		if bytes.Equal(old, next) {
			return nil
		}
		return disk.Write(path, next)
	}
}

type wgChangePlan struct {
	conf, meta []byte
	command    []string
	route      *wgPeerRoute
}

func wgBuild(in WireGuardChange) ([]byte, []byte, error) {
	a, e := netip.ParsePrefix(in.Address)
	if e != nil || !wgAddress(a.Addr()) || a.String() != in.Address || a.Bits() == 0 || in.ListenPort < 1 || in.ListenPort > 65535 {
		return nil, nil, errTarget
	}
	secret := in.PrivateKey
	if secret == "" {
		key, e := ecdh.X25519().GenerateKey(rand.Reader)
		if e != nil {
			return nil, nil, e
		}
		// Match wg genkey's canonical clamped private key representation.
		b := key.Bytes()
		b[0] &= 248
		b[31] &= 127
		b[31] |= 64
		secret = base64.StdEncoding.EncodeToString(b)
	}
	pk, e := wgPublicKey(secret)
	if e != nil {
		return nil, nil, e
	}
	conf := wgConf([]string{"[Interface]", "PrivateKey=" + secret, "Address=" + a.Addr().String(), "ListenPort=" + strconv.Itoa(in.ListenPort)})
	return conf, wgServerMetadata(pk, a.Masked()), nil
}
func wgServerMetadata(pk string, network netip.Prefix) []byte {
	protocol, networkKey := "", "Network:0"
	if network.Addr().Is6() {
		protocol, networkKey = "6", "Network6:0"
	}
	return wgConf([]string{`PublicKey:0="` + pk + `"`, `PROT:0="` + protocol + `"`, networkKey + `="` + network.String() + `"`, `UPNP:0="no"`, `NAT:0="no"`})

}

func wgPeerMeta(b []byte, idx int, add bool, addr string) ([]byte, error) {
	if bytes.ContainsRune(b, '\r') {
		return nil, errTarget
	}
	var out []string
	seen := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(b), "\n"), "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			out = append(out, line)
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || seen[key] {
			return nil, errTarget
		}
		seen[key] = true
		label, num, ok := strings.Cut(key, ":")
		index, e := strconv.Atoi(num)
		if !ok || e != nil || num != strconv.Itoa(index) || index < 0 {
			return nil, errTarget
		}
		if index < idx {
			out = append(out, line)
			continue
		}
		if add {
			return nil, errTarget
		}
		if index > idx {
			out = append(out, label+":"+strconv.Itoa(index-1)+"="+value)
		}
	}
	if add {
		out = append(out, "TYPE:"+strconv.Itoa(idx)+`="0"`, "Address:"+strconv.Itoa(idx)+`="`+addr+`"`)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return wgConf(out), nil
}

func (n NativeNetwork) wgExports(name string, from int) error {
	entries, e := os.ReadDir(n.path(wgRoot + "/peers"))
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	marker := "-" + name + "-"
	for _, entry := range entries {
		base := entry.Name()
		_, suffix, ok := strings.Cut(base, marker)
		if !ok {
			continue
		}
		index, _, ok := strings.Cut(suffix, ".")
		i, e := strconv.Atoi(index)
		// Exported client credentials/QR images would have to be revoked and
		// renumbered together with the parent WebUI metadata.
		if !ok || e != nil || i >= from {
			return errTarget
		}
	}
	return nil
}

func wgSameLive(live wgRunning, d wgDisk) bool {
	if !live.Up {
		return true
	}
	if d.pub != live.PublicKey || d.port != 0 && d.port != live.Port || len(d.peers) != len(live.Peers) {
		return false
	}
	for _, p := range d.peers {
		actual, ok := live.Peers[p.key]
		if !ok {
			return false
		}
		expected := make([]string, 0, len(p.ips))
		for _, ip := range p.ips {
			expected = append(expected, ip.String())
		}
		slices.Sort(expected)
		if !slices.Equal(actual, expected) {
			return false
		}
	}
	return true
}

func wgNetwork(d wgDisk, meta []byte) (netip.Prefix, error) {
	key := "Network:0"
	if d.address.Addr().Is6() {
		key = "Network6:0"
	}
	v := parseINI(string(meta))[""][key]
	if v == "" {
		return d.address.Masked(), nil
	}
	prefix, e := netip.ParsePrefix(v)
	if e != nil || prefix != prefix.Masked() || !prefix.Contains(d.address.Addr()) || prefix.Bits() == 0 {
		return netip.Prefix{}, errTarget
	}
	return prefix, nil
}
func (n NativeNetwork) wgPeerChange(ctx context.Context, name, action string, in WireGuardChange, s wgState, d wgDisk) (wgChangePlan, error) {
	p := wgChangePlan{conf: s.config, meta: s.meta}
	if _, e := wgKey(in.PublicKey); e != nil || in.PublicKey == d.pub {
		return p, errTarget
	}
	ip, e := netip.ParsePrefix(in.AllowedIP)
	if e != nil || ip.String() != in.AllowedIP || !wgAddress(ip.Addr()) || ip.Bits() != ip.Addr().BitLen() || ip.Addr() == d.address.Addr() {
		return p, errTarget
	}
	subnet, e := wgNetwork(d, s.meta)
	if e != nil || !subnet.Contains(ip.Addr()) {
		return p, errTarget
	}
	// Prevent route theft from an existing peer and disallow VPN-provider
	// metadata (types 7/8) whose native routing setup differs from a server peer.
	for k, v := range parseINI(string(s.meta))[""] {
		if strings.HasPrefix(k, "TYPE:") && (v == "7" || v == "8") {
			return p, errTarget
		}
	}
	idx := -1
	for i, peer := range d.peers {
		if peer.key == in.PublicKey {
			idx = i
			continue
		}
		for _, allowed := range peer.ips {
			if allowed.Contains(ip.Addr()) {
				return p, errTarget
			}
		}
	}
	if action == wgAddPeer {
		if idx >= 0 {
			return p, errTarget
		}
		idx = len(d.peers)
		meta := s.meta
		if meta == nil {
			meta = wgServerMetadata(d.pub, subnet)
		}
		p.meta, e = wgPeerMeta(meta, idx+1, true, ip.Addr().String())
		if e != nil {
			return p, e
		}
		p.conf = wgConf(append(slices.Clone(d.lines), "", "[Peer]", "PublicKey="+in.PublicKey, "AllowedIPs="+ip.String()))
		p.command = []string{"set", name, "peer", in.PublicKey, "allowed-ips", ip.String()}
	} else {
		if idx < 0 || len(d.peers[idx].ips) != 1 || d.peers[idx].ips[0] != ip {
			return p, errTarget
		}
		peer := d.peers[idx]
		// Remove the separator inserted before this block, retaining any
		// separator belonging to a following peer. A round trip must leave
		// the original canonical imported config eligible for deletion.
		first, last := peer.start, peer.end
		if first > 0 && d.lines[first-1] == "" {
			first--
		}
		if last < len(d.lines) && last > first && d.lines[last-1] == "" {
			last--
		}
		p.conf = wgConf(append(slices.Clone(d.lines[:first]), d.lines[last:]...))
		p.meta, e = wgPeerMeta(s.meta, idx+1, false, "")
		if e != nil {
			return p, e
		}
		p.command = []string{"set", name, "peer", in.PublicKey, "remove"}
	}
	if s.live.Up {
		client, ok := ctx.Value(networkPeerKey{}).(netip.Addr)
		if !ok || !client.IsValid() || ip.Contains(client.Unmap().WithZone("")) {
			return p, errTarget
		}
		route, e := n.wgPeerRoute(ctx, name, action, in.AllowedIP)
		if e != nil {
			return p, e
		}
		p.route = &route
	}
	if e := n.wgExports(name, idx+1); e != nil {
		return p, e
	}
	return p, nil
}

// Check for native resources that would also have to be removed. Never
// delete a same-name Docker bridge, policy routing table or client export
// under a tunnel grant without proving ownership of those resources.
func (n NativeNetwork) wgStandalone(ctx context.Context, name string) error {
	start, e := wgOptional(n.path(wgRoot + "/autostart"))
	if e != nil {
		return e
	}
	if slices.Contains(strings.Fields(string(start)), name) {
		return errTarget
	}
	if e = n.wgExports(name, 0); e != nil {
		return e
	}
	sock := n.path("/var/run/docker.sock")
	if st, e := os.Stat(sock); e == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return errTarget
		}
		_, e = NewDocker(sock).network(ctx, name)
		if !errors.Is(e, errEngineAbsent) {
			return errTarget
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	table, _ := strconv.Atoi(name[2:])
	table += 200
	for _, family := range []string{"-4", "-6"} {
		for _, kind := range []string{"rule", "route"} {
			args := []string{"-j", family, kind, "show"}
			if kind == "route" {
				args = append(args, "table", "all")
			}
			raw, e := n.run.run(ctx, "/sbin/ip", args...)
			if e != nil {
				return e
			}
			var entries []struct {
				Table                           json.RawMessage
				Dev, IIF, OIF, IifName, OifName string
				From                            string `json:"src"`
				Nexthops                        []struct{ Dev string }
			}
			if json.Unmarshal([]byte(raw), &entries) != nil || entries == nil {
				return errTarget
			}
			for _, entry := range entries {
				if strings.Trim(string(entry.Table), `"`) == strconv.Itoa(table) || entry.Dev == name || entry.IIF == name || entry.OIF == name || entry.IifName == name || entry.OifName == name || entry.From == "172.31."+strconv.Itoa(table)+".0/24" {
					return errTarget
				}
				for _, hop := range entry.Nexthops {
					if hop.Dev == name {
						return errTarget
					}
				}
			}
		}
	}

	return nil
}
func (n NativeNetwork) planWG(ctx context.Context, name, action string, in WireGuardChange, s wgState) (wgChangePlan, error) {
	p := wgChangePlan{conf: s.config, meta: s.meta}
	if action == wgCreate || action == wgImport {
		if s.config != nil || s.meta != nil || s.live.Up {
			return p, errTarget
		}
		if e := n.wgStandalone(ctx, name); e != nil {
			return p, e
		}
		if action == wgImport {
			doc, e := parseWGImport(in.Config)
			if e != nil {
				return p, e
			}
			return doc.plan, nil
		}
		var e error
		p.conf, p.meta, e = wgBuild(in)
		return p, e
	}
	if s.config == nil {
		return p, errTarget
	}
	if action == wgDelete && len(s.config) == 0 {
		if !in.Confirm || s.live.Up || s.meta != nil {
			return p, errTarget
		}
		return wgChangePlan{}, n.wgStandalone(ctx, name)
	}
	d, e := wgConfig(s.config)
	metadata := parseINI(string(s.meta))[""]
	if saved, ok := metadata["PublicKey:0"]; ok && saved != d.pub {
		return p, errTarget
	}
	if e != nil || !wgSameLive(s.live, d) {
		return p, errTarget
	}
	switch action {
	case wgUpdate:
		if s.live.Up && d.port != in.ListenPort && len(d.peers) > 0 {
			peer, ok := ctx.Value(networkPeerKey{}).(netip.Addr)
			if !ok || !peer.IsValid() {
				return p, errTarget
			}
			addr := peer.Unmap().WithZone("")
			for _, p := range d.peers {
				for _, prefix := range p.ips {
					if prefix.Contains(addr) {
						return wgChangePlan{}, errTarget
					}
				}
			}
		}
		if in.ListenPort < 1 || in.ListenPort > 65535 {
			return p, errTarget
		}
		line := "ListenPort=" + strconv.Itoa(in.ListenPort)
		if d.portLine < 0 {
			index := len(d.lines)
			if len(d.peers) > 0 {
				index = d.peers[0].start
			}
			d.lines = slices.Insert(d.lines, index, line)
		} else {
			d.lines[d.portLine] = line
		}
		p.conf = wgConf(d.lines)
		p.command = []string{"set", name, "listen-port", strconv.Itoa(in.ListenPort)}
		return p, nil
	case wgDelete:
		if !in.Confirm || s.live.Up || len(d.peers) != 0 && !n.wgOwnsPeerConfig(name, s, d) {
			return p, errTarget
		}
		if e = n.wgStandalone(ctx, name); e != nil {
			return p, e
		}
		return wgChangePlan{}, nil
	case wgAddPeer, wgDeletePeer:
		return n.wgPeerChange(ctx, name, action, in, s, d)
	default:
		return p, errTarget
	}
}
func (n NativeNetwork) ChangeWireGuard(ctx context.Context, action, name string, in WireGuardChange) (Reference, error) {
	if !slices.Contains([]string{wgCreate, wgImport, wgUpdate, wgDelete, wgAddPeer, wgDeletePeer}, action) || !validWGName(name) {
		return Reference{}, ErrNotApplied
	}
	if e := authorize(ctx, action, "tunnel:"+name); e != nil {
		return Reference{}, e
	}
	unlock, e := n.wgLock(name)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	defer unlock()
	before, e := n.wgState(ctx, name)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	plan, e := n.planWG(ctx, name, action, in, before)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	// Re-observe at dispatch, including the live peer mappings and boot ID.
	now, e := n.wgState(ctx, name)
	if e != nil || now.generation() != before.generation() {
		return Reference{}, ErrNotApplied
	}
	meta := n.path(filepath.Join(wgRoot, name+".cfg"))
	conf := n.path(filepath.Join(wgRoot, name+".conf"))
	if e = wgStore(meta, before.meta, plan.meta); e != nil {
		return Reference{}, e
	}
	if e = wgStore(conf, before.config, plan.conf); e != nil {
		_ = wgStore(meta, plan.meta, before.meta)
		return Reference{}, e
	}
	observe, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if plan.route != nil {
		r := plan.route
		current, readErr := r.read(observe, n)
		if readErr != nil || !r.unchanged(current) {
			if wgStore(conf, plan.conf, before.config) == nil && wgStore(meta, plan.meta, before.meta) == nil {
				return Reference{}, ErrNotApplied
			}
			return Reference{}, errors.New("WireGuard peer route changed concurrently")
		}
		routeErr := r.command(ctx, n, r.operation)
		actualRoute, e := r.read(observe, n)
		if routeErr != nil || e != nil || !r.matchesNew(actualRoute) {
			if r.restore(observe, n) == nil && wgStore(conf, plan.conf, before.config) == nil && wgStore(meta, plan.meta, before.meta) == nil {
				restored, e := n.wgState(observe, name)
				if e == nil && restored.generation() == before.generation() {
					return Reference{}, ErrNotApplied
				}
			}
			return Reference{}, errors.New("WireGuard peer route not verified")
		}
	}
	if before.live.Up && len(plan.command) > 0 {
		_, _ = n.run.run(ctx, wgTool, plan.command...)
	}
	actual, e := n.wgState(observe, name)
	if e != nil || actual.boot != before.boot || actual.live.Up != before.live.Up || !bytes.Equal(actual.config, plan.conf) || !bytes.Equal(actual.meta, plan.meta) || (actual.config == nil) != (plan.conf == nil) {
		// Re-reading the new state failed (or did not match). Restore the
		// previous saved files and route, then only claim not-applied when the
		// restored generation is proven.
		if (plan.route == nil || plan.route.restore(observe, n) == nil) && wgStore(conf, plan.conf, before.config) == nil && wgStore(meta, plan.meta, before.meta) == nil && before.live.Up {
			_, _ = n.run.run(observe, wgTool, "set", name, "down")
		}
		if restored, re := n.wgState(observe, name); e == nil && re == nil && restored.generation() == before.generation() {
			return Reference{}, ErrNotApplied
		}
		return Reference{}, errors.New("WireGuard saved state could not be verified")
	}
	if actual.config != nil {
		d, parseErr := wgConfig(actual.config)
		if parseErr != nil || !wgSameLive(actual.live, d) {
			previous, parseErr := wgConfig(before.config)
			// On a proven native refusal, restore both saved files. Do not revert a
			// live change made by an independent administrator.
			if parseErr == nil && wgSameLive(actual.live, previous) && (plan.route == nil || plan.route.restore(observe, n) == nil) && wgStore(conf, plan.conf, before.config) == nil && wgStore(meta, plan.meta, before.meta) == nil {
				restored, e := n.wgState(observe, name)
				if e == nil && restored.generation() == before.generation() {
					return Reference{}, ErrNotApplied
				}
			}
			return Reference{}, errors.New("WireGuard live configuration could not be verified")
		}
	} else if e = n.wgStandalone(observe, name); e != nil {
		return Reference{}, errors.New("WireGuard removal could not be verified")
	}
	if plan.route != nil {
		r, e := plan.route.read(observe, n)
		if e != nil || !plan.route.matchesNew(r) {
			return Reference{}, errors.New("WireGuard post-change route not verified")
		}
	}
	status := "inactive"
	if actual.live.Up {
		status = "active"
	}
	if actual.config == nil {
		status = "absent"
	}
	values := map[string]string{"interface_state": status, "config_generation": actual.generation()}
	if actual.config != nil {
		d, err := wgConfig(actual.config)
		if err != nil {
			return Reference{}, err
		}
		values["local_public_key"] = d.pub
		values["listen_port"] = strconv.Itoa(d.port)
		values["peer_count"] = strconv.Itoa(len(d.peers))
	}
	if actual.live.Up {
		// A configured peer may be offline. Report its most recent observation
		// separately from evidence that the kernel accepted the configuration.
		latest, err := n.wgHandshake(observe, name, actual.live)
		if err != nil {
			return Reference{}, err
		}
		values["latest_handshake_unix"] = strconv.FormatInt(latest, 10)
	}
	return Reference{Ref: name + ":" + status + ":" + actual.generation(), Values: values}, nil
}

func (n NativeNetwork) wgHandshake(ctx context.Context, name string, state wgRunning) (int64, error) {
	raw, err := n.run.run(ctx, wgTool, "show", name, "latest-handshakes")
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	var latest int64
	for line := range strings.SplitSeq(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return 0, errTarget
		}
		_, ok := state.Peers[fields[0]]
		if !ok || seen[fields[0]] {
			return 0, errTarget
		}
		seen[fields[0]] = true
		epoch, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || epoch < 0 {
			return 0, errTarget
		}
		latest = max(latest, epoch)
	}
	if len(seen) != len(state.Peers) {
		return 0, errTarget
	}
	return latest, nil
}
