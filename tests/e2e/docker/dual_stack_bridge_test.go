//go:build linux && amd64 && integration

package docker_test

import (
	"crypto/rand"
	"encoding/json"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/plans"
)

type nativeBridgeIPAM struct {
	v4, v6   netip.Prefix
	gw4, gw6 netip.Addr
}

// Read both the Engine's IPAM records and the actual kernel bridge addresses.
// For default gateways, Engine versions may omit the Gateway field in IPAM.Config.
func inspectBridgeIPAM(t *testing.T, s managementSession, name, id string, ipv6 bool) nativeBridgeIPAM {
	t.Helper()
	var n bridgeObservation
	mustLive(t, json.Unmarshal([]byte(s.docker(t, "network", "inspect", "--format", "{{json .}}", name)), &n))
	if !containerID.MatchString(id) || n.ID != id || n.Name != name || n.Driver != "bridge" || n.Scope != "local" ||
		n.Internal || n.EnableIPv6 != ipv6 || n.EnableIPv4 != nil && !*n.EnableIPv4 || n.IPAM.Driver != "default" {
		t.Fatalf("unexpected Engine bridge: %+v", n)
	}
	link, err := net.InterfaceByName("br-" + id[:12])
	mustLive(t, err)
	addrs, err := link.Addrs()
	mustLive(t, err)
	var state nativeBridgeIPAM
	for _, item := range n.IPAM.Config {
		p, err := netip.ParsePrefix(item.Subnet)
		mustLive(t, err)
		var gateways []netip.Addr
		for _, a := range addrs {
			addr, err := netip.ParsePrefix(a.String())
			mustLive(t, err)
			if addr.Masked() == p {
				gateways = append(gateways, addr.Addr())
			}
		}
		if len(gateways) != 1 || item.Gateway != "" && item.Gateway != gateways[0].String() {
			t.Fatalf("%s IPAM %v disagrees with bridge addresses %v", name, item, addrs)
		}
		if p.Addr().Is4() && !state.v4.IsValid() {
			state.v4, state.gw4 = p, gateways[0]
		} else if p.Addr().Is6() && !state.v6.IsValid() {
			state.v6, state.gw6 = p, gateways[0]
		} else {
			t.Fatalf("unexpected extra IPAM prefix on %s: %v", name, item)
		}
	}
	if !state.v4.IsValid() || state.v6.IsValid() != ipv6 {
		t.Fatalf("unexpected IPAM families on %s: %+v", name, state)
	}
	return state
}

