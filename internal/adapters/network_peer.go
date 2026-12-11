package adapters

import (
	"context"
	"encoding/json"
	"net/netip"
)

type networkPeerKey struct{}

// WithNetworkPeer binds network mutations to the active transport peer.
// Forwarded headers and caller-supplied addresses are never eligible.
func WithNetworkPeer(ctx context.Context, remote string) context.Context {
	p, e := netip.ParseAddrPort(remote)
	if e != nil {
		return ctx
	}
	return context.WithValue(ctx, networkPeerKey{}, p.Addr().Unmap())
}
func (n NativeNetwork) peerDevice(ctx context.Context) (string, error) {
	peer, ok := ctx.Value(networkPeerKey{}).(netip.Addr)
	if !ok || !peer.IsValid() {
		return "", errTarget
	}
	if peer.IsLoopback() {
		return "lo", nil
	}
	s, e := n.run.run(ctx, "/sbin/ip", "-j", "route", "get", peer.String())
	if e != nil {
		return "", e
	}
	var rows []struct {
		Dev string `json:"dev"`
	}
	if json.Unmarshal([]byte(s), &rows) != nil || len(rows) != 1 || rows[0].Dev == "" {
		return "", errTarget
	}
	return rows[0].Dev, nil
}
