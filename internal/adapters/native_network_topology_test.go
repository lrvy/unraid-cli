package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const topologyFixtureConfig = "# generated\r\nIFNAME[0]=\"eth0\"\r\nIFNAME[1]=\"eth1\"\r\nIFNAME[2]=\"eth2\"\r\nIFNAME[3]=\"eth3\"\r\nDESCRIPTION[3,1]=\"unchanged VLAN\"\r\nVLANID[3,1]=\"121\"\r\nSYSNICS=\"4\"\r\nDNS_SERVER1=\"192.0.2.53\"\r\n"

type networkTopologyFixture struct {
	t          *testing.T
	n          NativeNetwork
	action     string
	links      map[string]map[string]any
	calls      []string
	dontApply  bool
	defaultDev string
}

func (f *networkTopologyFixture) rebuildLinks() {
	for _, dev := range f.links {
		delete(dev, "master")
	}
	delete(f.links, "bond1")
	delete(f.links, "br1")
	data, err := regular(f.n.path(ethernetConfig))
	if err != nil {
		f.t.Fatal(err)
	}
	m, err := ethernetFields(data)
	if err != nil {
		f.t.Fatal(err)
	}
	group := m["IFNAME[1]"]
	if group == "eth1" || f.dontApply {
		return
	}
	kind := "bridge"
	key := "BRNICS[1]"
	if group == "bond1" {
		kind = "bond"
		key = "BONDNICS[1]"
	}
	f.links[group] = map[string]any{"ifname": group, "ifindex": 111, "mtu": 1500, "linkinfo": map[string]any{"info_kind": kind}}
	for _, member := range strings.Fields(m[key]) {
		f.links[member]["master"] = group
	}
	dir := "/sys/class/net/" + group
	if kind == "bond" {
		ruleFile(f.t, f.n, dir+"/bonding/mode", "active-backup "+m["BONDING_MODE[1]"])
		ruleFile(f.t, f.n, dir+"/bonding/miimon", m["BONDING_MIIMON[1]"])
		ruleFile(f.t, f.n, dir+"/bonding/slaves", m[key])
		ruleFile(f.t, f.n, dir+"/bonding/primary", strings.Fields(m[key])[0])
	} else {
		ruleFile(f.t, f.n, dir+"/bridge/stp_state", "0")
		ruleFile(f.t, f.n, dir+"/bridge/forward_delay", "0")
	}
}
func (f *networkTopologyFixture) generateINI() {
	data, err := regular(f.n.path(ethernetConfig))
	if err != nil {
		f.t.Fatal(err)
	}
	m, err := ethernetFields(data)
	if err != nil {
		f.t.Fatal(err)
	}
	var cfg strings.Builder
	cfg.WriteString("[eth1]\nTYPE=\"access\"\n")
	for _, fields := range [][]string{{"BONDING", "BONDNICS", "BONDNAME", "BONDING_MODE", "BONDING_MIIMON"}, {"BRIDGING", "BRNICS", "BRNAME", "BRSTP", "BRFD"}} {
		flag := "no"
		if m[fields[1]+"[1]"] != "" {
			flag = "yes"
		}
		fmt.Fprintf(&cfg, "%s=\"%s\"\n", fields[0], flag)
		for _, key := range fields[1:] {
			fmt.Fprintf(&cfg, "%s=\"%s\"\n", key, strings.ReplaceAll(m[key+"[1]"], " ", ","))
		}
	}
	ruleFile(f.t, f.n, "/var/local/emhttp/network.ini", cfg.String())
}
func newNetworkTopologyFixture(t *testing.T, action string) *networkTopologyFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &networkTopologyFixture{t: t, n: NativeNetwork{root: root}, action: action, links: make(map[string]map[string]any)}
	ruleFile(t, f.n, ethernetConfig, topologyFixtureConfig)
	ruleFile(t, f.n, "/proc/sys/kernel/random/boot_id", ruleBoot)
	if err := os.Mkdir(f.n.path("/run"), 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		name := "eth" + strconv.Itoa(i)
		base := "/sys/class/net/" + name
		mac := fmt.Sprintf("02:00:00:00:00:%02x", 10+i)
		ruleFile(t, f.n, base+"/address", mac)
		ruleFile(t, f.n, base+"/addr_assign_type", "0")
		if err := os.Mkdir(f.n.path(base+"/device"), 0700); err != nil {
			t.Fatal(err)
		}
		f.links[name] = map[string]any{"ifname": name, "ifindex": i + 1, "mtu": 1500, "address": mac}
	}
	f.generateINI()
	f.n.run = func(ctx context.Context, path string, args ...string) (string, error) {
		switch {
		case path == "/sbin/ip" && slices.Equal(args, []string{"-j", "-d", "address", "show"}):
			var rows []map[string]any
			for _, dev := range f.links {
				rows = append(rows, dev)
			}
			b, err := json.Marshal(rows)
			return string(b), err
		case path == "/sbin/ip" && len(args) == 8 && args[0] == "-j" && (args[1] == "-4" || args[1] == "-6") && slices.Equal(args[2:], []string{"route", "show", "table", "all", "exact", "default"}):
			if f.defaultDev != "" {
				return `[{"dev":"` + f.defaultDev + `","dst":"default"}]`, nil
			}
			return "[]", nil
		case path == inet1Tool && len(args) == 1:
			f.calls = append(f.calls, args[0])
			if strings.HasSuffix(args[0], "_start") {
				f.rebuildLinks()
			}
			return "", nil
		case path == networkINITool && len(args) == 1:
			f.calls = append(f.calls, "ini:"+args[0])
			f.generateINI()
			return "", nil
		default:
			t.Fatalf("unexpected topology call %s %v", path, args)
			return "", nil
		}
	}
	return f
}
func (f *networkTopologyFixture) ctx(keys []string) context.Context {
	return WithGrant(WithNetworkPeer(f.t.Context(), "127.0.0.1:45123"), f.action, keys)
}

