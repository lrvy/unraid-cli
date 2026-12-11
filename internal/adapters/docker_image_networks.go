package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// Only user choices and immutable network identities belong in the approved
// snapshot. Endpoint IDs, allocated addresses and DNSNames change on start.
type imageNetworks struct {
	Primary   string
	Endpoints map[string]imageEndpoint
}

type imageEndpoint struct {
	NetworkID, IPv4Address, MacAddress string
	Aliases                            []string
	GwPriority                         int
	IPv6Address                        string       `json:",omitempty"`
	IPv6Subnet                         netip.Prefix `json:",omitzero"`
	DualStackIPv4Subnet                netip.Prefix `json:",omitzero"`
}

func (n *imageNetworks) createConfig() any {
	configs := make(map[string]any, len(n.Endpoints))
	for name, ep := range n.Endpoints {
		config := map[string]any{"NetworkID": ep.NetworkID, "GwPriority": ep.GwPriority}
		if len(ep.Aliases) != 0 {
			config["Aliases"] = ep.Aliases
		}
		if ep.IPv4Address != "" || ep.IPv6Address != "" {
			ipam := map[string]string{}
			if ep.IPv4Address != "" {
				ipam["IPv4Address"] = ep.IPv4Address
			}
			if ep.IPv6Address != "" {
				ipam["IPv6Address"] = ep.IPv6Address
			}
			config["IPAMConfig"] = ipam
		}
		if ep.MacAddress != "" {
			config["MacAddress"] = ep.MacAddress
		}
		configs[name] = config
	}
	return map[string]any{"EndpointsConfig": configs}
}

func (n *imageNetworks) matches(other *imageNetworks) bool { return reflect.DeepEqual(n, other) }

func (ep imageEndpoint) static() bool {
	return ep.IPv4Address != "" || ep.IPv6Address != "" || ep.MacAddress != ""
}

func (n *imageNetworks) hasStatic() bool {
	for _, ep := range n.Endpoints {
		if ep.static() {
			return true
		}
	}
	return false
}

// Moby docker-v29.8.2 api/types/network/endpoint.go and
// daemon/network/settings.go. The latter embeds the API struct inline in
// config.v2.json, alongside the requested MAC and IPAM provenance.
type imageEndpointState struct {
	NetworkID, EndpointID, Gateway, IPAddress, MacAddress string
	IPv6Gateway, GlobalIPv6Address                        string
	IPPrefixLen, GlobalIPv6PrefixLen, GwPriority          int
	Aliases, Links, DNSNames                              []string
	DriverOpts                                            map[string]string
	IPAMConfig                                            *struct {
		IPv4Address, IPv6Address string
		LinkLocalIPs             []string
	}
}

type imageEndpointRecord struct {
	imageEndpointState
	DesiredMacAddress *string
	IPAMOperational   *bool
}

func (d *Docker) imageNetworkGET(ctx context.Context, path string, dest any) error {
	r, err := d.engine(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(dest)
}

func (d *Docker) imageNetworkRecords(ctx context.Context, id string) (map[string]json.RawMessage, error) {
	var info struct{ DockerRootDir string }
	if !fullContainerID.MatchString(id) {
		return nil, errTarget
	}
	if err := d.imageNetworkGET(ctx, "/info", &info); err != nil {
		return nil, err
	}
	root := info.DockerRootDir
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" {
		return nil, errTarget
	}
	// Moby daemon/container/container.go toDisk atomically encodes this file.
	// dockerFile bounds the read and rejects symlinks and nonregular files.
	b, exists, err := dockerFile(d.localPath(filepath.Join(root, "containers", id, "config.v2.json")))
	if err != nil || !exists {
		return nil, errTarget
	}
	var saved struct {
		ID              string
		NetworkSettings struct{ Networks map[string]json.RawMessage }
	}
	if json.Unmarshal(b, &saved) != nil || saved.ID != id || len(saved.NetworkSettings.Networks) == 0 {
		return nil, errTarget
	}
	return saved.NetworkSettings.Networks, nil
}

