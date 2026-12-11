package server

import "net/netip"

// A remote route change must not redirect the very client needed to confirm
// it. Use the authenticated transport peer, never caller-controlled headers.
func networkRoutePeerAllowed(id string, input M, remote string) bool {
	if id == "network.wireguard.peer.delete" || id == "network.wireguard.peer.add" {
		prefix, e := netip.ParsePrefix(input["allowed_ip"].(string))
		peer, pErr := netip.ParseAddrPort(remote)
		return e == nil && pErr == nil && !prefix.Contains(peer.Addr().Unmap().WithZone(""))
	}
	if id != "network.routing_rule.add" && id != "network.routing_rule.delete" {
		return true
	}
	prefix, err := netip.ParsePrefix(input["target"].(string))
	peer, pErr := netip.ParseAddrPort(remote)
	// Default routes require a native lookup of the actual peer's path.
	return err == nil && pErr == nil && (prefix.Bits() == 0 || !prefix.Contains(peer.Addr().Unmap().WithZone("")))
}
