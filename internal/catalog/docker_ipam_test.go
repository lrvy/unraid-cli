package catalog

import (
	"maps"
	"slices"
	"testing"
)

func TestDockerIPAMScopesAndRequests(t *testing.T) {
	a, found := Find("docker.settings.ipam", "update")
	if !found || a.ID != DockerIPAMUpdate || a.Effect != "write" || !a.Preflight {
		t.Fatal("missing scoped preflight action")
	}
	service, _ := Find("docker.settings", "update")
	for _, name := range []string{"eth1", "br0", "bond13.257", "br1.4094", "wlan7", "eth1234567.4094"} {
		scope := "docker-interface:" + name
		in := M{"target": name, "family": "ipv4", "enabled": true}
		targets, err := a.Targets(in)
		if err != nil || !slices.Equal(targets, []string{scope}) || !a.ValidScope(scope) || service.ValidScope(scope) {
			t.Errorf("incorrect IPAM or host service scope for %q", name)
		}
	}
	if a.ValidScope("host") || a.ValidScope("network:eth0") || a.ValidScope("eth0") || a.ValidScope("*") {
		t.Fatal("unrelated grant matched interface settings")
	}
	for _, name := range []string{"br0.0", "eth1.4095", "wlan0.301.4", "eth0/xx", "bridge", "lo", "../br0", "br0:echo", "br0_1", "en0", "eth12345678.4094"} {
		_, err := a.Targets(M{"target": name, "family": "ipv4", "enabled": false})
		if err == nil || a.ValidScope("docker-interface:"+name) {
			t.Errorf("invalid interface %q accepted", name)
		}
	}
	base := M{"target": "eth1", "family": "ipv4", "enabled": true}
	check := func(want bool, changes M) {
		t.Helper()
		in := maps.Clone(base)
		maps.Copy(in, changes)
		_, err := a.Targets(in)
		if (err == nil) != want {
			t.Errorf("Targets(%v): %v, want valid %t", in, err, want)
		}
	}
	for _, in := range []M{
		{}, {"gateway": ""}, {"pool": ""}, {"family": "ipv6", "gateway": ""},
		{"enabled": false}, {"enabled": false, "family": "ipv6"},
		{"gateway": "192.0.2.1", "pool": "192.0.2.128/26"},
		{"family": "ipv6", "subnet": "fd00:beef::/64", "gateway": "fd00:beef::1"},
	} {
		check(true, in)
	}
	for _, in := range []M{
		{"enabled": false, "pool": ""}, {"enabled": false, "gateway": ""}, {"enabled": false, "subnet": "192.0.2.0/24"},
		{"family": "ipv6", "pool": ""}, {"family": "ipv6", "pool": "fd00::/112"}, {"family": "IPv4"},
		{"subnet": ""}, {"subnet": "fd00::/64"}, {"pool": "fd00::/80"}, {"gateway": "fd00::1"},
		{"pool": "192.0.2.0/25", "gateway": "192.0.2.1"}, {"gateway": "::ffff:192.0.2.1"},
		{"enabled": "yes"}, {"target": "host"}, {"driver": "bridge"}, {"subnet": 5.0},
	} {
		check(false, in)
	}
	for _, required := range []string{"target", "enabled", "family"} {
		missing := maps.Clone(base)
		delete(missing, required)
		if _, err := a.Targets(missing); err == nil {
			t.Errorf("missing %s", required)
		}
	}
}

func TestDockerIPAMGeometry(t *testing.T) {
	for _, row := range []struct {
		family, subnet, gateway, pool string
		ok                            bool
	}{
		{"ipv4", "192.0.2.0/24", "192.0.2.1", "192.0.2.64/26", true},
		{"ipv4", "10.32.0.0/12", "10.33.0.1", "10.34.0.0/16", true},
		{"ipv4", "198.51.100.4/30", "198.51.100.6", "", true},
		{"ipv4", "198.51.100.4/30", "198.51.100.7", "", false},
		{"ipv4", "192.0.2.0/24", "192.0.2.0", "", false},
		{"ipv4", "192.0.2.0/24", "192.0.3.1", "", false},
		{"ipv4", "192.0.2.128/25", "", "192.0.2.0/26", false},
		{"ipv4", "192.0.2.0/25", "", "192.0.2.0/25", false},
		{"ipv4", "192.0.2.0/25", "", "192.0.2.0/24", false},
		{"ipv4", "192.0.2.0/24", "192.0.2.10", "192.0.2.0/25", false},
		{"ipv4", "192.0.2.0/31", "", "", false},
		{"ipv4", "192.0.2.3/24", "", "", false},
		{"ipv4", "192.0.2.0/24", "", "192.0.2.9/28", false},
		{"ipv4", "0.0.0.0/8", "", "", false},
		{"ipv4", "126.0.0.0/7", "", "", false},
		{"ipv4", "224.0.0.0/16", "", "", false},
		{"ipv4", "240.0.0.0/16", "", "", false},
		{"ipv4", "169.254.0.0/16", "", "", false},
		{"ipv4", "192.0.2.0/24", "::ffff:192.0.2.1", "", false},
		{"ipv4", "192.0.2.0/24", "192.0.2.001", "", false},
		{"ipv6", "2001:db8:2::/64", "2001:db8:2::11", "", true},
		{"ipv6", "fd10:fea::/64", "", "", true},
		{"ipv6", "fd10:fea::/64", "fd10:fea::", "", false},
		{"ipv6", "fd10:fea::/64", "fd10:a11::1", "", false},
		{"ipv6", "fd10:fea::/64", "fd10:fea::1%eth1", "", false},
		{"ipv6", "fd10:fea::/64", "fd10:fea::1", "fd10:fea:0:0:1000::/80", false},
		{"ipv6", "::ffff:192.0.2.0/120", "", "", false},
		{"ipv6", "fe80::/64", "", "", false},
		{"ipv6", "ff02::/64", "", "", false},
		{"ipv6", "FD10:0000::/64", "", "", false},
		{"ipv4", "", "192.0.2.1", "", false},
		{"other", "fd10:fea::/64", "", "", false},
	} {
		if got := ValidDockerIPAM(row.family, row.subnet, row.gateway, row.pool); got != row.ok {
			t.Errorf("ValidDockerIPAM(%q,%q,%q,%q)=%t; want %t", row.family, row.subnet, row.gateway, row.pool, got, row.ok)
		}
	}
}