func (d *Docker) imageBridge(ctx context.Context, name, expectedID string) (engineNetwork, error) {
	var nw engineNetwork
	if name != "bridge" && (!dockerNetworkName(name) || name == "default") {
		return nw, errTarget
	}
	if err := d.imageNetworkGET(ctx, "/networks/"+name, &nw); err != nil {
		return nw, err
	}
	if nw.Name != name || !fullContainerID.MatchString(nw.ID) || (expectedID != "" && nw.ID != expectedID) ||
		nw.Driver != "bridge" || nw.Scope != "local" || nw.Ingress || nw.ConfigOnly || nw.IPAM.Driver != "default" {
		return nw, errTarget
	}
	return nw, nil
}

// Reject unknown endpoint settings: a newer daemon could add a configurable
// field that would otherwise be lost when creating the replacement.
func decodeImageEndpoint(raw json.RawMessage, target any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return errTarget
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(target) != nil {
		return errTarget
	}
	return nil
}

func (d *Docker) imageNetworkSnapshot(ctx context.Context, c deployedContainer) (*imageNetworks, error) {
	var mode string
	var links []string
	if json.Unmarshal(c.HostConfig["NetworkMode"], &mode) != nil || len(c.NetworkSettings.Networks) == 0 {
		return nil, errTarget
	}
	if raw := c.HostConfig["Links"]; len(raw) != 0 && (json.Unmarshal(raw, &links) != nil || len(links) != 0) {
		return nil, errTarget
	}
	switch c.State.Status {
	case "running", "created", "exited":
	default:
		return nil, errTarget
	}
	records, err := d.imageNetworkRecords(ctx, c.ID)
	if err != nil || len(records) != len(c.NetworkSettings.Networks) {
		return nil, errTarget
	}
	result := &imageNetworks{Endpoints: make(map[string]imageEndpoint, len(records))}
	seenIDs := make(map[string]bool, len(records))
	for name, raw := range c.NetworkSettings.Networks {
		var live imageEndpointState
		var saved imageEndpointRecord
		if decodeImageEndpoint(raw, &live) != nil || decodeImageEndpoint(records[name], &saved) != nil ||
			saved.DesiredMacAddress == nil || saved.IPAMOperational == nil || *saved.IPAMOperational ||
			len(live.DriverOpts) != 0 || len(saved.DriverOpts) != 0 || len(live.Links) != 0 || len(saved.Links) != 0 ||
			live.NetworkID != saved.NetworkID || live.GwPriority != saved.GwPriority ||
			!slices.Equal(live.Aliases, saved.Aliases) || !reflect.DeepEqual(live.IPAMConfig, saved.IPAMConfig) {
			return nil, errTarget
		}
		if c.State.Status == "running" && (!fullContainerID.MatchString(live.EndpointID) || !fullContainerID.MatchString(live.NetworkID)) {
			return nil, errTarget
		}
		if c.State.Status != "running" && live.EndpointID != "" {
			return nil, errTarget
		}
		nw, err := d.imageBridge(ctx, name, live.NetworkID)
		if err != nil {
			return nil, err
		}
		if seenIDs[nw.ID] {
			return nil, errTarget
		}
		seenIDs[nw.ID] = true
		if mode == name || mode == nw.ID || (mode == "default" && name == "bridge") {
			result.Primary = name
		}
		ep := imageEndpoint{NetworkID: nw.ID, Aliases: slices.Clone(live.Aliases), GwPriority: live.GwPriority, MacAddress: *saved.DesiredMacAddress}
		if len(ep.Aliases) == 0 {
			ep.Aliases = nil
		}
		if cfg := live.IPAMConfig; cfg != nil {
			if len(cfg.LinkLocalIPs) != 0 {
				return nil, errTarget
			}
			ep.IPv4Address, ep.IPv6Address = cfg.IPv4Address, cfg.IPv6Address
		}
		if name == "bridge" && (len(ep.Aliases) != 0 || ep.IPv4Address != "" || ep.IPv6Address != "") {
			return nil, errTarget
		}
		if nw.EnableIPv6 {
			_, ep.IPv6Subnet, _ = imageAddressPool(nw, true)
			var valid bool
			_, ep.DualStackIPv4Subnet, valid = imageAddressPool(nw, false)
			// Engines predating EnableIPv4 always enabled IPv4. A missing IPv4
			// pool describes an IPv6-only bridge only when explicitly disabled.
			ipv4Enabled := nw.EnableIPv4 == nil || *nw.EnableIPv4
			if !valid || ep.DualStackIPv4Subnet.IsValid() != ipv4Enabled || !ep.IPv6Subnet.IsValid() ||
				!ep.IPv6Subnet.Addr().IsGlobalUnicast() || !imageIPv6SysctlsAllow(c.HostConfig["Sysctls"]) {
				return nil, errTarget
			}
		}
		if ep.IPv6Address != "" {
			ip, err := netip.ParseAddr(ep.IPv6Address)
			if err != nil || !nw.EnableIPv6 || !imageStaticIP(nw, ip, true) {
				return nil, errTarget
			}
			ep.IPv6Address = ip.String()
		}
		if ep.IPv4Address != "" {
			ip, err := netip.ParseAddr(ep.IPv4Address)
			if err != nil || !imageStaticIP(nw, ip, false) {
				return nil, errTarget
			}
		}
		if ep.MacAddress != "" && !imageEthernetAddress(ep.MacAddress) {
			return nil, errTarget
		}
		if c.State.Status == "running" {
			if (ep.MacAddress != "" && ep.MacAddress != live.MacAddress) || (ep.IPv4Address != "" && ep.IPv4Address != live.IPAddress) {
				return nil, errTarget
			}
			v6, err := imageRunningIP(ep.IPv6Subnet, live.GlobalIPv6Address, live.GlobalIPv6PrefixLen, ep.IPv6Address)
			if err != nil {
				return nil, err
			}
			var v4 netip.Prefix
			if ep.IPv6Subnet.IsValid() {
				if !ep.DualStackIPv4Subnet.IsValid() && live.Gateway != "" {
					return nil, errTarget
				}
				v4, err = imageRunningIP(ep.DualStackIPv4Subnet, live.IPAddress, live.IPPrefixLen, ep.IPv4Address)
				if err != nil {
					return nil, err
				}
			}
			if err := imageActiveEndpoints(nw, ep, c.ID, live.EndpointID, v4, v6); err != nil {
				return nil, err
			}
		}
		result.Endpoints[name] = ep
	}
	if result.Primary == "" {
		return nil, errTarget
	}
	return result, nil
}

