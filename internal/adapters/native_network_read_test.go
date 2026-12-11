package adapters

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestNativeNetworkSettingsAndDualStackRoutes(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := NativeNetwork{root: root}
	putServiceFixture(t, n, ident, "NAME=fixture\nLOCAL_TLD=example\nDOMAIN=directory\n")
	putServiceFixture(t, n, "/var/local/emhttp/network.ini", "[eth0]\nIPADDR:0=192.0.2.2\nIPADDR6:2=2001:db8::1\nDNS_SERVER1=192.0.2.9\nDHCP_KEEPRESOLV=yes\nPRIVATE=private\n")
	putServiceFixture(t, n, "/etc/resolv.conf", "nameserver 2001:db8::53 # eth0:v6\n")
	got, err := n.Settings(t.Context())
	want := map[string]string{"hostname": "fixture", "domain": "example", "eth0.IPADDR:0": "192.0.2.2", "eth0.IPADDR6:2": "2001:db8::1", "eth0.DNS_SERVER1": "192.0.2.9", "eth0.DHCP_KEEPRESOLV": "yes", "resolver.1": "2001:db8::53"}
	if err != nil || !reflect.DeepEqual(got.Values, want) {
		t.Fatalf("settings %+v %v", got, err)
	}
	n.run = func(ctx context.Context, path string, args ...string) (string, error) {
		if path != "/sbin/ip" {
			t.Fatal(path)
		}
		switch {
		case slices.Equal(args, []string{"-j", "-4", "route", "show", "table", "all"}):
			return `[{"dst":"192.0.2.0/24"}]`, nil
		case slices.Equal(args, []string{"-j", "-6", "route", "show", "table", "all"}):
			return `[{"dst":"2001:db8::/64"}]`, nil
		default:
			t.Fatalf("unexpected args %v", args)
			return "", nil
		}
	}
	routes, err := n.Routes(t.Context())
	if err != nil || len(routes.Items) != 2 {
		t.Fatalf("routes %+v %v", routes, err)
	}
}