func TestNativeNetworkTopologyLifecycle(t *testing.T) {
	for _, action := range []string{bondAction, bridgeAction} {
		t.Run(action, func(t *testing.T) {
			f := newNetworkTopologyFixture(t, action)
			group, mode := "br1", 0
			if action == bondAction {
				group, mode = "bond1", 1
			}
			keys := []string{"interface:eth1", "interface:" + group, "interface:eth2"}
			ctx := f.ctx(keys)
			members := []string{"eth1", "eth2"}
			pre, err := f.n.TopologyVersion(ctx, action, "eth1", nil, members)
			if err != nil {
				t.Fatal(err)
			}
			ref, err := f.n.UpdateTopology(ctx, action, "eth1", nil, members, mode)
			if err != nil || !strings.HasSuffix(ref.Ref, "/restore.sh") {
				t.Fatalf("enable: %v %+v", err, ref)
			}
			if !slices.Equal(f.calls, []string{"eth1_stop", "eth2_stop", group + "_start", "ini:" + group}) {
				t.Fatal(f.calls)
			}
			b, err := regular(f.n.path(ethernetConfig))
			if err != nil {
				t.Fatal(err)
			}
			m, err := ethernetFields(b)
			if err != nil {
				t.Fatal(err)
			}
			if m["SYSNICS"] != "3" || m["IFNAME[2]"] != "eth3" || m["DESCRIPTION[2,1]"] != "unchanged VLAN" || m["DNS_SERVER1"] != "192.0.2.53" || !strings.Contains(string(b), "\r\n") {
				t.Fatalf("unrelated configuration lost")
			}
			now, err := f.n.TopologyVersion(ctx, action, "eth1", members, nil)
			if err != nil || pre == now {
				t.Fatalf("unchanged version or err=%v", err)
			}
			f.calls = nil
			_, err = f.n.UpdateTopology(f.ctx(keys[:2]), action, "eth1", members, nil, mode)
			if err == nil || len(f.calls) > 0 {
				t.Fatal("released member was not authorized")
			}
			_, err = f.n.UpdateTopology(ctx, action, "eth1", members, nil, mode)
			if err != nil || !slices.Equal(f.calls, []string{group + "_stop", "eth1_start", "ini:eth1"}) {
				t.Fatalf("disable %v: %v", err, f.calls)
			}
		})
	}
}
func TestNativeNetworkTopologyRejectsConflictAndRollsBack(t *testing.T) {
	for _, name := range []string{"linked", "addressed", "dependent", "default route", "saved address", "docker", "bad readback"} {
		t.Run(name, func(t *testing.T) {
			f := newNetworkTopologyFixture(t, bondAction)
			ctx := f.ctx([]string{"interface:eth1", "interface:bond1", "interface:eth2"})
			switch name {
			case "linked":
				f.links["eth2"]["master"] = "br7"
			case "addressed":
				f.links["eth2"]["addr_info"] = []map[string]any{{"scope": "global", "local": "198.51.100.7"}}
			case "dependent":
				f.links["vlan100"] = map[string]any{"ifname": "vlan100", "ifindex": 14, "mtu": 1500, "link_index": 3}
			case "saved address":
				ruleFile(t, f.n, ethernetConfig, topologyFixtureConfig+"IPADDR[2]=\"192.0.2.17\"\r\n")
			case "default route":
				f.defaultDev = "eth2"
			case "docker":
				ruleFile(t, f.n, "/proc/123/comm", "dockerd")
			case "bad readback":
				f.dontApply = true
			}
			original, e := regular(f.n.path(ethernetConfig))
			if e != nil {
				t.Fatal(e)
			}
			_, err := f.n.UpdateTopology(ctx, bondAction, "eth1", nil, []string{"eth1", "eth2"}, 1)
			if !errors.Is(err, ErrNotApplied) {
				t.Fatal(err)
			}
			if name != "bad readback" && len(f.calls) != 0 {
				t.Fatal(f.calls)
			}
			if name == "bad readback" && !slices.Contains(f.calls, "bond1_stop") {
				t.Fatal("rollback missing")
			}
			b, e := regular(f.n.path(ethernetConfig))
			if e != nil || string(b) != string(original) {
				t.Fatal("original config not restored")
			}
		})
	}
}

