//go:build linux && amd64 && integration

package docker_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"
)

func testIPv6OnlyNativeShape(t *testing.T, s managementSession) {
	t.Helper()
	socket := requireAcceptanceGuest(t)
	var nonce [8]byte
	_, err := rand.Read(nonce[:])
	mustLive(t, err)
	token := hex.EncodeToString(nonce[:])
	name := "v6-only-" + token
	networkName := name + "-net"
	label := acceptanceLabel + "=" + token
	prefix := netip.PrefixFrom(netip.AddrFrom16([16]byte{0xfd, nonce[0], nonce[1], nonce[2], nonce[3], nonce[4], nonce[5], nonce[6]}), 64)
	networkID := s.docker(t, "network", "create", "--driver", "bridge", "--ipv4=false", "--ipv6", "--subnet", prefix.String(), "--label", label, networkName)
	if !containerID.MatchString(networkID) {
		t.Fatalf("invalid created bridge ID %q", networkID)
	}
	t.Cleanup(func() { s.docker(t, "network", "rm", networkID) })
	id := s.docker(t, "create", "--pull=never", "--network", networkName, "--name", name, "--label", label, "cli-test-image:local", "/fixture")
	if !containerID.MatchString(id) {
		t.Fatalf("invalid created container ID %q", id)
	}
	t.Cleanup(func() { s.docker(t, "rm", "-f", id) })
	s.docker(t, "start", id)

	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		current, err := os.Lstat(dockerSocket)
		if err != nil {
			return nil, err
		}
		if !os.SameFile(socket, current) || current.Mode().Type() != os.ModeSocket {
			return nil, fmt.Errorf("acceptance Engine socket changed")
		}
		return (&net.Dialer{}).DialContext(ctx, "unix", dockerSocket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	get := func(path string, dst any) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://engine"+path, nil)
		mustLive(t, err)
		resp, err := client.Do(req)
		mustLive(t, err)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s returned HTTP %d", path, resp.StatusCode)
		}
		mustLive(t, json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(dst))
	}

	var c struct {
		ID, Name string
		Config   struct{ Labels map[string]string }
		State    struct {
			Running bool
			Pid     int
		}
		NetworkSettings struct {
			Networks map[string]struct {
				NetworkID, EndpointID, GlobalIPv6Address string
				GlobalIPv6PrefixLen                      int
				IPAddress                                json.RawMessage
			}
		}
	}
	get("/containers/"+id+"/json", &c)
	ep, ok := c.NetworkSettings.Networks[networkName]
	if !ok || c.ID != id || c.Name != "/"+name || c.Config.Labels[acceptanceLabel] != token ||
		!c.State.Running || c.State.Pid < 2 || len(c.NetworkSettings.Networks) != 1 ||
		ep.NetworkID != networkID || !containerID.MatchString(ep.EndpointID) {
		t.Fatalf("unexpected running container or network attachment for %s", id)
	}
	var n struct {
		ID, Name, Driver       string
		EnableIPv4, EnableIPv6 *bool
		Labels                 map[string]string
		IPAM                   struct{ Config []struct{ Subnet string } }
		Containers             map[string]struct {
			Name, EndpointID, IPv6Address string
			IPv4Address                   json.RawMessage
		}
	}
	get("/networks/"+networkID, &n)
	member, ok := n.Containers[id]
	if !ok || n.ID != networkID || n.Name != networkName || n.Driver != "bridge" || n.Labels[acceptanceLabel] != token ||
		n.EnableIPv4 == nil || *n.EnableIPv4 || n.EnableIPv6 == nil || !*n.EnableIPv6 ||
		len(n.IPAM.Config) != 1 || n.IPAM.Config[0].Subnet != prefix.String() ||
		len(n.Containers) != 1 || member.Name != name || member.EndpointID != ep.EndpointID {
		t.Fatalf("unexpected IPv6-only bridge or membership for %s: %+v", networkID, n)
	}
	shape := func(field string, raw json.RawMessage) string {
		t.Helper()
		switch string(raw) {
		case "":
			return "missing"
		case "null":
			return "null"
		case `""`:
			return "empty-string"
		default:
			t.Fatalf("IPv6-only %s unexpectedly contained %s", field, raw)
			return ""
		}
	}
	networkShape := shape("network.Containers[id].IPv4Address", member.IPv4Address)
	containerShape := shape("container.endpoint.IPAddress", ep.IPAddress)
	ip, err := netip.ParseAddr(ep.GlobalIPv6Address)
	mustLive(t, err)
	cidr, err := netip.ParsePrefix(member.IPv6Address)
	mustLive(t, err)
	if !ip.Is6() || !prefix.Contains(ip) || ep.GlobalIPv6PrefixLen != 64 || cidr != netip.PrefixFrom(ip, 64) {
		t.Fatalf("IPv6 endpoint, network member and subnet disagree: %s/%d, %s, %s", ip, ep.GlobalIPv6PrefixLen, cidr, prefix)
	}
	proc, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/if_inet6", c.State.Pid))
	mustLive(t, err)
	addrBytes := ip.As16()
	want := hex.EncodeToString(addrBytes[:])
	var devices []string
	for _, line := range strings.Split(string(proc), "\n") {
		f := strings.Fields(line)
		if len(f) == 6 && f[0] == want && f[2] == "40" && f[3] == "00" && f[5] != "lo" {
			devices = append(devices, f[5])
		}
	}
	if len(devices) != 1 {
		t.Fatalf("expected %s on one kernel interface of container PID %d, got %q", cidr, c.State.Pid, proc)
	}
	t.Logf("IPv6-only Engine raw JSON network.Containers[id].IPv4Address=%s container.endpoint.IPAddress=%s network=%s container=%s IPv6=%s PID=%d interface=%s",
		networkShape, containerShape, networkID, id, cidr, c.State.Pid, devices[0])
}
