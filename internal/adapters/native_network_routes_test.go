package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestNativeRouteRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name, target, gateway, dev, dst, via, record string
	}{
		{"IPv4 device", "198.51.100.0/24", "", "br0", "198.51.100.0/24", "br0", `{"protocol":"boot","type":"unicast","dst":"198.51.100.0/24","dev":"br0","metric":42}`},
		{"IPv6 gateway", "2001:db8:1::/64", "2001:db8::1", "", "2001:db8:1::/64", "2001:db8::1", `{"table":"main","protocol":"boot","type":"unicast","dst":"2001:db8:1::/64","dev":"eth0","gateway":"2001:db8::1","metric":42}`},
		{"host", "198.51.100.1/32", "", "eth0", "198.51.100.1/32", "eth0", `{"table":"main","protocol":"boot","type":"unicast","dst":"198.51.100.1","dev":"eth0","metric":42}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := NativeNetwork{root: t.TempDir()}
			boot := n.path("/proc/sys/kernel/random/boot_id")
			if err := os.MkdirAll(filepath.Dir(boot), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(boot, []byte("boot-a\n"), 0600); err != nil {
				t.Fatal(err)
			}
			current := "[]"
			var calls []string
			prefix, err := routePrefix(tc.target)
			if err != nil {
				t.Fatal(err)
			}
			family := "-6"
			if prefix.Addr().Is4() {
				family = "-4"
			}
			n.run = func(_ context.Context, path string, args ...string) (string, error) {
				switch {
				case path == "/sbin/ip" && reflect.DeepEqual(args, []string{"-j", "-details", family, "route", "show", "table", "main", "exact", tc.target}):
					return current, nil
				case path == "/sbin/ip" && reflect.DeepEqual(args, []string{"-j", "link", "show", "dev", tc.dev}):
					return `[{"ifname":"` + tc.dev + `"}]`, nil
				case path == routeManager && len(args) == 1:
					calls = append(calls, args[0])
					switch args[0] {
					case tc.via + "_" + tc.dst + "_42_add":
						current = "[" + tc.record + "]"
					case tc.via + "_" + tc.dst + "_42_del":
						current = "[]"
					default:
						t.Fatalf("unexpected route argument %q", args[0])
					}
				default:
					t.Fatalf("unexpected call %q %q", path, args)
				}
				return "", nil
			}
			key := "route:" + tc.target
			before, err := n.RouteVersion(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			for _, add := range []bool{true, false} {
				op := "delete"
				if add {
					op = "add"
				}
				ctx := WithGrant(t.Context(), "network.routing_rule."+op, []string{key})
				ref, err := n.ChangeRoute(ctx, tc.target, tc.gateway, tc.dev, 42, add)
				if err != nil || ref.Ref == "" {
					t.Fatalf("change %v: ref=%+v err=%v", add, ref, err)
				}
				version, err := n.RouteVersion(ctx, key)
				if err != nil || (before == version) == add {
					t.Fatalf("version change %v: version=%q err=%v", add, version, err)
				}
				if _, err := n.ChangeRoute(ctx, tc.target, tc.gateway, tc.dev, 42, add); !errors.Is(err, ErrNotApplied) {
					t.Errorf("repeat command: %v", err)
				}
			}
			if len(calls) != 2 {
				t.Errorf("mutation count %d", len(calls))
			}
		})
	}
}

func TestNativeRouteVerificationFailure(t *testing.T) {
	const target = "198.51.100.0/24"
	const route = `{"table":"main","protocol":"boot","type":"unicast","dst":"198.51.100.0/24","dev":"eth1","gateway":"192.0.2.1","metric":42}`
	const neighbor = `{"table":"main","protocol":"boot","type":"unicast","dst":"198.51.100.0/24","dev":"eth1","gateway":"192.0.2.2","metric":2}`
	for _, tc := range []struct {
		name, before, after string
		add, dispatched     bool
	}{
		{"add ignored", "[]", "[]", true, true},
		{"delete ignored", "[" + route + "]", "[" + route + "]", false, true},
		{"unrelated change", "[" + neighbor + "]", "[" + route + "]", true, true},
		{"unexpected prefix", `[{"dst":"192.0.2.0/24"}]`, "[]", true, false},
		{"DHCP route", "[" + strings.Replace(route, "boot", "dhcp", 1) + "]", "[]", false, false},
		{"kernel route", "[" + strings.Replace(route, "boot", "kernel", 1) + "]", "[]", false, false},
		{"missing protocol", "[" + strings.Replace(route, "boot", "", 1) + "]", "[]", false, false},
		{"wrong table", "[" + strings.Replace(route, "main", "default", 1) + "]", "[]", false, false},
		{"source-specific", "[" + strings.Replace(route, "{", `{"from":"192.0.2.0/24",`, 1) + "]", "[]", false, false},
		{"shared metric", "[" + route + "," + strings.Replace(neighbor, `"metric":2`, `"metric":42`, 1) + "]", "[]", false, false},
		{"ambiguous delete", "[" + route + "," + route + "]", "[]", false, false},
		{"malformed table", "null", "[]", true, false},
		{"cannot read after", "[]", `[{]`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			n := NativeNetwork{run: func(_ context.Context, path string, args ...string) (string, error) {
				if path == routeManager {
					called = true
					return "", nil
				}
				if called {
					return tc.after, nil
				}
				return tc.before, nil
			}}
			op := "delete"
			if tc.add {
				op = "add"
			}
			ctx := WithGrant(t.Context(), "network.routing_rule."+op, []string{"route:" + target})
			ref, err := n.ChangeRoute(ctx, target, "192.0.2.1", "", 42, tc.add)
			if err == nil || ref.Ref != "" || called != tc.dispatched || errors.Is(err, ErrNotApplied) == tc.dispatched {
				t.Fatalf("ref=%v err=%v called=%v", ref, err, called)
			}
		})
	}
}

func TestNativeRouteInvalidOrUnauthorized(t *testing.T) {
	for _, tc := range []struct {
		target, gw, iface string
		metric            int
	}{
		{"198.51.100.42/24", "192.0.2.1", "", 1},
		{"198.51.100.0/24", "2001:db8::1", "", 1},
		{"198.51.100.0/24", "", "", 1},
		{"0.0.0.0/0", "", "eth0", 1},
		{"0.0.0.0/0", "192.0.2.1", "", 1},
		{"::/0", "2001:db8::1", "", 1},
		{"198.51.100.0/24", "192.0.2.1", "eth0", 1},
		{"198.51.100.0/24", "", "eth0_up", 1},
		{"198.51.100.0/24", "", "eth0", 0},
		{"2001:db8::/32", "fe80::1%eth0", "", 1},
	} {
		n := NativeNetwork{run: func(context.Context, string, ...string) (string, error) {
			t.Fatal("invalid input reached native tool")
			return "", nil
		}}
		for _, op := range []string{"add", "delete"} {
			ctx := WithGrant(t.Context(), "network.routing_rule."+op, []string{"route:" + tc.target})
			if _, err := n.ChangeRoute(ctx, tc.target, tc.gw, tc.iface, tc.metric, op == "add"); !errors.Is(err, ErrNotApplied) {
				t.Errorf("%s %+v: %v", op, tc, err)
			}
		}
	}
	n := NativeNetwork{run: func(context.Context, string, ...string) (string, error) {
		t.Fatal("unauthorized input reached native tool")
		return "", nil
	}}
	for _, ctx := range []context.Context{
		t.Context(),
		WithGrant(t.Context(), "network.routing_rule.delete", []string{"route:198.51.100.0/24"}),
		WithGrant(t.Context(), "network.routing_rule.add", []string{"route:192.0.2.0/24"}),
	} {
		if _, err := n.ChangeRoute(ctx, "198.51.100.0/24", "", "eth0", 1, true); err == nil {
			t.Fatal("accepted missing or mismatched grant")
		}
	}
}

type defaultRouteFixture struct {
	t                                              *testing.T
	n                                              NativeNetwork
	target, gw, iface, dev, protocol, fib, postFib string
	peer, local, peerPort, gatewayPath, policy     string
	metric                                         int
	changed                                        bool
	mutations                                      []string
}

func defaultRouteFixtureAt(t *testing.T, target, gw, iface string, existing bool) *defaultRouteFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &defaultRouteFixture{t: t, n: NativeNetwork{root: root}, target: target, gw: gw, iface: iface, dev: "eth1", protocol: "boot", fib: `[{"dst":"192.0.2.0/24","type":"unicast","scope":"link","dev":"eth0","protocol":"kernel"}]`, metric: 42, changed: existing}
	f.peer, f.local, f.peerPort = "192.0.2.20", "192.0.2.10", "41000"
	f.policy = `[{"priority":0,"src":"all","table":"local"},{"priority":32766,"src":"all","table":"main"}]`
	f.gatewayPath = `[{"dst":"192.0.2.0/24","dev":"eth1","scope":"link","type":"unicast"}]`
	if target == "::/0" {
		f.peer, f.local = "2001:db8::20", "2001:db8::10"
		f.fib = `[{"dst":"2001:db8::/64","type":"unicast","dev":"eth0","protocol":"kernel"}]`
		f.gatewayPath = `[{"dst":"2001:db8::/64","type":"unicast","dev":"eth1","protocol":"kernel"}]`
	}
	ruleFile(t, f.n, "/proc/sys/kernel/random/boot_id", ruleBoot)
	if err := os.MkdirAll(f.n.path("/sys/class/net/eth0/device"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.n.path("/run"), 0700); err != nil {
		t.Fatal(err)
	}
	f.n.run = func(ctx context.Context, path string, args ...string) (string, error) {
		switch {
		case path == "/sbin/ip" && slices.Equal(args, []string{"-j", "link", "show", "dev", "eth1"}):
			return `[{"ifname":"eth1"}]`, nil
		case path == "/sbin/ip" && len(args) == 7 && args[5] == "fibmatch" && args[6] == gw:
			return f.gatewayPath, nil
		case path == "/sbin/ip" && len(args) == 4 && args[0] == "-j" && args[2] == "rule" && args[3] == "show":
			return f.policy, nil
		case path == "/sbin/ip" && len(args) == 15 && args[5] == "fibmatch":
			if args[6] != f.peer || args[8] != f.local || args[10] != "tcp" || args[12] != "9443" || args[14] != f.peerPort {
				t.Fatalf("wrong FIB selectors %v", args)
			}
			if f.postFib != "" && len(f.mutations) > 0 {
				return f.postFib, nil
			}
			return f.fib, nil
		case path == "/sbin/ip" && len(args) == 9 && args[3] == "route" && args[4] == "show" && args[8] == target:
			if !f.changed {
				return "[]", nil
			}
			b, e := json.Marshal([]any{map[string]any{"dst": "default", "type": "unicast", "scope": "global", "protocol": f.protocol, "dev": f.dev, "gateway": gw, "metric": f.metric, "flags": []string{}}})
			return string(b), e
		case path == routeManager && len(args) == 1:
			prefix := gw
			if iface != "" {
				prefix += "-" + iface
			}
			if args[0] != prefix+"_default_42_add" && args[0] != prefix+"_default_42_del" {
				t.Fatalf("wrong rc.inet1 route %s", args[0])
			}
			f.mutations = append(f.mutations, args[0])
			f.changed = strings.HasSuffix(args[0], "_add")
			return "", nil
		case path == "/sbin/ip" && len(args) == 12 && args[1] == "route":
			if args[3] != "default" || args[5] != gw || args[7] != f.dev || args[9] != f.protocol || args[11] != "42" {
				t.Fatalf("wrong inverse command %v", args)
			}
			f.mutations = append(f.mutations, args[2])
			f.changed = args[2] == "add"
			return "", nil
		default:
			t.Fatalf("unexpected default route call %s %v", path, args)
			return "", nil
		}
	}
	return f
}
func (f *defaultRouteFixture) context(action string, local bool) context.Context {
	ctx := WithGrant(f.t.Context(), "network.routing_rule."+action, []string{"route:" + f.target})
	if local {
		return WithNetworkPeer(ctx, "127.0.0.1:41000")
	}
	remote := net.JoinHostPort(f.peer, f.peerPort)
	ctx = WithNetworkPeer(ctx, remote)
	return WithRouteConnection(ctx, remote, net.JoinHostPort(f.local, "9443"))
}
func recoveryIDFromRef(t *testing.T, ref Reference) string {
	t.Helper()
	if filepath.Base(ref.Ref) != "restore.sh" {
		t.Fatal("missing route recovery command")
	}
	return strings.TrimPrefix(filepath.Base(filepath.Dir(ref.Ref)), "route-")
}

func TestNativeRouteDefaultLocalRecovery(t *testing.T) {
	for _, tc := range []struct {
		target, gw, dev string
		add, loop       bool
	}{
		{"0.0.0.0/0", "192.0.2.1", "eth1", true, false},
		{"0.0.0.0/0", "192.0.2.1", "", false, true},
		{"::/0", "2001:db8::1", "eth1", true, true},
		{"::/0", "2001:db8::1", "", true, false},
		{"0.0.0.0/0", "192.0.2.1", "", true, false},
	} {
		f := defaultRouteFixtureAt(t, tc.target, tc.gw, tc.dev, !tc.add)
		if !tc.add {
			f.protocol = "static"
		}
		op := "delete"
		if tc.add {
			op = "add"
		}
		ctx := f.context(op, tc.loop)
		if _, err := f.n.RouteVersion(ctx, "route:"+tc.target); err != nil {
			t.Fatal(err)
		}
		ref, err := f.n.ChangeRoute(ctx, tc.target, tc.gw, tc.dev, 42, tc.add)
		if err != nil || len(f.mutations) != 1 || f.changed != tc.add {
			t.Fatalf("apply: %v, changes %v", err, f.mutations)
		}
		id := recoveryIDFromRef(t, ref)
		if _, err = f.n.RecoverDefaultRoute(t.Context(), id); err != nil || len(f.mutations) != 2 || f.changed == tc.add {
			t.Fatalf("recovery: %v, changes %v", err, f.mutations)
		}
		if _, err = f.n.RecoverDefaultRoute(t.Context(), id); err != nil || len(f.mutations) != 2 {
			t.Fatal("repeated recovery dispatched")
		}
	}
}
func TestNativeRouteDefaultProtectsPeerAndExistingGateway(t *testing.T) {
	for _, kind := range []string{"client uses default", "tunnel", "mismatched local socket", "unknown peer", "bad protocol", "path changed", "wrong family", "marked traffic"} {
		f := defaultRouteFixtureAt(t, "0.0.0.0/0", "192.0.2.1", "eth1", false)
		add := true
		ctx := f.context("add", false)
		switch kind {
		case "marked traffic":
			f.policy = `[{"priority":300,"src":"all","fwmark":"0x64","table":"100"}]`
		case "client uses default":
			f.fib = `[{"dst":"default","dev":"eth0","type":"unicast"}]`
		case "tunnel":
			f.fib = `[{"dst":"192.0.2.0/24","dev":"wg0","type":"unicast"}]`
		case "mismatched local socket":
			ctx = WithRouteConnection(ctx, "192.0.2.30:41000", "192.0.2.10:9443")
		case "unknown peer":
			ctx = WithGrant(t.Context(), "network.routing_rule.add", []string{"route:0.0.0.0/0"})
		case "bad protocol":
			f.protocol = "dhcp"
			f.changed = true
			ctx = f.context("delete", true)
			add = false
		case "path changed":
			f.postFib = `[{"dst":"default","dev":"eth1","type":"unicast"}]`
		case "wrong family":
			ctx = WithNetworkPeer(ctx, "[2001:db8::99]:41000")
		}
		ref, err := f.n.ChangeRoute(ctx, f.target, f.gw, f.iface, 42, add)
		if err == nil || ref.Ref != "" {
			t.Fatalf("%s: unexpected success", kind)
		}
		if kind == "path changed" {
			if len(f.mutations) != 2 || f.changed {
				t.Fatal("peer path changed without local restoration")
			}
		} else if len(f.mutations) > 0 || !errors.Is(err, ErrNotApplied) {
			t.Fatalf("%s: changed despite precondition failure", kind)
		}
	}
}
func TestNativeRouteDefaultRecoveryAfterDrift(t *testing.T) {
	f := defaultRouteFixtureAt(t, "0.0.0.0/0", "192.0.2.1", "eth1", false)
	ref, err := f.n.ChangeRoute(f.context("add", true), f.target, f.gw, f.iface, 42, true)
	if err != nil {
		t.Fatal(err)
	}
	id := recoveryIDFromRef(t, ref)
	f.dev = "eth2"
	if _, err = f.n.RecoverDefaultRoute(t.Context(), id); err == nil || len(f.mutations) != 1 {
		t.Fatal("changed default with different device")
	}
	f.dev = "eth1"
	ruleFile(t, f.n, "/proc/sys/kernel/random/boot_id", "different-boot")
	if _, err = f.n.RecoverDefaultRoute(t.Context(), id); err == nil || len(f.mutations) != 1 {
		t.Fatal("old boot recovery")
	}
}

func TestNativeRouteDefaultVersionAcrossClientConnections(t *testing.T) {
	f := defaultRouteFixtureAt(t, "0.0.0.0/0", "192.0.2.1", "eth1", false)
	version := func() string {
		v, err := f.n.RouteVersion(f.context("add", false), "route:"+f.target)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	first := version()
	f.peerPort = "41001"
	if v := version(); v != first {
		t.Fatal("equivalent FIB path on a fresh TCP connection invalidated the plan")
	}
	f.fib = `[{"dst":"192.0.2.20","dev":"eth0","type":"unicast","protocol":"static"}]`
	if v := version(); v == first {
		t.Fatal("changed policy-selected client route left the plan valid")
	}
}

func TestNativeRouteDefaultPhysicalPeerPath(t *testing.T) {
	f := defaultRouteFixtureAt(t, "0.0.0.0/0", "192.0.2.1", "eth1", false)
	mkdir := func(path string) {
		t.Helper()
		if err := os.MkdirAll(f.n.path(path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	mkdir("/sys/class/net/vxlan0/lower_eth0")
	mkdir("/sys/class/net/eth0.20/lower_eth0")
	ruleFile(t, f.n, "/proc/net/vlan/eth0.20", "eth0.20  VID: 20\nDevice: eth0\n")
	mkdir("/sys/class/net/br0/brif/eth0.20")
	for dev, ok := range map[string]bool{"eth0": true, "eth0.20": true, "br0": true, "vxlan0": false} {
		if f.n.physicalRouteDevice(dev, map[string]bool{}) != ok {
			t.Fatalf("incorrect path eligibility for %s", dev)
		}
	}
	mkdir("/sys/class/net/br0/brif/vxlan0")
	if f.n.physicalRouteDevice("br0", map[string]bool{}) {
		t.Fatal("accepted bridge with a virtual tunnel member")
	}
}

func TestNativeRouteDefaultGatewaySelection(t *testing.T) {
	for _, tc := range []struct{ dst, gateway, iface string }{
		{"0.0.0.0/0", "", "eth0"},
		{"0.0.0.0/0", "127.0.0.1", ""},
		{"0.0.0.0/0", "255.255.255.255", ""},
		{"::/0", "fe80::1", ""},
		{"::/0", "fe80::1", "eth-1"},
		{"::/0", "ff02::1", ""},
	} {
		ctx := WithNetworkPeer(WithGrant(t.Context(), "network.routing_rule.add", []string{"route:" + tc.dst}), "127.0.0.1:41000")
		n := NativeNetwork{run: func(context.Context, string, ...string) (string, error) {
			t.Fatal("malformed default route reached a native tool")
			return "", nil
		}}
		if _, err := n.ChangeRoute(ctx, tc.dst, tc.gateway, tc.iface, 42, true); !errors.Is(err, ErrNotApplied) {
			t.Fatalf("invalid default %+v: %v", tc, err)
		}
	}
	f := defaultRouteFixtureAt(t, "0.0.0.0/0", "192.0.2.1", "", false)
	f.gatewayPath = `[{"dst":"default","dev":"eth1","type":"unicast","gateway":"192.0.2.2"}]`
	if _, err := f.n.ChangeRoute(f.context("add", true), f.target, f.gw, "", 42, true); !errors.Is(err, ErrNotApplied) || len(f.mutations) != 0 {
		t.Fatal("dispatched without a unique, directly connected gateway device")
	}
}

func TestNativeRouteDefaultRecoveryRejectsStaleGeneration(t *testing.T) {
	f := defaultRouteFixtureAt(t, "0.0.0.0/0", "192.0.2.1", "", false)
	add := func() string {
		t.Helper()
		ref, err := f.n.ChangeRoute(f.context("add", true), f.target, f.gw, "", 42, true)
		if err != nil {
			t.Fatal(err)
		}
		return recoveryIDFromRef(t, ref)
	}
	first := add()
	if _, err := f.n.RecoverDefaultRoute(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	second := add()
	if _, err := f.n.RecoverDefaultRoute(t.Context(), first); err == nil || len(f.mutations) != 3 {
		t.Fatal("old transaction recovered a newer identical route")
	}
	if _, err := f.n.RecoverDefaultRoute(t.Context(), second); err != nil || len(f.mutations) != 4 {
		t.Fatal("latest recovery failed")
	}
}

func TestNativeRouteDefaultFailureRestoresAndVerifies(t *testing.T) {
	for _, inverseFails := range []bool{false, true} {
		f := defaultRouteFixtureAt(t, "0.0.0.0/0", "192.0.2.1", "eth1", false)
		run := f.n.run
		f.n.run = func(ctx context.Context, path string, args ...string) (string, error) {
			if inverseFails && len(args) == 12 && args[2] == "del" {
				return "", errors.New("kernel rejected inverse")
			}
			out, err := run(ctx, path, args...)
			if path == routeManager {
				return "", errors.New("native manager failed after kernel accepted the add")
			}
			return out, err
		}
		ref, err := f.n.ChangeRoute(f.context("add", true), f.target, f.gw, f.iface, 42, true)
		if err == nil || errors.Is(err, ErrNotApplied) || ref.Ref != "" || f.changed != inverseFails {
			t.Fatalf("inverse fails=%v: err=%v, route present=%v", inverseFails, err, f.changed)
		}
		if inverseFails {
			if !strings.Contains(err.Error(), "/restore.sh") {
				t.Fatal("missing local recovery path")
			}
			f.n.run = run
			id, readErr := os.ReadFile(f.n.path("/run/unraid-cli-default-route4.last"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			if _, err = f.n.RecoverDefaultRoute(t.Context(), string(id)); err != nil || f.changed {
				t.Fatalf("console recovery after failure: %v", err)
			}
		}
	}
}

func TestNativeRouteDefaultRecoveryChecksSiblings(t *testing.T) {
	f := defaultRouteFixtureAt(t, "0.0.0.0/0", "192.0.2.1", "eth1", false)
	run := f.n.run
	metric := 100
	f.n.run = func(ctx context.Context, path string, args ...string) (string, error) {
		out, err := run(ctx, path, args...)
		if err == nil && len(args) == 9 && args[4] == "show" {
			var rows []map[string]any
			if err := json.Unmarshal([]byte(out), &rows); err != nil {
				return "", err
			}
			rows = append(rows, map[string]any{"dst": "default", "type": "unicast", "gateway": "192.0.2.254", "dev": "eth1", "protocol": "dhcp", "metric": metric})
			b, err := json.Marshal(rows)
			return string(b), err
		}
		return out, err
	}
	ref, err := f.n.ChangeRoute(f.context("add", true), f.target, f.gw, f.iface, 42, true)
	if err != nil {
		t.Fatal(err)
	}
	id := recoveryIDFromRef(t, ref)
	metric++
	if _, err = f.n.RecoverDefaultRoute(t.Context(), id); err == nil || !f.changed || len(f.mutations) != 1 {
		t.Fatal("recovery ignored unrelated default route drift")
	}
}
