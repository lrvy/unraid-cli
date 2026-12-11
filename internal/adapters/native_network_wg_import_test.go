package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func testWGImport(address, peer string) string {
	return "[Interface]\r\n# user note removed\r\nAddress = " + address + "\r\nPrivateKey = " + fKey("A") + "\r\nListenPort = 51820\r\n\r\n[Peer]\r\nPublicKey = " + fKey("B") + "\r\nAllowedIPs = " + peer + "\r\n"
}
func TestNativeNetworkWireGuardImport(t *testing.T) {
	for _, tc := range []struct{ server, peer, network string }{{"10.45.0.1/24", "10.45.0.3/32", "10.45.0.0/24"}, {"2001:db8:5::1/64", "2001:db8:5::2/128", "2001:db8:5::/64"}} {
		f := fixtureWG(t)
		raw := testWGImport(tc.server, tc.peer)
		if _, e := f.ChangeWireGuard(WithGrant(context.Background(), wgCreate, []string{"tunnel:" + testWG}), wgImport, testWG, WireGuardChange{Config: raw}); e == nil {
			t.Fatal("creation grant authorized import")
		}
		ref, e := f.change(wgImport, WireGuardChange{Config: raw})
		if e != nil || ref.Values["interface_state"] != "inactive" || ref.Values["peer_count"] != "1" || ref.Values["listen_port"] != "51820" || f.writes != 0 {
			t.Fatalf("unexpected inactive import: %v", e)
		}
		if data, e := json.Marshal(ref); e != nil || strings.Contains(string(data), fKey("A")) {
			t.Fatal("private material in receipt")
		}
		conf, e := os.ReadFile(f.path(wgRoot + "/" + testWG + ".conf"))
		if e != nil || strings.Contains(string(conf), "user note") || strings.Contains(string(conf), "\r") {
			t.Fatal("unverified imported config")
		}
		meta, e := os.ReadFile(f.path(wgRoot + "/" + testWG + ".cfg"))
		if e != nil || !strings.Contains(string(meta), tc.network) || !strings.Contains(string(meta), "Address:1") || strings.Contains(string(meta), fKey("A")) {
			t.Fatal("missing metadata or private material in public metadata")
		}
		if _, e = f.change(wgImport, WireGuardChange{Config: raw}); !errors.Is(e, ErrNotApplied) {
			t.Fatal("overwrote existing tunnel")
		}
		if _, e = f.change(wgDeletePeer, WireGuardChange{PublicKey: fKey("B"), AllowedIP: tc.peer}); e != nil {
			t.Fatal(e)
		}
	}
}
func TestNativeNetworkWireGuardImportSchema(t *testing.T) {
	raw := testWGImport("10.45.0.1/24", "10.45.0.3/32")
	for _, text := range []string{
		strings.Replace(raw, "[Peer]", "PostUp = placeholder\n[Peer]", 1),
		strings.Replace(raw, "[Peer]", "Table = auto\n[Peer]", 1),
		strings.Replace(raw, "[Peer]", "DNS = 192.0.2.1\n[Peer]", 1),
		raw + "Endpoint = 192.0.2.1:51820\n",
		raw + "PresharedKey = " + fKey("C") + "\n",
		strings.Replace(raw, "10.45.0.3/32", "10.45.0.0/24", 1),
		strings.Replace(raw, "10.45.0.3/32", "198.51.100.2/32", 1),
		strings.Replace(raw, "10.45.0.3/32", "10.45.0.1/32", 1),
		raw + "[Peer]\nPublicKey=" + fKey("C") + "\nAllowedIPs=10.45.0.3/32\n",
		strings.Replace(raw, "[Peer]", "[Interface]\n[Peer]", 1),
		strings.Repeat("#", 64<<10) + raw,
	} {
		if _, e := parseWGImport(text); e == nil {
			t.Fatal("accepted invalid wireguard import")
		}
	}
}
func TestNativeNetworkWireGuardImportDelete(t *testing.T) {
	f := fixtureWG(t)
	raw := testWGImport("10.45.0.1/24", "10.45.0.3/32")
	in := WireGuardChange{Confirm: true}
	if _, e := f.change(wgImport, WireGuardChange{Config: raw}); e != nil {
		t.Fatal(e)
	}
	f.enable()
	extra := WireGuardChange{PublicKey: fKey("C"), AllowedIP: "10.45.0.4/32"}
	if _, e := f.change(wgAddPeer, extra); e != nil {
		t.Fatal(e)
	}
	if _, e := f.change(wgUpdate, WireGuardChange{ListenPort: 53103}); e != nil {
		t.Fatal(e)
	}
	if _, e := f.change(wgDeletePeer, extra); e != nil {
		t.Fatal(e)
	}
	f.live = nil
	if e := os.Remove(f.path("/sys/class/net/" + testWG)); e != nil {
		t.Fatal(e)
	}
	originalRunner := f.run
	f.run = func(ctx context.Context, path string, args ...string) (string, error) {
		if path == "/sbin/ip" && slices.Equal(args, []string{"-j", "-6", "rule", "show"}) {
			return `[{"iifname":"wg1","table":130}]`, nil
		}
		return originalRunner.run(ctx, path, args...)
	}
	if _, e := f.change(wgDelete, in); !errors.Is(e, ErrNotApplied) {
		t.Fatal("removed tunnel referenced by IPv6 routing rule")
	}
	f.run = originalRunner
	backup := wgRoot + "/wg1.conf.bak"
	putServiceFixture(t, f.NativeNetwork, backup, "manual copy")
	if _, e := f.change(wgDelete, in); !errors.Is(e, ErrNotApplied) {
		t.Fatal("ignored extra tunnel state")
	}
	if e := os.Remove(f.path(backup)); e != nil {
		t.Fatal(e)
	}
	cfg := wgRoot + "/wg1.cfg"
	original, e := os.ReadFile(f.path(cfg))
	if e != nil {
		t.Fatal(e)
	}
	putServiceFixture(t, f.NativeNetwork, cfg, string(original)+"External:1=\"yes\"\n")
	if _, e := f.change(wgDelete, in); !errors.Is(e, ErrNotApplied) {
		t.Fatal("removed unowned peer fields")
	}
	putServiceFixture(t, f.NativeNetwork, cfg, string(original))
	ref, e := f.change(wgDelete, in)
	if e != nil || ref.Values["interface_state"] != "absent" {
		t.Fatalf("delete inactive imported peer config: %v", e)
	}
	for _, p := range []string{cfg, wgRoot + "/wg1.conf"} {
		if _, e := os.Lstat(f.path(p)); !os.IsNotExist(e) {
			t.Fatal("tunnel configuration remains")
		}
	}
	if b, e := os.ReadFile(f.path(wgRoot + "/wg2.conf")); e != nil || string(b) != "unrelated\n" {
		t.Fatal("changed an unrelated tunnel")
	}
}
