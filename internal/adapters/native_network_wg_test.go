package adapters

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type wgFixture struct {
	routes      map[string]bool
	rejectRoute bool
	NativeNetwork
	t              *testing.T
	live           *wgRunning
	rules          string
	writes         int
	reject, ignore bool
}

const testWG = "wg1"

func fixtureWG(t *testing.T) *wgFixture {
	t.Helper()
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	f := &wgFixture{NativeNetwork: NativeNetwork{root: dir}, t: t, rules: "[]", routes: map[string]bool{}}
	for _, dir := range []string{wgRoot, "/etc", "/run", "/sys/class/net"} {
		if e = os.MkdirAll(f.path(dir), 0700); e != nil {
			t.Fatal(e)
		}
	}
	if e = os.Symlink(f.path(wgRoot), f.path("/etc/wireguard")); e != nil {
		t.Fatal(e)
	}
	putServiceFixture(t, f.NativeNetwork, "/proc/sys/kernel/random/boot_id", "boot-a")
	putServiceFixture(t, f.NativeNetwork, wgRoot+"/wg2.conf", "unrelated\n")
	f.run = f.tool
	return f
}
func (f *wgFixture) tool(ctx context.Context, path string, args ...string) (string, error) {
	f.t.Helper()
	if path == "/sbin/ip" && slices.Equal(args, []string{"-j", "-4", "rule", "show"}) {
		return f.rules, nil
	}
	if path == "/sbin/ip" && slices.Equal(args, []string{"-j", "-6", "rule", "show"}) {
		return "[]", nil
	}
	if path == "/sbin/ip" && (slices.Equal(args, []string{"-j", "-4", "route", "show", "table", "all"}) || slices.Equal(args, []string{"-j", "-6", "route", "show", "table", "all"})) {
		return "[]", nil
	}
	if path == "/sbin/ip" && len(args) == 6 && args[0] == "-j" && args[2] == "route" && args[3] == "get" && args[4] == "fibmatch" {
		f.t.Helper()
		r := wgFib{Dev: "eth0", Dst: "default", Gateway: "10.0.0.1", Protocol: "dhcp"}
		if f.routes[args[5]] {
			r = wgFib{Dev: testWG, Dst: args[5], Protocol: "boot", Scope: "link"}
		}
		b, _ := json.Marshal([]wgFib{r})
		return string(b), nil
	}
	if path == "/sbin/ip" && len(args) >= 8 && args[1] == "route" && args[4] == "dev" && args[5] == testWG && args[6] == "proto" && args[7] == "boot" {
		if f.rejectRoute {
			return "", errors.New("synthetic route refusal")
		}
		ip, _, _ := strings.Cut(args[3], "/")
		switch args[2] {
		case "add":
			f.routes[ip] = true
		case "del":
			delete(f.routes, ip)
		default:
			f.t.Fatal("unexpected route operation")
		}
		return "", nil
	}
	if path != wgTool {
		f.t.Fatal("unexpected tool", path)
	}
	if slices.Equal(args, []string{"show", "interfaces"}) {
		if f.live != nil {
			return "wg1", nil
		}
		return "", nil
	}
	if f.live == nil || len(args) < 3 || args[1] != testWG {
		f.t.Fatal("unexpected tunnel read")
	}
	if args[0] == "show" {
		switch args[2] {
		case "public-key":
			return f.live.PublicKey, nil
		case "listen-port":
			return strconv.Itoa(f.live.Port), nil
		case "latest-handshakes":
			var rows []string
			for _, key := range slices.Sorted(maps.Keys(f.live.Peers)) {
				rows = append(rows, key+"\t0")
			}
			return strings.Join(rows, "\n"), nil
		case "allowed-ips":
			var rows []string
			for _, key := range slices.Sorted(maps.Keys(f.live.Peers)) {
				rows = append(rows, key+"\t"+strings.Join(f.live.Peers[key], " "))
			}
			return strings.Join(rows, "\n"), nil
		}
	}
	if args[0] == "set" {
		f.writes++
		if f.reject {
			return "", errors.New("synthetic failure")
		}
		if f.ignore {
			return "", nil
		}
		if len(args) == 4 && args[2] == "listen-port" {
			f.live.Port, _ = strconv.Atoi(args[3])
			return "", nil
		}
		if args[2] == "peer" {
			if len(args) == 5 && args[4] == "remove" {
				delete(f.live.Peers, args[3])
				return "", nil
			}
			if len(args) == 6 && args[4] == "allowed-ips" {
				f.live.Peers[args[3]] = []string{args[5]}
				return "", nil
			}
		}
	}
	f.t.Fatal("unexpected WireGuard command shape")
	return "", errTarget
}

