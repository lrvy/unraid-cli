package adapters

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

const privateIPAMConfig = "# keep this line\nDOCKER_ENABLED=\"no\"\nDOCKER_AUTO_BR4=\"6\"\nDOCKER_GATEWAY6_BR4=\"fd04::1\"\nDOCKER_CUSTOM_NETWORKS=\"br5 br7 \"\nDOCKER_SUBNET6_BR5=\"fd05::/64\"\nDOCKER_GATEWAY6_BR5=\"fd05::1\"\nDOCKER_SUBNET_BR7=\"10.77.0.0/24\"\nUNRELATED='keep bytes'\n"

const ipamAddresses = `[
 {"ifindex":4,"ifname":"br4","mtu":1500,"operstate":"UP","address":"02:00:00:00:00:04","link_type":"ether","flags":["UP","LOWER_UP","BROADCAST","MULTICAST"],"addr_info":[{"family":"inet","local":"192.0.2.9","prefixlen":24,"scope":"global","label":"br4"},{"family":"inet6","local":"fd04::9","prefixlen":64,"scope":"global"}]},
 {"ifindex":5,"ifname":"br5","mtu":1500,"operstate":"UP","address":"02:00:00:00:00:05","link_type":"ether","flags":["UP","LOWER_UP","BROADCAST","MULTICAST"],"addr_info":[]},
 {"ifindex":7,"ifname":"br7","mtu":1500,"operstate":"UP","address":"02:00:00:00:00:07","link_type":"ether","flags":["UP","LOWER_UP","BROADCAST","MULTICAST"],"addr_info":[]}
]`

const ipamRoutes4 = `[
 {"dst":"default","gateway":"192.0.2.1","dev":"br4","metric":40},
 {"dst":"192.0.2.0/24","dev":"br4","protocol":"kernel","scope":"link","prefsrc":"192.0.2.9"}
]`

const ipamRoutes6 = `[
 {"dst":"default","gateway":"fd04::1","dev":"br4","metric":60},
 {"dst":"fd04::/64","dev":"br4","protocol":"kernel","metric":256}
]`

type dockerIPAMFixture struct {
	*Docker
	t                                   *testing.T
	config, addresses, routes4, routes6 string
	applies                             int
	running                             bool
	afterApply                          func()
}

func newDockerIPAMFixture(t *testing.T) *dockerIPAMFixture {
	t.Helper()
	f := &dockerIPAMFixture{t: t, addresses: ipamAddresses, routes4: ipamRoutes4, routes6: ipamRoutes6}
	f.Docker = fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.Path != "/_ping" {
			t.Fatalf("unexpected Engine request %s %s", r.Method, r.URL.Path)
		}
		if !f.running {
			return nil, syscall.ENOENT
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("OK"))}, nil
	})
	f.config = f.localPath(dockerSettings)
	for path, data := range map[string]string{f.config: privateIPAMConfig, f.localPath("/var/local/emhttp/var.ini"): "fsState=\"Stopped\"\n", f.localPath("/var/local/emhttp/network.ini"): "[eth4]\nPROTOCOL:0=\"ipv4+ipv6\"\n[eth5]\nPROTOCOL:0=\"ipv4+ipv6\"\n"} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0640); err != nil {
			t.Fatal(err)
		}
	}
	f.run = func(_ context.Context, tool string, args ...string) (string, error) {
		switch tool + " " + strings.Join(args, " ") {
		case "/sbin/ip -j address show":
			return f.addresses, nil
		case "/sbin/ip -j -4 route show":
			return f.routes4, nil
		case "/sbin/ip -j -6 route show":
			return f.routes6, nil
		case "/usr/local/sbin/emcmd cmdStatus=Apply":
			f.applies++
			if f.afterApply != nil {
				f.afterApply()
			}
			return "", nil
		default:
			t.Fatalf("unexpected native invocation %q %q", tool, args)
			return "", errTarget
		}
	}
	return f
}
func (f *dockerIPAMFixture) bytes() []byte {
	f.t.Helper()
	b, err := os.ReadFile(f.config)
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}
func (f *dockerIPAMFixture) grant(target string) context.Context {
	return WithGrant(f.t.Context(), catalog.DockerIPAMUpdate, []string{"docker-interface:" + target})
}
func (f *dockerIPAMFixture) apply(input map[string]any) {
	f.t.Helper()
	ctx := f.grant(input["target"].(string))
	v, err := f.DockerIPAMVersion(ctx, input)
	if err != nil {
		f.t.Fatalf("cannot plan %s %s: %v", input["target"], input["family"], err)
	}
	n := f.applies
	ref, err := f.UpdateDockerIPAM(ctx, input, v)
	if err != nil {
		f.t.Fatal(err)
	}
	if f.applies != n+1 || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(ref.Ref) {
		f.t.Fatal("missing native apply or receipt generation")
	}
}