func imageEthernetAddress(addr string) bool {
	mac, err := net.ParseMAC(addr)
	return err == nil && len(mac) == 6 && mac.String() == addr && mac[0]&1 == 0 && addr != "00:00:00:00:00:00"
}

// Select one local bridge pool for the requested address family. Docker can
// return its IPv4 and IPv6 pools in either order. A valid configuration with
// no pool of this family returns index -1 and a zero prefix.
func imageAddressPool(nw engineNetwork, ipv6 bool) (int, netip.Prefix, bool) {
	index := -1
	var pool netip.Prefix
	for i, cfg := range nw.IPAM.Config {
		p, err := netip.ParsePrefix(cfg.Subnet)
		if err != nil || p.Addr().Is4In6() || p != p.Masked() {
			return -1, netip.Prefix{}, false
		}
		if p.Addr().Is6() != ipv6 {
			continue
		}
		if index >= 0 {
			return -1, netip.Prefix{}, false
		}
		index, pool = i, p
	}
	return index, pool, true
}

func imageStaticIP(nw engineNetwork, ip netip.Addr, ipv6 bool) bool {
	if ip.Is6() != ipv6 || ip.Is4In6() || ip.Zone() != "" || !ip.IsGlobalUnicast() {
		return false
	}
	i, subnet, _ := imageAddressPool(nw, ipv6)
	if i < 0 || !subnet.Contains(ip) || subnet.Addr() == ip {
		return false
	}
	// Only IPv4 reserves the last address as broadcast.
	if ip.Is4() && !subnet.Contains(ip.Next()) {
		return false
	}
	cfg := nw.IPAM.Config[i]
	if cfg.Gateway != "" {
		if gw, err := netip.ParseAddr(cfg.Gateway); err != nil || gw == ip {
			return false
		}
	}
	for _, aux := range cfg.AuxiliaryAddresses {
		if reserved, err := netip.ParseAddr(aux); err != nil || reserved == ip {
			return false
		}
	}
	return true
}