func (f *wgFixture) change(id string, in WireGuardChange) (Reference, error) {
	f.t.Helper()
	return f.ChangeWireGuard(WithGrant(WithNetworkPeer(f.t.Context(), "192.0.2.254:443"), id, []string{"tunnel:" + testWG}), id, testWG, in)
}
func (f *wgFixture) enable() {
	f.t.Helper()
	b, e := os.ReadFile(f.path(wgRoot + "/" + testWG + ".conf"))
	if e != nil {
		f.t.Fatal(e)
	}
	d, e := wgConfig(b)
	if e != nil {
		f.t.Fatal(e)
	}
	f.live = &wgRunning{Up: true, PublicKey: d.pub, Port: d.port, Peers: map[string][]string{}}
	for _, p := range d.peers {
		for _, ip := range p.ips {
			f.live.Peers[p.key] = append(f.live.Peers[p.key], ip.String())
		}
	}
	if e = os.Mkdir(f.path("/sys/class/net/"+testWG), 0700); e != nil {
		f.t.Fatal(e)
	}
}
func fKey(char string) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(char, 32)))
}
func TestNativeNetworkWireGuardRoundTrip(t *testing.T) {
	f := fixtureWG(t)
	before, e := f.WireGuardVersion(t.Context(), "tunnel:wg1")
	if e != nil {
		t.Fatal(e)
	}
	ref, e := f.change(wgCreate, WireGuardChange{Address: "10.77.0.1/24", ListenPort: 51820, PrivateKey: fKey("A")})
	if e != nil || !strings.HasPrefix(ref.Ref, "wg1:inactive:") {
		t.Fatal(e)
	}
	if strings.Contains(ref.Ref, fKey("A")) {
		t.Fatal("secret in receipt")
	}
	version, e := f.WireGuardVersion(t.Context(), "tunnel:wg1")
	if e != nil || version == before {
		t.Fatal("generation not updated", e)
	}
	if _, e := f.change(wgCreate, WireGuardChange{Address: "10.77.0.1/24", ListenPort: 51820}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("overwrote existing tunnel", e)
	}
	f.enable()
	peerA := WireGuardChange{PublicKey: fKey("B"), AllowedIP: "10.77.0.3/32"}
	peerB := WireGuardChange{PublicKey: fKey("C"), AllowedIP: "10.77.0.4/32"}
	for _, op := range []struct {
		id string
		in WireGuardChange
	}{{wgAddPeer, peerA}, {wgAddPeer, peerB}, {wgUpdate, WireGuardChange{ListenPort: 51824}}, {wgDeletePeer, peerA}} {
		ref, e = f.change(op.id, op.in)
		if e != nil || !strings.HasPrefix(ref.Ref, "wg1:active:") {
			t.Fatalf("%s %v", op.id, e)
		}
	}
	if ref.Values["latest_handshake_unix"] != "0" || ref.Values["peer_count"] != "1" {
		t.Fatal("unexpected WireGuard evidence")
	}
	if _, e := f.ChangeWireGuard(WithGrant(WithNetworkPeer(t.Context(), "10.77.0.4:12345"), wgUpdate, []string{"tunnel:" + testWG}), wgUpdate, testWG, WireGuardChange{ListenPort: 52994}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("changed port serving the current client")
	}
	peerSession := WithNetworkPeer(t.Context(), "10.77.0.4:12345")
	if _, e := f.ChangeWireGuard(WithGrant(peerSession, wgDeletePeer, []string{"tunnel:" + testWG}), wgDeletePeer, testWG, peerB); !errors.Is(e, ErrNotApplied) {
		t.Fatal("removed peer serving this request")
	}
	if len(f.live.Peers) != 1 || !slices.Equal(f.live.Peers[peerB.PublicKey], []string{peerB.AllowedIP}) || f.live.Port != 51824 {
		t.Fatal("active settings not reflected")
	}
	meta, _ := os.ReadFile(f.path(wgRoot + "/wg1.cfg"))
	if !strings.Contains(string(meta), `Address:1="10.77.0.4"`) || strings.Contains(string(meta), "Address:2=") {
		t.Fatal("WebUI peer indexes did not move")
	}
	if _, e = f.change(wgDelete, WireGuardChange{Confirm: true}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("active tunnel removed")
	}
	if _, e = f.change(wgDeletePeer, peerB); e != nil {
		t.Fatal(e)
	}
	f.live = nil
	if e = os.Remove(f.path("/sys/class/net/" + testWG)); e != nil {
		t.Fatal(e)
	}
	if _, e = f.change(wgDelete, WireGuardChange{}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("removed without confirmation")
	}
	if ref, e = f.change(wgDelete, WireGuardChange{Confirm: true}); e != nil || !strings.HasPrefix(ref.Ref, "wg1:absent:") {
		t.Fatal(e)
	}
	if _, e = os.Lstat(f.path(wgRoot + "/wg1.cfg")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("saved metadata remains")
	}
	b, _ := os.ReadFile(f.path(wgRoot + "/wg2.conf"))
	if string(b) != "unrelated\n" {
		t.Fatal("sibling tunnel changed")
	}
}
func TestNativeNetworkWireGuardValidation(t *testing.T) {
	f := fixtureWG(t)
	in := WireGuardChange{Address: "fd77::1/64", ListenPort: 51820}
	for _, name := range []string{"../wg1", "wg000", "wg56", "wg1;"} {
		if _, e := f.WireGuardVersion(t.Context(), "tunnel:"+name); e == nil {
			t.Fatal("invalid interface")
		}
	}
	if _, e := f.ChangeWireGuard(WithGrant(t.Context(), wgCreate, []string{"tunnel:wg2"}), wgCreate, testWG, in); e == nil {
		t.Fatal("wrong grant")
	}
	f.rules = `[{"table":201,"src":"172.31.201.0/24"}]`
	if _, e := f.change(wgCreate, in); !errors.Is(e, ErrNotApplied) {
		t.Fatal("ignored ownership conflict")
	}
	f.rules = "[]"
	if _, e := f.change(wgCreate, WireGuardChange{Address: "10.4.0.1/24\nPostUp=test", ListenPort: 1}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("invalid address accepted")
	}
	if _, e := f.change(wgCreate, in); e != nil {
		t.Fatal(e)
	}
	if _, e := f.change(wgAddPeer, WireGuardChange{PublicKey: fKey("D"), AllowedIP: "fd77::11/128"}); e != nil {
		t.Fatal(e)
	}
	for _, peer := range []WireGuardChange{
		{PublicKey: fKey("D"), AllowedIP: "fd77::11/128"},
		{PublicKey: fKey("E"), AllowedIP: "fd77::11/128"},
		{PublicKey: fKey("E"), AllowedIP: "fd78::10/128"},
		{PublicKey: fKey("E"), AllowedIP: "::/0"},
		{PublicKey: fKey("E"), AllowedIP: "fd77::1/128"},
	} {
		if _, e := f.change(wgAddPeer, peer); !errors.Is(e, ErrNotApplied) {
			t.Fatal("invalid peer accepted")
		}
	}
	putServiceFixture(t, f.NativeNetwork, wgRoot+"/peers/peer-fixture-wg1-1.conf", "fixture")
	if _, e := f.change(wgDeletePeer, WireGuardChange{PublicKey: fKey("D"), AllowedIP: "fd77::11/128"}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("orphaned exported peer")
	}
}