func TestNativeNetworkTopologyRecognizesOnlyIdleReleaseMacvtaps(t *testing.T) {
	for _, issue := range []string{"", "wrong mode", "changed MAC", "addressed", "upper device", "wrong parent"} {
		t.Run("tap "+issue, func(t *testing.T) {
			f := newNetworkTopologyFixture(t, bondAction)
			ruleFile(t, f.n, "/proc/sys/kernel/hostname", "tower")
			data := map[string]any{"mode": "bridge"}
			tap := map[string]any{
				"ifname": "vhost1", "ifindex": 19, "mtu": 1500,
				"address": "02:ff:cd:0d:2e:82", "link": "eth1",
				"linkinfo": map[string]any{"info_kind": "macvtap", "info_data": data},
			}
			f.links["vhost1"] = tap
			switch issue {
			case "wrong mode":
				data["mode"] = "private"
			case "changed MAC":
				tap["address"] = "02:00:00:00:00:01"
			case "addressed":
				tap["addr_info"] = []map[string]any{{"scope": "global", "local": "192.0.2.77"}}
			case "upper device":
				f.links["upper"] = map[string]any{"ifname": "upper", "ifindex": 20, "mtu": 1500, "link": "vhost1"}
			case "wrong parent":
				tap["link"] = "eth3"
			}
			ctx := f.ctx([]string{"interface:eth1", "interface:bond1", "interface:eth2"})
			_, err := f.n.TopologyVersion(ctx, bondAction, "eth1", nil, []string{"eth1", "eth2"})
			if (err == nil) != (issue == "") {
				t.Fatalf("topology preflight for %q: %v", issue, err)
			}
		})
	}
}
