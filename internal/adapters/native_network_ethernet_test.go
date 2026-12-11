package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type ethernetFixture struct {
	NativeNetwork
	t                            *testing.T
	devs                         map[string]ethernetDevice
	peer, sockets                string
	failStart, failINI, external bool
	calls                        []string
}

const ethernetFixtureConfig = "# retained comment\r\nIFNAME[0]=\"eth0\"\r\nIFNAME[1]=\"eth1\"\r\nPROTOCOL[1]=\"ipv4\"\r\nUSE_DHCP[1]=\"no\"\r\nIPADDR[1]=\"192.0.2.8\"\r\nNETMASK[1]=\"255.255.255.0\"\r\nSYSNICS=\"2\"\r\n"

func newEthernetFixture(t *testing.T) *ethernetFixture {
	t.Helper()
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	f := &ethernetFixture{NativeNetwork: NativeNetwork{root: root}, t: t, peer: "eth0", devs: map[string]ethernetDevice{}}
	putServiceFixture(t, f.NativeNetwork, ethernetConfig, ethernetFixtureConfig)
	putServiceFixture(t, f.NativeNetwork, "/proc/sys/kernel/random/boot_id", "test-boot")
	if e = os.Mkdir(f.path("/run"), 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.MkdirAll(f.path("/sys/class/net/eth1/device"), 0700); e != nil {
		t.Fatal(e)
	}
	f.run = f.runner
	f.mirror(true)
	return f
}
func (f *ethernetFixture) mirror(kernel bool) {
	f.t.Helper()
	b, e := os.ReadFile(f.path(ethernetConfig))
	if e != nil {
		f.t.Fatal(e)
	}
	fields, e := ethernetFields(b)
	if e != nil {
		f.t.Fatal(e)
	}
	var ini strings.Builder
	ini.WriteString("[eth1]\n")
	vlans, e := ethernetVLANs(fields, 1)
	if e != nil {
		f.t.Fatal(e)
	}
	if kernel {
		f.devs = map[string]ethernetDevice{"eth0": {Name: "eth0", Index: 1, MAC: "02:00:00:00:00:01", MTU: 1500, Flags: []string{"UP", "LOWER_UP"}, Addresses: []ethernetAddress{{Local: "198.51.100.1", PrefixLen: 24, Scope: "global"}}}}
	}
	ids := map[int]int{0: 0}
	for id, slot := range vlans {
		ids[slot] = id
	}
	for slot := 0; slot < len(ids); slot++ {
		id := ids[slot]
		name := "eth1"
		suffix := vlanSuffix(1, slot)
		d := ethernetDevice{Name: name, Index: 2 + slot, MAC: "02:00:00:00:00:02", MTU: 1500, Flags: []string{"UP", "LOWER_UP"}}
		if slot > 0 {
			name += "." + strconv.Itoa(id)
			d.Name = name
			d.Info.Kind = "vlan"
			d.Info.Data.ID = id
			d.Link = "eth1"
			fmt.Fprintf(&ini, "VLANID:%d=\"%d\"\n", slot, id)
		}
		if raw := fields["MTU[1]"]; raw != "" {
			d.MTU, _ = strconv.Atoi(raw)
		}
		for _, tag := range []string{"", "6"} {
			ip := fields["IPADDR"+tag+suffix]
			mask := fields["NETMASK"+tag+suffix]
			fmt.Fprintf(&ini, "IPADDR%s:%d=\"%s\"\n", tag, slot, ip)
			if ip != "" {
				bits, _ := strconv.Atoi(mask)
				if tag == "" {
					bits, _ = net.IPMask(net.ParseIP(mask).To4()).Size()
				}
				d.Addresses = append(d.Addresses, ethernetAddress{Local: ip, PrefixLen: bits, Scope: "global"})
			}
		}
		if kernel {
			f.devs[name] = d
		}
	}
	fmt.Fprintf(&ini, "MTU=\"%s\"\n", fields["MTU[1]"])
	putServiceFixture(f.t, f.NativeNetwork, "/var/local/emhttp/network.ini", ini.String())
}
func (f *ethernetFixture) runner(ctx context.Context, path string, args ...string) (string, error) {
	f.t.Helper()
	if path == "/sbin/ip" {
		if slices.Equal(args, []string{"-j", "-d", "address", "show"}) {
			var rows []ethernetDevice
			for _, v := range f.devs {
				rows = append(rows, v)
			}
			b, _ := json.Marshal(rows)
			return string(b), nil
		}
		if len(args) == 4 && slices.Equal(args[:3], []string{"-j", "route", "get"}) {
			return fmt.Sprintf(`[{"dev":%q}]`, f.peer), nil
		}
		if len(args) >= 4 && args[0] == "-j" && (args[1] == "-4" || args[1] == "-6") && (args[2] == "rule" || args[2] == "route") {
			return "[]", nil
		}
	}
	if path == "/sbin/ss" && slices.Equal(args, []string{"-H", "-n", "-a", "-t", "-u"}) {
		return f.sockets, nil
	}
	if path == inet1Tool && len(args) == 1 {
		f.calls = append(f.calls, args[0])
		if args[0] == "eth1_stop" {
			paths, e := filepath.Glob(f.path("/boot/config/plugins/unraid-cli/recovery/ethernet-*/restore.sh"))
			if e != nil || len(paths) == 0 {
				f.t.Fatal("no recovery script before stop")
			}
			return "", nil
		}
		if args[0] == "eth1_start" {
			if f.external {
				f.external = false
				putServiceFixture(f.t, f.NativeNetwork, ethernetConfig, ethernetFixtureConfig+"# console change\r\n")
				return "", errTarget
			}
			if f.failStart {
				f.failStart = false
				return "", nil
			}
			f.mirror(true)
			return "", nil
		}
	}
	if path == networkINITool && slices.Equal(args, []string{"eth1"}) {
		if f.failINI {
			f.failINI = false
			return "", errTarget
		}
		f.mirror(false)
		return "", nil
	}
	f.t.Fatalf("unexpected native command %s %v", path, args)
	return "", errTarget
}
func (f *ethernetFixture) change(id string, in EthernetChange) (Reference, error) {
	c := WithNetworkPeer(f.t.Context(), "198.51.100.46:31990")
	return f.ChangeEthernet(WithGrant(c, id, []string{"interface:eth1"}), id, "eth1", in)
}
func TestNativeNetworkEthernetAndVLAN(t *testing.T) {
	f := newEthernetFixture(t)
	initial, e := f.EthernetVersion(t.Context(), "interface:eth1")
	if e != nil {
		t.Fatal(e)
	}
	for _, op := range []struct {
		id string
		in EthernetChange
	}{
		{ethernetUpdate, EthernetChange{Address: "203.0.113.28/26", MTU: 1550, Confirm: true}},
		{ethernetUpdate, EthernetChange{Address: "2001:db8:1234::7/64", Confirm: true}},
		{vlanAdd, EthernetChange{VLAN: 20, Address: "10.30.0.1/24"}},
		{vlanAdd, EthernetChange{VLAN: 45}},
		{vlanRemove, EthernetChange{VLAN: 20, Confirm: true}},
	} {
		ref, e := f.change(op.id, op.in)
		if e != nil {
			t.Fatalf("%s: %v", op.id, e)
		}
		script, e := os.ReadFile(f.path(ref.Ref))
		if e != nil || !strings.Contains(string(script), "sha256sum") || !strings.Contains(string(script), "eth1_start") {
			t.Fatal("unusable local recovery")
		}
	}
	v, e := f.EthernetVersion(t.Context(), "interface:eth1")
	if e != nil || v == initial {
		t.Fatal("missing version change")
	}
	b, _ := os.ReadFile(f.path(ethernetConfig))
	s := string(b)
	for _, want := range []string{"# retained comment\r\n", "IFNAME[0]=\"eth0\"\r\n", "VLANID[1,1]=\"45\"\r\n", "PROTOCOL[1]=\"ipv4+ipv6\"\r\n", "NETMASK[1]=\"255.255.255.192\"\r\n"} {
		if !strings.Contains(s, want) {
			t.Fatalf("lost expected field %q", want)
		}
	}
	if strings.Contains(s, "10.30.0.1") || strings.Contains(s, "[1,2]") {
		t.Fatal("stale VLAN slot")
	}
	if _, e = f.change(vlanRemove, EthernetChange{VLAN: 45, Confirm: true}); e != nil {
		t.Fatal(e)
	}
}
func TestNativeNetworkEthernetPreflightAndRecovery(t *testing.T) {
	f := newEthernetFixture(t)
	in := EthernetChange{Address: "203.0.113.20/24", Confirm: true}
	if _, e := f.ChangeEthernet(WithGrant(WithNetworkPeer(t.Context(), "127.0.0.1:1"), ethernetUpdate, []string{"interface:eth0"}), ethernetUpdate, "eth1", in); e == nil {
		t.Fatal("wrong interface grant")
	}
	f.peer = "eth1"
	if _, e := f.change(ethernetUpdate, in); !errors.Is(e, ErrNotApplied) {
		t.Fatal("changed active client link")
	}
	f.peer = "wg0"
	if _, e := f.change(ethernetUpdate, in); !errors.Is(e, ErrNotApplied) {
		t.Fatal("changed unknown underlay")
	}
	f.peer = "eth0"
	if _, e := f.change(ethernetUpdate, EthernetChange{Address: "198.51.100.50/24", Confirm: true}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("stole active client subnet")
	}
	if _, e := f.change(ethernetUpdate, EthernetChange{Address: "192.0.2.1/24\nfoo", Confirm: true}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("invalid address accepted")
	}
	putServiceFixture(t, f.NativeNetwork, "/proc/191/comm", "dockerd")
	if _, e := f.change(ethernetUpdate, in); !errors.Is(e, ErrNotApplied) {
		t.Fatal("ignored active Docker")
	}
	if e := os.RemoveAll(f.path("/proc/191")); e != nil {
		t.Fatal(e)
	}
	if len(f.calls) > 0 {
		t.Fatal("side effects during preflight")
	}
	f.failStart = true
	if _, e := f.change(ethernetUpdate, in); !errors.Is(e, ErrNotApplied) {
		t.Fatalf("ignored live mismatch: %v", e)
	}
	b, _ := os.ReadFile(f.path(ethernetConfig))
	if string(b) != ethernetFixtureConfig || f.devs["eth1"].Addresses[0].Local != "192.0.2.8" || !slices.Equal(f.calls, []string{"eth1_stop", "eth1_start", "eth1_stop", "eth1_start"}) {
		t.Fatal("incomplete rollback")
	}
	f.external = true
	if _, e := f.change(ethernetUpdate, in); e == nil || errors.Is(e, ErrNotApplied) {
		t.Fatalf("unexpected external change outcome %v", e)
	}
	b, _ = os.ReadFile(f.path(ethernetConfig))
	if !strings.Contains(string(b), "# console change") {
		t.Fatal("overwrote external edit")
	}
}
func TestNativeNetworkVLANInUse(t *testing.T) {
	f := newEthernetFixture(t)
	if _, e := f.change(vlanAdd, EthernetChange{VLAN: 9, Address: "10.99.0.2/24"}); e != nil {
		t.Fatal(e)
	}
	before := len(f.calls)
	f.sockets = "tcp ESTAB 0 0 10.99.0.2:22 10.99.0.3:12345"
	if _, e := f.change(vlanRemove, EthernetChange{VLAN: 9, Confirm: true}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("removed VLAN with an active TCP connection")
	}
	f.sockets = ""
	alien := ethernetDevice{Name: "eth1.39", Index: 39, MTU: 1500, Link: "eth1"}
	alien.Info.Kind = "vlan"
	alien.Info.Data.ID = 39
	f.devs[alien.Name] = alien
	if _, e := f.change(ethernetUpdate, EthernetChange{MTU: 2000, Confirm: true}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("would stop an unmanaged VLAN")
	}
	if len(f.calls) != before {
		t.Fatal("link cycled during refusal")
	}
}
func TestNativeNetworkEthernetOtherDefaultRoute(t *testing.T) {
	f := newEthernetFixture(t)
	cfg := ethernetFixtureConfig + "GATEWAY[0]=\"198.51.100.254\"\r\nMETRIC[0]=\"12\"\r\n"
	putServiceFixture(t, f.NativeNetwork, ethernetConfig, cfg)
	calls := 0
	present := false
	f.run = func(ctx context.Context, path string, args ...string) (string, error) {
		if path == "/sbin/ip" && slices.Equal(args, []string{"-j", "-4", "route", "show", "default", "via", "198.51.100.254", "dev", "eth0"}) {
			calls++
			if present {
				return `[{"dst":"default","dev":"eth0","gateway":"198.51.100.254","metric":12}]`, nil
			}
			return "[]", nil
		}
		return f.runner(ctx, path, args...)
	}
	in := EthernetChange{MTU: 1520, Confirm: true}
	if _, e := f.change(ethernetUpdate, in); !errors.Is(e, ErrNotApplied) || len(f.calls) != 0 || calls == 0 {
		t.Fatal("would add a missing default route on another interface")
	}
	present = true
	if _, e := f.change(ethernetUpdate, in); e != nil {
		t.Fatalf("existing default route: %v", e)
	}
}

func TestNativeNetworkEthernetShellLiterals(t *testing.T) {
	valid := " \t# 保存配置\r\n\tDESCRIPTION[1]=\"备用网口 — lab\" \r\nIFNAME[1]=eth1\n"
	fields, e := ethernetFields([]byte(valid))
	if e != nil || fields["DESCRIPTION[1]"] != "备用网口 — lab" {
		t.Fatal("refused a native literal or ASCII-indented comment")
	}
	next, e := ethernetPatch([]byte(valid), map[string]string{"IFNAME[1]": "eth2"}, nil)
	if e != nil || !strings.HasPrefix(string(next), strings.Split(valid, "IFNAME")[0]) {
		t.Fatal("changed unrelated comments or descriptions")
	}
	for _, raw := range []string{"\u00a0# comment\n", "\u2003IFNAME[1]=eth1\n", "\v# comment\n", "\r# comment\n", "IFNAME[1]=eth1\r", "IFNAME[1]=eth1\u00a0\n", "DESCRIPTION[1]=unquoted text\n", "DESCRIPTION[1]=\"one\"\"two\"\n", "IFNAME[01]=eth1\n", "PATH=\"other\"\n", "VLANID[1,1]=\"9;10\"\n", "BONDNICS[1]=\"eth1\\eth2\"\n"} {
		if _, e := ethernetFields([]byte(raw)); e == nil {
			t.Errorf("accepted a nonliteral native record %q", raw)
		}
	}
	if _, e := ethernetPatch([]byte(valid), map[string]string{"IFNAME[1]": "eth2\n"}, nil); e == nil {
		t.Fatal("accepted a multiline replacement")
	}
}
