package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
)

// wg-quick installs routes from AllowedIPs when it brings an interface up.
// An incremental "wg set ... peer" does not. Only change the exact host
// route of the selected peer. Never replace a route via another interface.
type wgPeerRoute struct {
	prefix                    netip.Prefix
	device, family, operation string
	before                    wgFib
}
type wgFib struct {
	Dst, Dev, Gateway, Protocol, Scope, Type string
	Nexthops                                 []json.RawMessage
}

func (r wgPeerRoute) read(ctx context.Context, n NativeNetwork) (wgFib, error) {
	out, e := n.run.run(ctx, "/sbin/ip", "-j", r.family, "route", "get", "fibmatch", r.prefix.Addr().String())
	if e != nil {
		return wgFib{}, e
	}
	var rows []wgFib
	if json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 1 || len(rows[0].Nexthops) > 0 || rows[0].Dev == "" || rows[0].Type != "" && rows[0].Type != "unicast" {
		return wgFib{}, errTarget
	}
	return rows[0], nil
}
func (r wgPeerRoute) exact(f wgFib) bool {
	return f.Dst == r.prefix.String() || f.Dst == r.prefix.Addr().String()
}
func (r wgPeerRoute) owned(f wgFib) bool {
	return r.exact(f) && f.Dev == r.device && f.Gateway == "" && (f.Protocol == "" || f.Protocol == "boot") && (f.Scope == "link" || r.family == "-6" && f.Scope == "")
}
func (n NativeNetwork) wgPeerRoute(ctx context.Context, device, action, ip string) (wgPeerRoute, error) {
	p, e := netip.ParsePrefix(ip)
	if e != nil {
		return wgPeerRoute{}, e
	}
	r := wgPeerRoute{device: device, prefix: p, family: "-4"}
	if p.Addr().Is6() {
		r.family = "-6"
	}
	r.before, e = r.read(ctx, n)
	if e != nil {
		return r, e
	}
	switch action {
	case wgAddPeer:
		if r.before.Dev != device {
			if !slices.Contains([]string{"default", "0.0.0.0/0", "::/0"}, r.before.Dst) {
				return r, errTarget
			}
			r.operation = "add"
		} else if r.exact(r.before) {
			// This destination already has an independent dedicated route. Do not
			// adopt or later remove it under a peer grant.
			return r, errTarget
		}
	case wgDeletePeer:
		if r.before.Dev != device {
			return r, errTarget
		}
		if r.exact(r.before) {
			if !r.owned(r.before) {
				return r, errTarget
			}
			r.operation = "del"
		}
	default:
		return r, errTarget
	}
	return r, nil
}
func (r wgPeerRoute) command(ctx context.Context, n NativeNetwork, op string) error {
	if op == "" {
		return nil
	}
	args := []string{r.family, "route", op, r.prefix.String(), "dev", r.device, "proto", "boot"}
	if r.family == "-4" {
		args = append(args, "scope", "link")
	}
	_, e := n.run.run(ctx, "/sbin/ip", args...)
	return e
}
func (r wgPeerRoute) matchesNew(f wgFib) bool {
	switch r.operation {
	case "add":
		return r.owned(f)
	case "del":
		return !r.exact(f)
	default:
		return f.Dst == r.before.Dst && f.Dev == r.before.Dev && f.Gateway == r.before.Gateway && f.Protocol == r.before.Protocol
	}
}
func (r wgPeerRoute) restore(ctx context.Context, n NativeNetwork) error {
	if r.operation == "" {
		return nil
	}
	current, e := r.read(ctx, n)
	if e != nil {
		return e
	}
	if r.unchanged(current) {
		return nil
	}
	if !r.matchesNew(current) {
		return errors.New("WireGuard peer route changed independently")
	}
	inverse := "del"
	if r.operation == "del" {
		inverse = "add"
	}
	if e = r.command(ctx, n, inverse); e != nil {
		return e
	}
	current, e = r.read(ctx, n)
	if e != nil || !r.unchanged(current) {
		return errors.New("WireGuard peer route restoration not verified")
	}
	return nil
}

func (r wgPeerRoute) unchanged(f wgFib) bool {
	return f.Dst == r.before.Dst && f.Dev == r.before.Dev && f.Gateway == r.before.Gateway && f.Protocol == r.before.Protocol && f.Scope == r.before.Scope && f.Type == r.before.Type
}
