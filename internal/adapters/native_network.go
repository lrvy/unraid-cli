package adapters

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/disk"
)

type NativeNetwork struct {
	adTool           func(ctx context.Context, secret string, args ...string) (string, error)
	launchManagement func(context.Context, string) error
	dialSSH          func(context.Context, string, string) (net.Conn, error)
	approved         map[string]ApprovedPlugin
	root             string
	run              nativeTool
}

const ident = "/boot/config/ident.cfg"

func (n NativeNetwork) path(absolute string) string {
	if n.root == "" {
		return absolute
	}
	return filepath.Join(n.root, absolute)
}

var networkField = regexp.MustCompile(`^(IFNAME|BONDNAME|BRNAME|BONDING|BONDNICS|BONDING_MODE|BRIDGING|BRNICS|PROTOCOL|SYSNICS|VLANID|MTU|USE_DHCP6?|IPADDR6?|GATEWAY6?|NETMASK6?|METRIC6?|DHCP6?_KEEPRESOLV|DNS6?_SERVER[1-4])(:[0-9]+)?$`)

func (n NativeNetwork) interfacesJSON(ctx context.Context, args ...string) (List[json.RawMessage], error) {
	s, e := n.run.run(ctx, "/sbin/ip", append([]string{"-j"}, args...)...)
	var out List[json.RawMessage]
	if e == nil {
		e = json.Unmarshal([]byte(s), &out.Items)
	}
	if e == nil && out.Items == nil {
		e = errTarget
	}
	return out, e
}
func (n NativeNetwork) Interfaces(ctx context.Context) (List[json.RawMessage], error) {
	return n.interfacesJSON(ctx, "address")
}
func (n NativeNetwork) Routes(ctx context.Context) (List[json.RawMessage], error) {
	v4, e := n.interfacesJSON(ctx, "-4", "route", "show", "table", "all")
	if e != nil {
		return List[json.RawMessage]{}, e
	}
	v6, e := n.interfacesJSON(ctx, "-6", "route", "show", "table", "all")
	if e != nil {
		return List[json.RawMessage]{}, e
	}
	v4.Items = append(v4.Items, v6.Items...)
	return v4, nil
}
func (n NativeNetwork) Version(ctx context.Context, key string) (string, error) {
	if key != "host" {
		return "", errTarget
	}
	b, e := regular(n.path(ident))
	return disk.Hash(b), e
}
func (n NativeNetwork) Settings(ctx context.Context) (Fields, error) {
	b, e := regular(n.path(ident))
	if e != nil {
		return Fields{}, e
	}
	s, e := file(n.path("/var/local/emhttp/network.ini"))
	if e != nil {
		return Fields{}, e
	}
	host := parseINI(string(b))[""]
	out := Fields{map[string]string{"hostname": host["NAME"]}}
	if domain, ok := host["LOCAL_TLD"]; ok {
		out.Values["domain"] = domain
	}
	for nic, values := range parseINI(s) {
		for k, v := range values {
			if networkField.MatchString(k) {
				out.Values[strings.TrimPrefix(nic+"."+k, ".")] = v
			}
		}
	}
	resolv, e := os.ReadFile(n.path("/etc/resolv.conf"))
	if e != nil {
		return Fields{}, e
	}
	count := 0
	for line := range strings.SplitSeq(string(resolv), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		addr, e := netip.ParseAddr(fields[1])
		if e != nil {
			return Fields{}, errTarget
		}
		count++
		out.Values["resolver."+strconv.Itoa(count)] = addr.String()
	}
	return out, nil
}

var configHostname = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func (n NativeNetwork) Hostname(ctx context.Context, name string) (Reference, error) {
	if e := authorize(ctx, "network.settings.update", "host"); e != nil {
		return Reference{}, e
	}
	if !configHostname.MatchString(name) {
		return Reference{}, errTarget
	}
	return saveConfig(n.path(ident), map[string]string{"NAME": name})
}
