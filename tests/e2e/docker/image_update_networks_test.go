//go:build linux && amd64 && integration

package docker_test

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

type attachedBridge struct {
	name, id, alias string
	prefix          netip.Prefix
	priority        int
	ip, mac         string // Explicit addresses requested from this bridge.
	prefix6         netip.Prefix
	ip6             string
	peerID          string
	peer            liveBridgeMember
}

type liveEndpoint struct {
	NetworkID, EndpointID, IPAddress, MacAddress string
	Aliases, DNSNames                            []string
	GwPriority                                   int
	IPAMConfig                                   *struct{ IPv4Address, IPv6Address string }
	Gateway, IPv6Gateway, GlobalIPv6Address      string
	IPPrefixLen, GlobalIPv6PrefixLen             int
}

type liveBridgeMember struct{ Name, EndpointID, IPv4Address, IPv6Address, MacAddress string }

type liveBridgeNetwork struct {
	ID, Name, Driver, Scope string
	EnableIPv6              bool
	IPAM                    struct {
		Config []struct{ Subnet, Gateway string }
	}
	Containers map[string]liveBridgeMember
}

func readLiveBridge(t *testing.T, s managementSession, id string) liveBridgeNetwork {
	t.Helper()
	var n liveBridgeNetwork
	mustLive(t, json.Unmarshal([]byte(s.docker(t, "network", "inspect", "--format", "{{json .}}", id)), &n))
	return n
}

// Linux exposes IPv6 addresses and route destinations in network byte order.
func procIPv6Address(ip netip.Addr) string {
	bytes := ip.As16()
	return hex.EncodeToString(bytes[:])
}

func checkProcessIPv6(t *testing.T, pid int, iface string, ip netip.Addr, prefix netip.Prefix, gateway netip.Addr, preferred bool) {
	t.Helper()
	readRows := func(file string) []string {
		t.Helper()
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/%s", pid, file))
		mustLive(t, err)
		return strings.Split(string(raw), "\n")
	}
	hasIP := false
	length := fmt.Sprintf("%02x", prefix.Bits())
	for _, row := range readRows("if_inet6") {
		f := strings.Fields(row)
		if len(f) == 6 && f[5] == iface && f[0] == procIPv6Address(ip) && f[2] == length {
			hasIP = true
		}
	}
	var connected, viaGateway bool
	zero := procIPv6Address(netip.IPv6Unspecified())
	for _, row := range readRows("ipv6_route") {
		f := strings.Fields(row)
		if len(f) != 10 || f[9] != iface {
			continue
		}
		if f[0] == procIPv6Address(prefix.Addr()) && f[1] == length && f[4] == zero {
			connected = true
		}
		if f[0] == zero && f[1] == "00" && f[4] == procIPv6Address(gateway) {
			viaGateway = true
		}
	}
	if !hasIP || !connected || viaGateway != preferred {
		t.Fatalf("PID %d %s: IPv6 %s/%d assigned=%t connected=%t default-via-%s=%t (want %t)",
			pid, iface, ip, prefix.Bits(), hasIP, connected, gateway, viaGateway, preferred)
	}
}