func testDualStackBridge(t *testing.T, s managementSession, trusted []string) {
	name := "unraid-cli-v6-" + disk.ID()
	key := "network:" + name
	prefixes := acceptanceBridgeSubnets(t)
	var ula [16]byte
	ula[0] = 0xfd
	_, err := rand.Read(ula[1:8])
	mustLive(t, err)
	v6 := netip.PrefixFrom(netip.AddrFrom16(ula), 64)
	input := func(p netip.Prefix) map[string]any {
		return map[string]any{"target": name, "subnet": p.String(), "gateway": p.Addr().Next().String()}
	}
	find := func(filter string) string {
		return s.docker(t, "network", "ls", "--no-trunc", "--filter", filter, "--format", "{{.ID}}")
	}
	if find("name="+name) != "" {
		t.Fatal("generated bridge name is already in use")
	}
	_, token := s.issueWithToken(t, []string{"docker.network.create", "docker.network.update", "docker.network.delete"}, []string{key})
	cli := func(expected int, command, verb string, in map[string]any, extra ...string) ([]byte, string) {
		t.Helper()
		data, err := json.Marshal(in)
		mustLive(t, err)
		args := []string{"--server", s.agentURL, "--token-file", token, "--json", command, "docker.network." + verb, "--input", string(data)}
		if command == "call" {
			args = append(args, "--apply")
		}
		return liveCommand(t, trusted, expected, liveCLI, append(args, extra...)...)
	}
	change := func(verb string, in map[string]any, success bool) string {
		t.Helper()
		raw, _ := cli(0, "call", verb, in)
		var rec struct {
			Action, Status string
			Targets        []string
			Results        []struct {
				Target, Status string
				Evidence       struct{ Ref string }
			}
		}
		mustLive(t, json.Unmarshal(raw, &rec))
		if rec.Action != "docker.network."+verb || !slices.Equal(rec.Targets, []string{key}) || len(rec.Results) != 1 ||
			rec.Results[0].Target != key || rec.Results[0].Status != rec.Status {
			t.Fatalf("invalid scoped bridge receipt: %s", raw)
		}
		if success {
			if rec.Status != "succeeded" || rec.Results[0].Evidence.Ref == "" {
				t.Fatalf("bridge change failed: %s", raw)
			}
		} else if rec.Status != "failed" && rec.Status != "unknown" {
			t.Fatalf("Engine IPAM conflict was reported as %s", rec.Status)
		}
		return rec.Results[0].Evidence.Ref
	}
	create := input(prefixes[0])
	create["ipv6_subnet"] = v6.String()
	id := change("create", create, true)
	state := inspectBridgeIPAM(t, s, name, id, true)
	if state.v4 != prefixes[0] || state.gw4 != prefixes[0].Addr().Next() || state.v6 != v6 || state.gw6 != v6.Addr().Next() {
		t.Fatalf("requested subnets and default IPv6 gateway differ: %+v", state)
	}
	if change("update", create, true) != id || change("update", input(prefixes[0]), true) != id {
		t.Fatal("an equivalent dual-stack or legacy IPv4 request replaced the network")
	}

	// Prepare a valid deletion while the bridge is empty. Running a new
	// fixture on the bridge must invalidate that exact plan and preserve the endpoint.
	del := map[string]any{"target": name}
	raw, _ := cli(0, "plan", "delete", del)
	var plan plans.Plan
	mustLive(t, json.Unmarshal(raw, &plan))
	if plan.ID == "" || plan.Action != "docker.network.delete" || !slices.Equal(plan.Targets, []string{key}) || plan.Versions[key] == "" {
		t.Fatal("delete preflight did not bind the bridge generation")
	}
	container := s.docker(t, "run", "--detach", "--network", id, "--pull=never", "--label", acceptanceLabel+"="+name, "cli-test-image:local", "/fixture")
	if !containerID.MatchString(container) || container == s.target || container == s.sibling {
		t.Fatal("unexpected endpoint fixture identity")
	}
	var attached map[string]struct{ EndpointID, IPv4Address, IPv6Address string }
	readEndpoints := func() string { return s.docker(t, "network", "inspect", "--format", "{{json .Containers}}", id) }
	before := readEndpoints()
	mustLive(t, json.Unmarshal([]byte(before), &attached))
	endpoint := attached[container]
	v4addr, e4 := netip.ParsePrefix(endpoint.IPv4Address)
	v6addr, e6 := netip.ParsePrefix(endpoint.IPv6Address)
	if len(attached) != 1 || !containerID.MatchString(endpoint.EndpointID) || e4 != nil || !state.v4.Contains(v4addr.Addr()) ||
		e6 != nil || !state.v6.Contains(v6addr.Addr()) {
		t.Fatalf("expected a real dual-stack endpoint on this bridge: %s", before)
	}
	_, msg := cli(3, "call", "delete", del, "--plan", plan.ID)
	if !strings.Contains(msg, "HTTP 409") || readEndpoints() != before {
		t.Fatalf("stale delete did not preserve the active endpoint: %s", msg)
	}
	for _, verb := range []string{"update", "delete"} {
		args := del
		if verb == "update" {
			args = input(prefixes[1])
		}
		_, msg = cli(3, "plan", verb, args)
		if (!strings.Contains(msg, "HTTP 409") && !strings.Contains(msg, "HTTP 502")) || readEndpoints() != before {
			t.Fatalf("active-network %s did not refuse preflight and preserve its endpoint: %s", verb, msg)
		}
	}
	s.docker(t, "rm", "--force", container)

	// Configure a non-default v6 gateway, then make an incompatible IPv4
	// replacement collide with an independently allocated Engine network.
	configured := maps.Clone(create)
	configured["ipv6_gateway"] = v6.Addr().Next().Next().String()
	original := id
	id = change("update", configured, true)
	old := inspectBridgeIPAM(t, s, name, id, true)
	if id == original || find("id="+original) != "" || old.v6 != v6 || old.gw6.String() != configured["ipv6_gateway"] ||
		old.v4 != state.v4 || old.gw4 != state.gw4 {
		t.Fatalf("explicit IPv6 gateway update did not replace this bridge: %+v", old)
	}
	other := s.docker(t, "network", "create", "--driver", "bridge", "--subnet", prefixes[1].String(), "unraid-cli-conflict-"+disk.ID())
	if !containerID.MatchString(other) || other == id {
		t.Fatal("expected a separate conflict fixture")
	}
	previous := id
	change("update", input(prefixes[1]), false)
	id = find("name=" + name)
	if id == previous || find("id="+previous) != "" || inspectBridgeIPAM(t, s, name, id, true) != old || find("id="+other) != other {
		t.Fatal("failed replacement did not restore the previous dual-stack configuration and preserve the other bridge")
	}
	s.docker(t, "network", "rm", other)

	// A legacy update changes IPv4 without dropping IPv6. An explicit false
	// disables IPv6; true delegates a fresh IPv6 prefix and gateway to Docker.
	legacy := input(prefixes[1])
	id = change("update", legacy, true)
	want := old
	want.v4, want.gw4 = prefixes[1], prefixes[1].Addr().Next()
	if got := inspectBridgeIPAM(t, s, name, id, true); got != want {
		t.Fatalf("legacy update lost dual-stack IPAM: %+v", got)
	}
	toggle := maps.Clone(legacy)
	toggle["ipv6_enabled"] = false
	id = change("update", toggle, true)
	if got := inspectBridgeIPAM(t, s, name, id, false); got.v4 != want.v4 || got.gw4 != want.gw4 {
		t.Fatalf("IPv6 disable altered IPv4: %+v", got)
	}
	toggle["ipv6_enabled"] = true
	id = change("update", toggle, true)
	auto := inspectBridgeIPAM(t, s, name, id, true)
	if auto.v4 != want.v4 || auto.gw4 != want.gw4 || !auto.v6.Contains(auto.gw6) || change("update", toggle, true) != id {
		t.Fatalf("automatic IPv6 IPAM was not stable: %+v", auto)
	}
	// Editing either family cannot remove an internal bridge's isolation.
	restricted := maps.Clone(legacy)
	restricted["internal"] = true
	id = change("update", restricted, true)
	if s.docker(t, "network", "inspect", "--format", "{{.Internal}} {{.EnableIPv6}}", id) != "true true" || change("update", legacy, true) != id {
		t.Fatal("omitting internal changed a restricted dual-stack bridge")
	}
	toggle["ipv6_enabled"] = false
	id = change("update", toggle, true)
	if s.docker(t, "network", "inspect", "--format", "{{.Internal}} {{.EnableIPv6}}", id) != "true false" {
		t.Fatal("changing IPv6 removed the bridge's isolation")
	}
	toggle["internal"] = false
	id = change("update", toggle, true)
	if got := inspectBridgeIPAM(t, s, name, id, false); got.v4 != want.v4 || got.gw4 != want.gw4 {
		t.Fatal("explicitly clearing internal changed IPv4 addressing")
	}
	if ref := change("delete", del, true); ref != "absent:"+id || find("id="+id) != "" || find("name="+name) != "" {
		t.Fatalf("dual-stack deletion left an Engine network: %s", ref)
	}
	t.Logf("verified dual-stack bridge CRUD, active endpoint and stale-plan protection, IPAM rollback and automatic IPv6 %s via %s", auto.v6, auto.gw6)
}