func TestDockerIPAMNative(t *testing.T) {
	f := newDockerIPAMFixture(t)
	initial, err := os.Stat(f.config)
	if err != nil {
		t.Fatal(err)
	}
	unchanged := []string{"# keep this line\n", "DOCKER_SUBNET_BR7=\"10.77.0.0/24\"\n", "UNRELATED='keep bytes'\n"}
	check := func(want map[string]string) {
		t.Helper()
		b := f.bytes()
		info, err := os.Stat(f.config)
		if err != nil {
			t.Fatal(err)
		}
		before, after := initial.Sys().(*syscall.Stat_t), info.Sys().(*syscall.Stat_t)
		if info.Mode() != initial.Mode() || before.Uid != after.Uid || before.Gid != after.Gid {
			t.Fatal("docker.cfg ownership or permissions changed")
		}
		for _, line := range unchanged {
			if !bytes.Contains(b, []byte(line)) {
				t.Fatal("unselected docker.cfg line changed")
			}
		}
		values := parseINI(string(b))[""]
		for k, v := range want {
			if got, ok := values[k]; !ok || got != v {
				t.Fatalf("%s = %q, want %q", k, got, v)
			}
		}
	}

	f.apply(map[string]any{"target": "br4", "family": "ipv4", "enabled": true, "pool": "192.0.2.128/26"})
	values := parseINI(string(f.bytes()))[""]
	if !strings.Contains(values["DOCKER_AUTO_BR4"], "4") || !strings.Contains(values["DOCKER_AUTO_BR4"], "6") {
		t.Fatal("automatic family update lost the IPv6 selection")
	}
	check(map[string]string{"DOCKER_DHCP_BR4": "192.0.2.128/26", "DOCKER_GATEWAY6_BR4": "fd04::1", "DOCKER_SUBNET6_BR5": "fd05::/64"})
	f.apply(map[string]any{"target": "br4", "family": "ipv4", "enabled": false})
	check(map[string]string{"DOCKER_AUTO_BR4": "6", "DOCKER_DHCP_BR4": "", "DOCKER_GATEWAY6_BR4": "fd04::1"})
	f.apply(map[string]any{"target": "br5", "family": "ipv4", "enabled": true, "subnet": "198.51.100.0/24", "gateway": "198.51.100.1", "pool": "198.51.100.128/26"})
	check(map[string]string{"DOCKER_SUBNET_BR5": "198.51.100.0/24", "DOCKER_GATEWAY_BR5": "198.51.100.1", "DOCKER_RANGE_BR5": "198.51.100.128/26", "DOCKER_SUBNET6_BR5": "fd05::/64", "DOCKER_GATEWAY6_BR5": "fd05::1", "DOCKER_CUSTOM_NETWORKS": "br5 br7 "})
	f.apply(map[string]any{"target": "br5", "family": "ipv6", "enabled": true, "subnet": "fd15::/64", "gateway": "fd15::1"})
	check(map[string]string{"DOCKER_SUBNET6_BR5": "fd15::/64", "DOCKER_GATEWAY6_BR5": "fd15::1", "DOCKER_RANGE_BR5": "198.51.100.128/26"})
	f.apply(map[string]any{"target": "br5", "family": "ipv6", "enabled": false})
	check(map[string]string{"DOCKER_SUBNET6_BR5": "", "DOCKER_GATEWAY6_BR5": "", "DOCKER_RANGE_BR5": "198.51.100.128/26", "DOCKER_CUSTOM_NETWORKS": "br5 br7 "})
}

func TestDockerIPAMRevalidates(t *testing.T) {
	input := map[string]any{"target": "br4", "family": "ipv4", "enabled": true, "pool": "192.0.2.128/26"}
	for name, change := range map[string]func(*dockerIPAMFixture){
		"ifindex": func(f *dockerIPAMFixture) {
			f.addresses = strings.Replace(f.addresses, `"ifindex":4`, `"ifindex":14`, 1)
		},
		"mac": func(f *dockerIPAMFixture) {
			f.addresses = strings.Replace(f.addresses, "02:00:00:00:00:04", "02:00:00:00:10:04", 1)
		},
		"default_gateway": func(f *dockerIPAMFixture) { f.routes4 = strings.Replace(f.routes4, "192.0.2.1", "192.0.2.2", 1) },
		"settings": func(f *dockerIPAMFixture) {
			if err := os.WriteFile(f.config, append(f.bytes(), []byte("# external edit\n")...), 0640); err != nil {
				f.t.Fatal(err)
			}
		},
		"daemon_started": func(f *dockerIPAMFixture) { f.running = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newDockerIPAMFixture(t)
			ctx := f.grant("br4")
			v, err := f.DockerIPAMVersion(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			change(f)
			before := f.bytes()
			if _, err := f.UpdateDockerIPAM(ctx, input, v); !errors.Is(err, ErrNotApplied) {
				t.Fatal("stale approval accepted", err)
			}
			if f.applies != 0 || !bytes.Equal(before, f.bytes()) {
				t.Fatal("stale approval touched docker.cfg or dispatched")
			}
		})
	}
}