// In particular a stopped container cannot demonstrate whether its interface
// would receive an IPv6 address when netns sysctls disable IPv6.
func imageIPv6SysctlsAllow(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	var values map[string]string
	if json.Unmarshal(raw, &values) != nil {
		return false
	}
	for key, value := range values {
		if strings.HasPrefix(key, "net.ipv6.conf.") && strings.HasSuffix(key, ".disable_ipv6") && value != "0" {
			return false
		}
	}
	return true
}

// Dynamic addresses belong to the live sandbox. Compare the two active Engine
// views for the same endpoint, without pinning a lease in the create request.
func imageRunningIP(subnet netip.Prefix, value string, bits int, fixed string) (netip.Prefix, error) {
	if !subnet.IsValid() {
		if value != "" || bits != 0 {
			return netip.Prefix{}, errTarget
		}
		return netip.Prefix{}, nil
	}
	ip, err := netip.ParseAddr(value)
	if err != nil || ip.Is4In6() || ip.Zone() != "" || !ip.IsGlobalUnicast() ||
		!subnet.Contains(ip) || bits != subnet.Bits() || (fixed != "" && fixed != ip.String()) {
		return netip.Prefix{}, errTarget
	}
	return netip.PrefixFrom(ip, bits), nil
}

// Network inspect includes every active endpoint on a local bridge. The owner
// must have the captured endpoint ID. For a fixed address, every other member
// must have a readable address of that family and must differ from the owner.
func imageActiveEndpoints(nw engineNetwork, ep imageEndpoint, owner, endpointID string, active4, active6 netip.Prefix) error {
	if nw.Containers == nil {
		return errTarget
	}
	found := false
	for id, raw := range nw.Containers {
		var member struct {
			EndpointID, MacAddress   string
			IPv4Address, IPv6Address *string
		}
		if json.Unmarshal(raw, &member) != nil || !fullContainerID.MatchString(member.EndpointID) {
			return errTarget
		}
		mine := id == owner && owner != ""
		if mine {
			if member.EndpointID != endpointID {
				return errTarget
			}
			found = true
		}
		if ep.IPv6Subnet.IsValid() && !ep.DualStackIPv4Subnet.IsValid() && (member.IPv4Address == nil || *member.IPv4Address != "") {
			return errTarget
		}
		if (ep.IPv4Address != "" || active4.IsValid()) && !imageMemberIP(member.IPv4Address, mine, active4, ep.IPv4Address, false) {
			return errTarget
		}
		if (ep.IPv6Address != "" || active6.IsValid()) && !imageMemberIP(member.IPv6Address, mine, active6, ep.IPv6Address, true) {
			return errTarget
		}
		if ep.MacAddress != "" && (!imageEthernetAddress(member.MacAddress) || (member.MacAddress == ep.MacAddress) != mine) {
			return errTarget
		}
	}
	if owner != "" && !found {
		return errTarget
	}
	return nil
}

func imageMemberIP(text *string, mine bool, active netip.Prefix, fixed string, ipv6 bool) bool {
	if text == nil {
		return false
	}
	if *text == "" {
		// A sibling can explicitly disable IPv6 on a dual-stack bridge.
		return ipv6 && !mine
	}
	p, err := netip.ParsePrefix(*text)
	if err != nil || p.Addr().Is6() != ipv6 || p.Addr().Is4In6() || !p.Addr().IsGlobalUnicast() {
		return false
	}
	if mine {
		if active.IsValid() {
			return p == active
		}
		// The existing IPv4-only path compares the owner's configured address.
		return fixed != "" && p.Addr().String() == fixed
	}
	return p.Addr() != active.Addr() && p.Addr().String() != fixed
}

// Called after the previous owner's stop and before starting the replacement
// (or the original during rollback). Docker may allow duplicate manual MACs.
func (d *Docker) imageStaticAvailable(ctx context.Context, n *imageNetworks) error {
	for name, ep := range n.Endpoints {
		if !ep.static() {
			continue
		}
		nw, err := d.imageBridge(ctx, name, ep.NetworkID)
		if err != nil {
			return err
		}
		if err := imageActiveEndpoints(nw, ep, "", "", netip.Prefix{}, netip.Prefix{}); err != nil {
			return err
		}
	}
	return nil
}
