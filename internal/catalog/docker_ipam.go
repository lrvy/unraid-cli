package catalog

import (
	"net/netip"
	"strconv"
	"strings"
)

const DockerIPAMUpdate = "docker.settings.ipam.update"

var dockerIPAMInterface = pattern(`^(br|bond|eth|wlan)(0|[1-9][0-9]*)(\.[1-9][0-9]{0,3})?$`)

func dockerIPAMFields() map[string]Schema {
	return map[string]Schema{
		"target": dockerIPAMInterface, "family": pattern(`^(ipv4|ipv6)$`), "enabled": Bool,
		"subnet": Str, "gateway": Str, "pool": Str,
	}
}

// ValidDockerIPAMInterface accepts DockerMan's stock interface names and
// ordinary VLAN IDs. Linux reserves the final IFNAMSIZ byte for the NUL.
func ValidDockerIPAMInterface(name string) bool {
	if len(name) > 15 || !dockerIPAMInterface.Valid(name) {
		return false
	}
	_, vlan, found := strings.Cut(name, ".")
	if !found {
		return true
	}
	id, err := strconv.Atoi(vlan)
	return err == nil && id <= 4094
}

// Docker IPAM addresses an ordinary unicast network on the selected link.
// Do not let a broad prefix enclose a local, reserved or multicast block.
var dockerIPAMReserved = [...]netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::ffff:0:0/96"), netip.MustParsePrefix("fe80::/10"), netip.MustParsePrefix("ff00::/8"),
}

func dockerIPAMPrefix(family, raw string) (netip.Prefix, bool) {
	p, err := netip.ParsePrefix(raw)
	if err != nil || p != p.Masked() || p.String() != raw || p.Addr().Is4() != (family == "ipv4") ||
		p.Addr().Is4In6() || !p.Addr().IsGlobalUnicast() || p.Bits() > p.Addr().BitLen()-2 {
		return netip.Prefix{}, false
	}
	for _, special := range dockerIPAMReserved {
		if p.Overlaps(special) {
			return netip.Prefix{}, false
		}
	}
	return p, true
}

func validDockerIPAMFields(family, subnet, gateway, pool string) bool {
	if family != "ipv4" && family != "ipv6" {
		return false
	}
	var network, addresses netip.Prefix
	var ok bool
	if subnet != "" {
		if network, ok = dockerIPAMPrefix(family, subnet); !ok {
			return false
		}
	}
	if pool != "" {
		if family != "ipv4" {
			return false // rc.docker consumes --ip-range only for IPv4.
		}
		if addresses, ok = dockerIPAMPrefix(family, pool); !ok || network.IsValid() &&
			(addresses.Bits() <= network.Bits() || !network.Contains(addresses.Addr())) {
			return false
		}
	}
	if gateway == "" {
		return true
	}
	g, err := netip.ParseAddr(gateway)
	if err != nil || g.String() != gateway || g.Is4In6() || g.Zone() != "" ||
		g.Is4() != (family == "ipv4") || !g.IsGlobalUnicast() || addresses.Contains(g) {
		return false
	}
	for _, special := range dockerIPAMReserved {
		if special.Contains(g) {
			return false
		}
	}
	if !network.IsValid() {
		return true // The adapter checks the selected link's discovered subnet.
	}
	if g.Is4() {
		return ValidDockerBridgeSubnet(subnet, gateway)
	}
	return network.Contains(g) && g != network.Addr()
}

// ValidDockerIPAM validates the complete address geometry after native link
// discovery supplies any omitted subnet. The gateway and pool are optional.
func ValidDockerIPAM(family, subnet, gateway, pool string) bool {
	return subnet != "" && validDockerIPAMFields(family, subnet, gateway, pool)
}

func validDockerIPAMEdit(m M) bool {
	if !ValidDockerIPAMInterface(m["target"].(string)) {
		return false
	}
	if !m["enabled"].(bool) {
		return len(m) == 3
	}
	family := m["family"].(string)
	if _, hasPool := m["pool"]; hasPool && family == "ipv6" {
		return false
	}
	subnet, hasSubnet := m["subnet"].(string)
	if hasSubnet && subnet == "" {
		return false
	}
	gateway, _ := m["gateway"].(string)
	pool, _ := m["pool"].(string)
	return validDockerIPAMFields(family, subnet, gateway, pool)
}