func TestDockerIPAMRejectsUnsafePlans(t *testing.T) {
	f := newDockerIPAMFixture(t)
	for _, in := range []map[string]any{
		{"target": "br8", "family": "ipv4", "enabled": true, "subnet": "203.0.113.0/24"},
		{"target": "br4", "family": "ipv4", "enabled": true, "pool": "192.0.2.32/24"},
		{"target": "br4", "family": "ipv4", "enabled": true, "gateway": "192.0.2.3"},
		{"target": "br4", "family": "ipv4", "enabled": true, "pool": "192.0.2.8/30"},
		{"target": "br4", "family": "ipv4", "enabled": true, "pool": "203.0.113.128/25"},
		{"target": "br5", "family": "ipv4", "enabled": true, "subnet": "10.77.0.0/24"},
		{"target": "br5", "family": "ipv4", "enabled": true, "subnet": "192.0.2.0/25"},
	} {
		if _, err := f.DockerIPAMVersion(t.Context(), in); err == nil {
			t.Fatalf("accepted unsafe plan for %v", in)
		}
	}
	in := map[string]any{"target": "br4", "family": "ipv4", "enabled": true, "pool": "192.0.2.128/26"}
	v, err := f.DockerIPAMVersion(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.UpdateDockerIPAM(f.grant("br5"), in, v); !errors.Is(err, ErrNotApplied) {
		t.Fatal("sibling-only grant reached update")
	}
	f.running = true
	if _, err := f.DockerIPAMVersion(t.Context(), in); err == nil {
		t.Fatal("enabled Engine accepted stop-only setting")
	}
	if f.applies != 0 || string(f.bytes()) != privateIPAMConfig {
		t.Fatal("rejected input changed disk or dispatched")
	}
}

func TestDockerIPAMRequiresPostApplyReadback(t *testing.T) {
	f := newDockerIPAMFixture(t)
	ctx := f.grant("br4")
	in := map[string]any{"target": "br4", "family": "ipv4", "enabled": true, "pool": "192.0.2.128/26"}
	v, err := f.DockerIPAMVersion(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	// A successful native command with divergent persisted state must not
	// produce a success receipt for the requested DHCP pool.
	f.afterApply = func() {
		before := f.bytes()
		next := bytes.Replace(before, []byte("192.0.2.128/26"), []byte("192.0.2.192/26"), 1)
		if bytes.Equal(next, before) {
			t.Fatal("expected new pool before emcmd")
		}
		if err := os.WriteFile(f.config, next, 0640); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.UpdateDockerIPAM(ctx, in, v); err == nil || f.applies != 1 {
		t.Fatal("mismatched applied state accepted")
	}
}

func TestDockerIPAMFirstManualInterface(t *testing.T) {
	f := newDockerIPAMFixture(t)
	// DockerMan's list is consumed as "interface + trailing space". A
	// newly selected manual interface must not change siblings' membership.
	cfg := strings.Replace(privateIPAMConfig, "br5 br7 ", "br7 ", 1)
	cfg = strings.ReplaceAll(cfg, `DOCKER_SUBNET6_BR5="fd05::/64"`, `DOCKER_SUBNET6_BR5=""`)
	if err := os.WriteFile(f.config, []byte(cfg), 0640); err != nil {
		t.Fatal(err)
	}
	f.apply(map[string]any{"target": "br5", "family": "ipv4", "enabled": true, "subnet": "198.51.100.0/24", "pool": "198.51.100.128/26"})
	members := parseINI(string(f.bytes()))[""]["DOCKER_CUSTOM_NETWORKS"]
	if !strings.HasSuffix(members, " ") || len(strings.Fields(members)) != 2 || !strings.Contains(members, "br7 ") || !strings.Contains(members, "br5 ") {
		t.Fatal("manual network list missing a native member or its trailing delimiter")
	}
}

func TestDockerIPAMRequiresStoppedServiceReadback(t *testing.T) {
	f := newDockerIPAMFixture(t)
	ctx, cancel := context.WithTimeout(f.grant("br4"), 500*time.Millisecond)
	defer cancel()
	input := map[string]any{"target": "br4", "family": "ipv4", "enabled": true, "pool": "192.0.2.128/26"}
	v, err := f.DockerIPAMVersion(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	f.afterApply = func() { f.running = true }
	if _, err := f.UpdateDockerIPAM(ctx, input, v); err == nil || f.applies != 1 {
		t.Fatal("native Apply succeeded but the Engine did not remain stopped")
	}
}

func TestDockerIPAMCustomNetworkMembership(t *testing.T) {
	// The release rc.docker tests for the exact name followed by a literal
	// space. Older or externally edited lists can omit the final delimiter.
	for _, tc := range []struct {
		name, old    string
		wantNeighbor bool
	}{
		{"selected_last_without_delimiter", "br7 br5", true},
		{"neighbor_last_without_delimiter", "br7", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDockerIPAMFixture(t)
			cfg := strings.Replace(privateIPAMConfig, "br5 br7 ", tc.old, 1)
			cfg = strings.Replace(cfg, `DOCKER_SUBNET6_BR5="fd05::/64"`, `DOCKER_SUBNET6_BR5=""`, 1)
			if err := os.WriteFile(f.config, []byte(cfg), 0640); err != nil {
				t.Fatal(err)
			}
			f.apply(map[string]any{"target": "br5", "family": "ipv4", "enabled": true, "subnet": "198.51.100.0/24"})
			members := parseINI(string(f.bytes()))[""]["DOCKER_CUSTOM_NETWORKS"]
			if !strings.Contains(members, "br5 ") || strings.Contains(members, "br7 ") != tc.wantNeighbor {
				t.Fatalf("wrong native membership after update %q → %q", tc.old, members)
			}
		})
	}
}

func TestDockerIPAMLocalAddressCollisions(t *testing.T) {
	const addr = `{"family":"inet","local":"192.0.2.180","prefixlen":24,"scope":"global","label":"br4:alias"}`
	primary := `"addr_info":[{"family":"inet","local":"192.0.2.9"`
	for name, addresses := range map[string]string{
		"secondary":  strings.Replace(ipamAddresses, primary, `"addr_info":[`+strings.Replace(addr, "{", `{"secondary":true,`, 1)+`,{"family":"inet","local":"192.0.2.9"`, 1),
		"deprecated": strings.Replace(ipamAddresses, primary, `"addr_info":[`+strings.Replace(addr, "{", `{"deprecated":true,`, 1)+`,{"family":"inet","local":"192.0.2.9"`, 1),
		"other_link": strings.TrimSuffix(ipamAddresses, "]") + `,{"ifindex":17,"ifname":"private0","address":"02:00:00:00:00:17","addr_info":[` + addr + `]}]`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newDockerIPAMFixture(t)
			f.addresses = addresses
			input := map[string]any{"target": "br4", "family": "ipv4", "enabled": true, "pool": "192.0.2.128/25"}
			if _, err := f.DockerIPAMVersion(t.Context(), input); err == nil {
				t.Fatal("approved pool containing a local address")
			}
			if f.applies != 0 || string(f.bytes()) != privateIPAMConfig {
				t.Fatal("collision check changed the native configuration")
			}
		})
	}
}

func TestDockerIPAMRejectsSiblingAdditionalSubnet(t *testing.T) {
	f := newDockerIPAMFixture(t)
	// rc.docker emits every non-default route on an automatically configured
	// interface as an Engine subnet, including ranges with no host address.
	f.addresses = strings.TrimSuffix(f.addresses, "]") + `,{"ifindex":8,"ifname":"br8","address":"02:00:00:00:00:08","addr_info":[{"family":"inet","local":"10.8.0.2","prefixlen":24,"scope":"global"}]}]`
	f.routes4 = strings.TrimSuffix(f.routes4, "]") + `,{"dst":"10.8.0.0/24","dev":"br8","scope":"link"},{"dst":"203.0.113.0/25","dev":"br8","scope":"link"}]`
	request := map[string]any{"target": "br5", "family": "ipv4", "enabled": true, "subnet": "203.0.113.0/24"}
	if _, err := f.DockerIPAMVersion(t.Context(), request); err == nil {
		t.Fatal("manual request overlapped a different automatic Engine network's additional subnet")
	}
	if f.applies != 0 || string(f.bytes()) != privateIPAMConfig {
		t.Fatal("conflicting subnet changed native settings")
	}
	f.routes4 = strings.Replace(f.routes4, "203.0.113.0/25", "10.8.1.0/25", 1)
	if _, err := f.DockerIPAMVersion(t.Context(), request); err != nil {
		t.Fatal("distinct manual subnet rejected", err)
	}
}
