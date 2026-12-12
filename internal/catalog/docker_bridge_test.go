package catalog

import (
	"maps"
	"slices"
	"testing"
)

func TestDockerBridgeInputs(t *testing.T) {
	for _, verb := range []string{"create", "update"} {
		a, _ := Find("docker.network", verb)
		base := M{"target": "dual", "subnet": "192.0.2.0/24", "gateway": "192.0.2.1"}
		check := func(want bool, fields M) {
			t.Helper()
			in := maps.Clone(base)
			maps.Copy(in, fields)
			targets, err := a.Targets(in)
			if (err == nil) != want || err == nil && !slices.Equal(targets, []string{"network:dual"}) {
				t.Errorf("%s %v: targets %v, error %v", verb, in, targets, err)
			}
		}
		for _, fields := range []M{
			{}, {"internal": false}, {"internal": true},
			{"ipv6_enabled": true}, {"ipv6_enabled": false}, {"ipv6_subnet": "fd42::/64"},
			{"ipv6_enabled": true, "ipv6_subnet": "fd42::/64", "ipv6_gateway": "fd42::100"},
		} {
			check(true, fields)
		}
		for _, fields := range []M{
			{"internal": nil}, {"internal": "false"}, {"ipv6_subnet": ""}, {"ipv6_gateway": ""}, {"ipv6_subnet": nil}, {"ipv6_enabled": nil},
			{"ipv6_gateway": "fd42::1"}, {"ipv6_enabled": false, "ipv6_subnet": "fd42::/64"},
			{"ipv6_enabled": true, "ipv6_gateway": "fd42::1"}, {"ipv6_subnet": "fd42::1/64"},
			{"ipv6_subnet": "192.0.2.0/24"}, {"ipv6_subnet": "::ffff:192.0.2.0/120"},
			{"ipv6_subnet": "fe80::/64"}, {"ipv6_subnet": "ff00::/64"},
			{"ipv6_subnet": "fd42::/64", "ipv6_gateway": "fd43::1"},
			{"ipv6_subnet": "fd42::/64", "ipv6_gateway": "fd42::"},
			{"ipv6_subnet": "fd42::/64", "ipv6_gateway": "fd42::1%eth0"},
			{"ipv6_subnet": "fd42::/64", "ipv6_gateway": "192.0.2.1"},
			{"ipv6_enabled": true, "gateway": ""}, {"subnet": "192.0.2.1/24"},
		} {
			check(false, fields)
		}
	}
	del, _ := Find("docker.network", "delete")
	if _, err := del.Targets(M{"target": "dual", "ipv6_enabled": true}); err == nil {
		t.Fatal("delete accepted address configuration")
	}
}
