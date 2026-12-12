//go:build linux && amd64 && integration

package docker_test

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/netip"
	"slices"
	"testing"
)

type bridgeObservation struct {
	ID, Name, Scope, Driver                               string
	Internal, EnableIPv6, Attachable, Ingress, ConfigOnly bool
	EnableIPv4                                            *bool
	Options, Labels                                       map[string]string
	Containers                                            map[string]json.RawMessage
	IPAM                                                  struct {
		Driver  string
		Options map[string]string
		Config  []struct {
			Subnet, Gateway, IPRange string
			AuxiliaryAddresses       map[string]string
		}
	}
}

// Pick distinct RFC1918 prefixes that do not overlap an interface on the isolated
// guest. Docker also checks its IPAM allocation table when creating each bridge.
func acceptanceBridgeSubnets(t *testing.T) [2]netip.Prefix {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	mustLive(t, err)
	var occupied []netip.Prefix
	for _, address := range addresses {
		prefix, err := netip.ParsePrefix(address.String())
		mustLive(t, err)
		occupied = append(occupied, prefix.Masked())
	}
	var selected [2]netip.Prefix
	count := 0
	for attempts := 0; attempts < 256 && count < len(selected); attempts++ {
		var suffix [2]byte
		_, err := rand.Read(suffix[:])
		mustLive(t, err)
		candidate := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, suffix[0], suffix[1], 0}), 24)
		if slices.ContainsFunc(occupied, candidate.Overlaps) {
			continue
		}
		selected[count] = candidate
		occupied = append(occupied, candidate)
		count++
	}
	if count != len(selected) {
		t.Fatal("could not allocate two unused guest bridge prefixes")
	}
	return selected
}

func testNetworks(t *testing.T, s managementSession) {
	t.Helper()
	var nonce [12]byte
	_, err := rand.Read(nonce[:])
	mustLive(t, err)
	name := "unraid-cli-test-" + hex.EncodeToString(nonce[:])
	key := "network:" + name
	prefixes := acceptanceBridgeSubnets(t)

	matches := func(t *testing.T, filter string) string {
		t.Helper()
		return s.docker(t, "network", "ls", "--no-trunc", "--filter", filter, "--format", "{{.ID}}")
	}
	byName := "name=" + name
	if matches(t, byName) != "" {
		t.Fatal("generated network name is already in use")
	}
	call := s.issue(t, []string{"docker.network.create", "docker.network.update", "docker.network.delete"}, []string{key})
	change := func(t *testing.T, verb string, config map[string]any) string {
		t.Helper()
		raw := call(t, 0, "docker.network", verb, config, true)
		var receipt struct {
			Action, Status string
			Targets        []string
			Results        []struct {
				Target, Status string
				Evidence       struct{ Ref string }
			}
		}
		mustLive(t, json.Unmarshal(raw, &receipt))
		if receipt.Action != "docker.network."+verb || receipt.Status != "succeeded" || !slices.Equal(receipt.Targets, []string{key}) || len(receipt.Results) != 1 {
			t.Fatalf("%s did not produce a successful single-network receipt", verb)
		}
		result := receipt.Results[0]
		if result.Status != "succeeded" || result.Target != key || result.Evidence.Ref == "" {
			t.Fatalf("%s receipt lacks scoped completion evidence", verb)
		}
		return result.Evidence.Ref
	}
	params := func(prefix netip.Prefix, internal bool) map[string]any {
		return map[string]any{"target": name, "subnet": prefix.String(), "gateway": prefix.Addr().Next().String(), "internal": internal}
	}
	verify := func(t *testing.T, id string, prefix netip.Prefix, internal bool) {
		t.Helper()
		if !containerID.MatchString(id) || matches(t, byName) != id {
			t.Fatal("network name does not uniquely resolve to the ID returned by the fixture action")
		}
		var n bridgeObservation
		mustLive(t, json.Unmarshal([]byte(s.docker(t, "network", "inspect", "--format", "{{json .}}", id)), &n))
		if n.ID != id || n.Name != name || n.Scope != "local" || n.Driver != "bridge" || n.Internal != internal {
			t.Fatalf("bridge %s has unexpected configuration or identity", id)
		}
		if len(n.Containers) != 0 || s.docker(t, "container", "ls", "--all", "--quiet", "--no-trunc", "--filter", "network="+id) != "" {
			t.Fatalf("bridge %s has an attached container", id)
		}
		if n.EnableIPv6 || (n.EnableIPv4 != nil && !*n.EnableIPv4) || n.Attachable || n.Ingress || n.ConfigOnly || len(n.Options) != 0 || len(n.Labels) != 0 {
			t.Fatalf("bridge %s is not an empty standalone IPv4 fixture", id)
		}
		if n.IPAM.Driver != "default" || len(n.IPAM.Options) != 0 || len(n.IPAM.Config) != 1 {
			t.Fatalf("bridge %s has unexpected IPAM configuration", id)
		}
		ipam := n.IPAM.Config[0]
		if ipam.Subnet != prefix.String() || ipam.Gateway != prefix.Addr().Next().String() || ipam.IPRange != "" || len(ipam.AuxiliaryAddresses) != 0 {
			t.Fatalf("bridge %s did not retain the requested subnet and gateway", id)
		}
	}

	// Each name-based write is preceded by an Engine check against the ID the
	// preceding action returned. Never adopt or clean up another network.
	var original, replacement string
	if !t.Run("create", func(t *testing.T) {
		if matches(t, byName) != "" {
			t.Fatal("fixture name appeared before create")
		}
		original = change(t, "create", params(prefixes[0], false))
		verify(t, original, prefixes[0], false)
	}) || original == "" {
		return
	}
	if !t.Run("unchanged", func(t *testing.T) {
		verify(t, original, prefixes[0], false)
		if got := change(t, "update", params(prefixes[0], false)); got != original {
			t.Fatal("unchanged update replaced the fixture bridge")
		}
		verify(t, original, prefixes[0], false)
	}) {
		return
	}
	if !t.Run("replace", func(t *testing.T) {
		verify(t, original, prefixes[0], false)
		replacement = change(t, "update", params(prefixes[1], true))
		if replacement == original || matches(t, "id="+original) != "" {
			t.Fatal("IPAM update did not replace the original bridge")
		}
		verify(t, replacement, prefixes[1], true)
	}) || replacement == "" {
		return
	}
	t.Run("delete", func(t *testing.T) {
		verify(t, replacement, prefixes[1], true)
		if got := change(t, "delete", map[string]any{"target": name}); got != "absent:"+replacement {
			t.Fatal("delete receipt does not refer to the replacement bridge")
		}
		for _, filter := range []string{byName, "id=" + original, "id=" + replacement} {
			if matches(t, filter) != "" {
				t.Fatalf("fixture bridge still matches %q after deletion", filter)
			}
		}
	})
}
