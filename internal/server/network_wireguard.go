package server

import (
	"context"
	"github.com/lrvy/unraid-cli/internal/adapters"
)

func (s *Server) changeWireGuard(ctx context.Context, op operation, id string) (adapters.Reference, error) {
	var w adapters.WireGuardChange
	w.Address, _ = op.input["address"].(string)
	w.PublicKey, _ = op.input["public_key"].(string)
	w.AllowedIP, _ = op.input["allowed_ip"].(string)
	w.Confirm, _ = op.input["confirm"].(bool)
	if p, ok := op.input["listen_port"].(float64); ok {
		w.ListenPort = int(p)
	}
	if ref, ok := op.input["credential_ref"].(string); ok {
		secret, found := s.vault.take(ref, op.sub.ID, op.a.ID, op.targets[0], s.Now())
		if !found {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		if op.a.ID == "network.wireguard.tunnel.import" {
			w.Config = secret
		} else {
			w.PrivateKey = secret
		}
	}
	return s.Network.ChangeWireGuard(ctx, op.a.ID, id, w)
}