// Compare container inspect, network inspect and the actual process routing
// table. IP addresses and MACs allocated by the Engine can change on restart.
func checkLiveBridges(t *testing.T, s managementSession, id, name string, nets []attachedBridge, oldID string) {
	t.Helper()
	var container struct {
		ID, Name string
		State    struct {
			Pid     int
			Running bool
		}
		NetworkSettings struct{ Networks map[string]liveEndpoint }
	}
	mustLive(t, json.Unmarshal([]byte(s.docker(t, "inspect", "--type", "container", "--format", "{{json .}}", id)), &container))
	if !containerID.MatchString(id) || container.ID != id || container.Name != "/"+name ||
		!container.State.Running || container.State.Pid < 2 || len(container.NetworkSettings.Networks) != len(nets) {
		t.Fatal("expected the selected running container with exactly its two bridge attachments")
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/route", container.State.Pid))
	mustLive(t, err)
	routes := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) >= 8 && f[0] != "Iface" {
			routes[f[1]] = f[0]
		}
	}
	var defaultIface string
	for _, n := range nets {
		ep := container.NetworkSettings.Networks[n.name]
		ip, err := netip.ParseAddr(ep.IPAddress)
		if err != nil || !n.prefix.Contains(ip) || ep.NetworkID != n.id || !containerID.MatchString(ep.EndpointID) ||
			ep.MacAddress == "" || ep.GwPriority != n.priority {
			t.Fatalf("wrong live endpoint for %s on %s: %+v", id, n.name, ep)
		}
		if n.alias != "" && (!slices.Contains(ep.Aliases, n.alias) || !slices.Contains(ep.DNSNames, n.alias) ||
			!slices.Contains(ep.DNSNames, name) || !slices.Contains(ep.DNSNames, id[:12])) {
			t.Fatalf("wrong Engine DNS names for %s on %s: %+v", id, n.name, ep)
		}
		if n.ip != "" && (ep.IPAMConfig == nil || ep.IPAMConfig.IPv4Address != n.ip || ep.IPAddress != n.ip) ||
			n.mac != "" && ep.MacAddress != n.mac {
			t.Fatalf("%s lost its explicitly configured network address on %s: %+v", id, n.name, ep)
		}
		if oldID != "" && slices.Contains(ep.DNSNames, oldID[:12]) {
			t.Fatalf("%s retained a Docker-generated DNS name from the previous container", n.name)
		}
		network := readLiveBridge(t, s, n.id)
		memberCount := 1
		if n.peerID != "" {
			memberCount++
			if network.Containers[n.peerID] != n.peer {
				t.Fatalf("updating %s changed peer %s on %s", id, n.peerID, n.id)
			}
		}
		member := network.Containers[id]
		if network.ID != n.id || network.Name != n.name || network.Driver != "bridge" || network.Scope != "local" ||
			len(network.Containers) != memberCount || member.Name != name || member.EndpointID != ep.EndpointID ||
			member.IPv4Address != netip.PrefixFrom(ip, n.prefix.Bits()).String() || member.MacAddress != ep.MacAddress {
			t.Fatalf("bridge %s membership does not match the selected container endpoint", n.id)
		}
		address := n.prefix.Addr().As4()
		destination := fmt.Sprintf("%08X", binary.LittleEndian.Uint32(address[:]))
		iface := routes[destination]
		if iface == "" || iface == "lo" {
			t.Fatalf("missing connected route for %s in PID %d", n.prefix, container.State.Pid)
		}
		if n.prefix6.IsValid() {
			ip6, err := netip.ParseAddr(ep.GlobalIPv6Address)
			gw4, gw6 := n.prefix.Addr().Next(), n.prefix6.Addr().Next()
			if err != nil || !n.prefix6.Contains(ip6) || ip6 == gw6 || ip6 == n.prefix6.Addr() ||
				!network.EnableIPv6 || ep.Gateway != gw4.String() || ep.IPv6Gateway != gw6.String() ||
				ep.IPPrefixLen != n.prefix.Bits() || ep.GlobalIPv6PrefixLen != n.prefix6.Bits() ||
				member.IPv6Address != netip.PrefixFrom(ip6, n.prefix6.Bits()).String() {
				t.Fatalf("wrong dual-stack addresses or gateways on %s: endpoint=%+v member=%+v", n.id, ep, member)
			}
			installed := map[string]string{}
			for _, cfg := range network.IPAM.Config {
				installed[cfg.Subnet] = cfg.Gateway
			}
			if len(network.IPAM.Config) != 2 || installed[n.prefix.String()] != gw4.String() || installed[n.prefix6.String()] != gw6.String() {
				t.Fatalf("unexpected native IPAM on %s: %+v", n.id, network.IPAM.Config)
			}
			var requested4, requested6 string
			if ep.IPAMConfig != nil {
				requested4, requested6 = ep.IPAMConfig.IPv4Address, ep.IPAMConfig.IPv6Address
			}
			if requested4 != n.ip || requested6 != n.ip6 || n.ip6 != "" && ip6.String() != n.ip6 {
				t.Fatalf("changed requested IPAM on %s: got IPv4=%q IPv6=%q live IPv6=%s; want requests %q %q",
					n.id, requested4, requested6, ip6, n.ip, n.ip6)
			}
			checkProcessIPv6(t, container.State.Pid, iface, ip6, n.prefix6, gw6, n.priority == 2)
			t.Logf("dual-stack network=%s IPv4=%s IPv6=%s requested-IPv6=%q gateway=%s dev=%s", n.id, ip, ip6, requested6, gw6, iface)
		}
		if n.priority == 2 {
			defaultIface = iface
		}
		t.Logf("container=%s network=%s endpoint=%s alias=%s priority=%d connected=%s dev=%s",
			id, n.id, ep.EndpointID, n.alias, n.priority, n.prefix, iface)
	}
	if defaultIface == "" || routes["00000000"] != defaultIface {
		t.Fatal("the container default route did not select the bridge with the higher gateway priority")
	}
}