func TestNativeNetworkWireGuardUnchangedKernelRestoresDisk(t *testing.T) {
	for _, reject := range []bool{false, true} {
		f := fixtureWG(t)
		if _, e := f.change(wgCreate, WireGuardChange{Address: "10.100.0.1/24", ListenPort: 5000}); e != nil {
			t.Fatal(e)
		}
		f.enable()
		f.ignore = !reject
		f.reject = reject
		old, e := f.WireGuardVersion(t.Context(), "tunnel:wg1")
		if e != nil {
			t.Fatal(e)
		}
		if _, e := f.change(wgAddPeer, WireGuardChange{PublicKey: fKey("G"), AllowedIP: "10.100.0.3/32"}); !errors.Is(e, ErrNotApplied) {
			t.Fatal("unchanged kernel reported as success", e)
		}
		now, e := f.WireGuardVersion(t.Context(), "tunnel:wg1")
		if e != nil || old != now || f.writes != 1 {
			t.Fatal("rollback did not restore original generation", e)
		}
	}
}

func TestNativeNetworkWireGuardPeerRouteRefusalRestores(t *testing.T) {
	f := fixtureWG(t)
	if _, e := f.change(wgCreate, WireGuardChange{Address: "10.55.0.1/24", ListenPort: 51820}); e != nil {
		t.Fatal(e)
	}
	f.enable()
	before, e := f.WireGuardVersion(t.Context(), "tunnel:wg1")
	if e != nil {
		t.Fatal(e)
	}
	f.rejectRoute = true
	if _, e := f.change(wgAddPeer, WireGuardChange{PublicKey: fKey("Q"), AllowedIP: "10.55.0.2/32"}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("kernel route refusal ignored", e)
	}
	after, e := f.WireGuardVersion(t.Context(), "tunnel:wg1")
	if e != nil || after != before || f.writes != 0 || len(f.routes) > 0 {
		t.Fatal("route denial left changes", e)
	}
}