func testImageUpdateNetworks(t *testing.T, s managementSession, trusted []string) {
	cmdline, err := os.ReadFile("/proc/cmdline")
	mustLive(t, err)
	if slices.Contains(strings.Fields(string(cmdline)), "unraid_cli_docker_acceptance=1") {
		t.Run("ipv6_only_native_shape", func(t *testing.T) { testIPv6OnlyNativeShape(t, s) })
	}
	for _, kind := range []string{"dynamic", "static", "default_and_custom", "dual_stack"} {
		t.Run(kind, func(t *testing.T) { testImageUpdateBridgePair(t, s, trusted, kind) })
	}
}

func testImageUpdateBridgePair(t *testing.T, s managementSession, trusted []string, kind string) {
	t.Helper()
	nonce := disk.ID()
	name := "network-update-" + nonce
	reg := deploymentRegistryFixture(t, true)
	prefixes := acceptanceBridgeSubnets(t)
	nets := make([]attachedBridge, 0, len(prefixes))
	var grants, custom []string
	for i, prefix := range prefixes {
		if kind == "default_and_custom" && i == 0 {
			names := strings.Fields(s.docker(t, "network", "ls", "--format", "{{.Name}}"))
			if !slices.Contains(names, "bridge") {
				cmdline, err := os.ReadFile("/proc/cmdline")
				mustLive(t, err)
				if slices.Contains(strings.Fields(string(cmdline)), "unraid_cli_docker_acceptance=1") {
					t.Fatal("release-kernel Docker fixture is missing its default bridge")
				}
				t.Skip("this installed-private daemon was started with bridge=none")
			}
			var bridge bridgeObservation
			mustLive(t, json.Unmarshal([]byte(s.docker(t, "network", "inspect", "--format", "{{json .}}", "bridge")), &bridge))
			if !containerID.MatchString(bridge.ID) || len(bridge.IPAM.Config) != 1 {
				t.Fatal("unexpected default bridge identity or IPv4 subnet")
			}
			p, err := netip.ParsePrefix(bridge.IPAM.Config[0].Subnet)
			mustLive(t, err)
			nets = append(nets, attachedBridge{name: "bridge", id: bridge.ID, prefix: p, priority: 1})
			continue
		}
		netName := fmt.Sprintf("%s-%d", name, i)
		netArgs := []string{"network", "create", "--driver", "bridge", "--subnet", prefix.String(), "--label", acceptanceLabel + "=" + nonce}
		var prefix6 netip.Prefix
		if kind == "dual_stack" {
			// Use a fresh RFC 4193 /48 and a distinct /64 per bridge.
			sum := sha256.Sum256([]byte(nonce))
			var base [16]byte
			base[0] = 0xfd
			copy(base[1:6], sum[:5])
			base[7] = byte(i + 1)
			prefix6 = netip.PrefixFrom(netip.AddrFrom16(base), 64)
			netArgs = append(netArgs, "--gateway", prefix.Addr().Next().String(), "--ipv6",
				"--subnet", prefix6.String(), "--gateway", prefix6.Addr().Next().String())
		}
		id := s.docker(t, append(netArgs, netName)...)
		if !containerID.MatchString(id) {
			t.Fatal("invalid new fixture bridge ID")
		}
		t.Cleanup(func() {
			if s.docker(t, "network", "inspect", "--format", "{{index .Labels \"com.unraid-cli.acceptance\"}}", id) != nonce {
				t.Fatal("network fixture ownership changed")
			}
			s.docker(t, "network", "rm", id)
		})
		n := attachedBridge{name: netName, id: id, alias: fmt.Sprintf("service-%d", i), priority: i + 1, prefix: prefix, prefix6: prefix6}
		if kind == "dual_stack" && i == 1 {
			addr := prefix6.Addr().As16()
			addr[15] = 0x39
			n.ip6 = netip.AddrFrom16(addr).String()
		}
		if (kind == "static" || kind == "dual_stack") && i == 1 {
			n.ip = prefix.Addr().Next().Next().Next().String()
			n.mac = "02:43:00:00:00:39"
		}
		nets = append(nets, n)
		grants = append(grants, "network:"+netName)
		custom = append(custom, netName)
	}
	form := s.issue(t, []string{"docker.template.save", "docker.template.delete"}, []string{"template:" + name})
	form(t, 0, "docker.template", "save", map[string]any{"target": name, "repository": reg.ref, "network": "bridge"}, true)
	t.Cleanup(func() { form(t, 0, "docker.template", "delete", map[string]any{"target": name}, true) })
	s.docker(t, "pull", reg.ref)
	args := []string{"run", "-d", "--pull=never", "--name", name, "--label", acceptanceLabel + "=" + nonce,
		"--label", "net.unraid.docker.managed=dockerman"}
	for _, n := range nets {
		if kind == "default_and_custom" && n.name != "bridge" {
			continue
		}
		fields := []string{"name=" + n.name, "gw-priority=" + strconv.Itoa(n.priority)}
		if n.alias != "" {
			fields = append(fields, "alias="+n.alias)
		}
		if n.ip != "" {
			fields = append(fields, "ip="+n.ip, "mac-address="+n.mac)
		}
		if n.ip6 != "" {
			fields = append(fields, "ip6="+n.ip6)
		}
		args = append(args, "--network", strings.Join(fields, ","))
	}
	old := s.docker(t, append(args, reg.ref)...)
	if !containerID.MatchString(old) {
		t.Fatal("invalid initial container ID")
	}
	owned := func() []string {
		return strings.Fields(s.docker(t, "ps", "-aq", "--no-trunc", "--filter", "label="+acceptanceLabel+"="+nonce))
	}
	t.Cleanup(func() {
		for _, id := range owned() {
			if !containerID.MatchString(id) || id == s.target || id == s.sibling {
				t.Fatal("invalid fixture container ID during cleanup")
			}
			s.docker(t, "rm", "-f", id)
		}
	})
	if kind == "default_and_custom" {
		// Docker CLI refuses a mix of built-in and user-defined network modes
		// in one run. An existing bridge container can acquire a second network.
		n := nets[1]
		s.docker(t, "network", "connect", "--alias", n.alias, "--gw-priority", strconv.Itoa(n.priority), n.id, old)
	}
	if kind == "dual_stack" {
		// A second running container has a distinct grant/label and must retain
		// its original addresses and endpoint IDs through replacement and rollback.
		peerName := name + "-peer"
		peerLabel := nonce + "-peer"
		peer := s.docker(t, "run", "-d", "--pull=never", "--label", acceptanceLabel+"="+peerLabel, "--name", peerName,
			"--network", nets[0].name, "--network", nets[1].name, reg.ref)
		if !containerID.MatchString(peer) || peer == old {
			t.Fatal("invalid dual-stack peer ID")
		}
		t.Cleanup(func() {
			if s.docker(t, "inspect", "--format", `{{index .Config.Labels "com.unraid-cli.acceptance"}}`, peer) != peerLabel {
				t.Fatal("peer ownership changed")
			}
			s.docker(t, "rm", "-f", peer)
		})
		before := s.docker(t, "inspect", "--format", "{{.Id}} {{.State.Pid}} {{.State.StartedAt}} {{.State.Running}}", peer)
		if !strings.HasSuffix(before, " true") {
			t.Fatal("dual-stack peer is not running")
		}
		t.Cleanup(func() {
			if after := s.docker(t, "inspect", "--format", "{{.Id}} {{.State.Pid}} {{.State.StartedAt}} {{.State.Running}}", peer); after != before {
				t.Fatalf("dual-stack peer process changed: before %s, after %s", before, after)
			}
		})
		for i := range nets {
			n := &nets[i]
			m := readLiveBridge(t, s, n.id).Containers[peer]
			v4, err4 := netip.ParsePrefix(m.IPv4Address)
			v6, err6 := netip.ParsePrefix(m.IPv6Address)
			if m.Name != peerName || !containerID.MatchString(m.EndpointID) || err4 != nil || err6 != nil || !n.prefix.Contains(v4.Addr()) || !n.prefix6.Contains(v6.Addr()) {
				t.Fatalf("peer did not acquire both families on %s: %+v", n.id, m)
			}
			n.peerID, n.peer = peer, m
		}
	}
	checkLiveBridges(t, s, old, name, nets, "")
	sibling := func() string { return s.docker(t, "inspect", "--format", "{{.Id}} {{.State.StartedAt}}", s.sibling) }
	siblingBefore := sibling()
	const action = "docker.container.update_image"
	cliFor := func(id string) func(int, ...string) []byte {
		_, token := s.issueWithToken(t, []string{action}, append([]string{id}, grants...))
		return func(code int, args ...string) []byte {
			t.Helper()
			cmd := append([]string{"--server", s.agentURL, "--token-file", token, "--json"}, args...)
			raw, msg := liveCommand(t, trusted, code, liveCLI, cmd...)
			if code != 0 {
				return []byte(msg)
			}
			return raw
		}
	}
	encode := func(id string, scheduled []string) string {
		t.Helper()
		input, err := json.Marshal(map[string]any{"target": id, "networks": scheduled})
		mustLive(t, err)
		return string(input)
	}
	call := func(cli func(int, ...string) []byte, id, request string) []byte {
		t.Helper()
		return cli(0, "call", action, "--apply", "--input", encode(id, custom), "--request-id", request)
	}
	reg.current.Store(1)
	cli := cliFor(old)
	limited := s.issue(t, []string{action}, append([]string{old}, grants[:len(grants)-1]...))
	denial := limited(t, 2, "docker.container", "update_image", map[string]any{"target": old, "networks": custom}, true)
	if !strings.Contains(string(denial), "HTTP 403") {
		t.Fatal("a missing bridge grant did not return HTTP 403")
	}
	if refusal := cli(2, "plan", action, "--input", encode(old, custom[:len(custom)-1])); !strings.Contains(string(refusal), "HTTP 403") {
		t.Fatal("an incomplete bridge declaration did not return HTTP 403")
	}
	if kind == "dynamic" {
		var plan struct {
			ID      string
			Targets []string
		}
		mustLive(t, json.Unmarshal(cli(0, "plan", action, "--input", encode(old, custom)), &plan))
		if plan.ID == "" || !slices.Equal(plan.Targets, append([]string{old}, grants...)) {
			t.Fatal("preflight omitted one of the actual bridge scopes")
		}
		network := nets[1]
		changeAlias := func(alias string) {
			s.docker(t, "network", "disconnect", network.id, old)
			s.docker(t, "network", "connect", "--alias", alias, "--gw-priority", strconv.Itoa(network.priority), network.id, old)
		}
		changeAlias("later-alias")
		rejected := cli(3, "call", action, "--apply", "--plan", plan.ID, "--input", encode(old, custom), "--request-id", disk.ID())
		if !strings.Contains(string(rejected), "HTTP 409") {
			t.Fatal("a changed live network attachment did not invalidate the original plan")
		}
		changeAlias(network.alias)
	}
	if !slices.Equal(owned(), []string{old}) || s.docker(t, "image", "inspect", "--format", "{{.Id}}", reg.ref) != reg.revisions[0].config.digest {
		t.Fatal("a rejected image update pulled the candidate or changed fixture ownership")
	}
	checkLiveBridges(t, s, old, name, nets, "")
	request := disk.ID()
	raw := call(cli, old, request)
	var updated struct {
		Action, Status string
		Targets        []string
		Results        []struct {
			Target, Status string
			Evidence       struct{ Ref string }
		}
	}
	mustLive(t, json.Unmarshal(raw, &updated))
	wantTargets := append([]string{old}, grants...)
	if updated.Action != action || updated.Status != "succeeded" || !slices.Equal(updated.Targets, wantTargets) || len(updated.Results) != len(wantTargets) {
		t.Fatal("image update did not report all approved container and network scopes")
	}
	next := updated.Results[0].Evidence.Ref
	for i, row := range updated.Results {
		if row.Target != wantTargets[i] || row.Status != "succeeded" || !containerID.MatchString(row.Evidence.Ref) || row.Evidence.Ref != next {
			t.Fatal("network-scoped result did not identify the same replacement container")
		}
	}
	if next == old || !slices.Equal(owned(), []string{next}) ||
		s.docker(t, "inspect", "--format", "{{.Image}}", next) != reg.revisions[1].config.digest {
		t.Fatal("image update did not leave just the replacement container at the expected revision")
	}
	checkLiveBridges(t, s, next, name, nets, old)
	var live, replay map[string]any
	mustLive(t, json.Unmarshal(raw, &live))
	mustLive(t, json.Unmarshal(call(cli, old, request), &replay))
	if !reflect.DeepEqual(live, replay) || !slices.Equal(owned(), []string{next}) {
		t.Fatal("a replay changed the successful image update")
	}

	started := time.Now().UTC()
	var observe func() ociStartFailure
	if kind == "dual_stack" {
		observe = watchFailedImageStart(t, nonce, reg.revisions[2].config.digest)
	}
	reg.current.Store(2)
	failedRequest := disk.ID()
	replacementCLI := cliFor(next)
	failed := call(replacementCLI, next, failedRequest)
	var receipt liveReceipt
	mustLive(t, json.Unmarshal(failed, &receipt))
	if receipt.Status == "succeeded" || receipt.Status == "running" || receipt.Action != action ||
		receipt.RequestID != failedRequest || !slices.Equal(receipt.Targets, append([]string{next}, grants...)) {
		t.Fatalf("entrypoint failure returned an unexpected receipt: %s", failed)
	}
	events := s.docker(t, "events", "--since", started.Format(time.RFC3339Nano), "--until", time.Now().UTC().Format(time.RFC3339Nano),
		"--filter", "type=container", "--filter", "container="+next, "--format", "{{.Action}}")
	eventNames := strings.Fields(events)
	if !slices.Contains(eventNames, "die") || !slices.Contains(eventNames, "start") ||
		!slices.Equal(owned(), []string{next}) || sibling() != siblingBefore ||
		s.docker(t, "inspect", "--format", "{{.Image}}", next) != reg.revisions[1].config.digest {
		t.Fatalf("restore did not return the original container to service after OCI refused the new image: %s", events)
	}
	if observe != nil {
		failure := observe()
		if failure.id == next {
			t.Fatal("the failed candidate was the restored container")
		}
		if failure.status != 0 {
			t.Logf("Engine POST /containers/%s/start returned HTTP %d with missing /fixture OCI error; restored container %s", failure.id, failure.status, next)
		} else {
			t.Logf("Engine inspect for candidate %s recorded missing /fixture OCI error; restored container %s", failure.id, next)
		}
	}
	checkLiveBridges(t, s, next, name, nets, old)
	var failedDoc, lookedUp map[string]any
	mustLive(t, json.Unmarshal(failed, &failedDoc))
	mustLive(t, json.Unmarshal(replacementCLI(0, "run", "lookup", failedRequest), &lookedUp))
	if !reflect.DeepEqual(failedDoc, lookedUp) {
		t.Fatal("lookup changed the failed image update receipt")
	}
	t.Logf("replacement and OCI start failure rollback retained both native bridges and gateway preference; successful request=%s failed request=%s", request, failedRequest)
}
