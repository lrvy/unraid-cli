package server

import (
	"context"
	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
)

func isSSOSubject(id string) bool { return id == catalog.SSOAllow || id == catalog.SSORevoke }
func (s *Server) ssoProviders(ctx context.Context, op operation) (any, error) {
	g, e := s.identityGraph(ctx, op)
	if e != nil {
		return nil, e
	}
	id, _ := op.input["target"].(string)
	return g.SSOProviders(ctx, id)
}
func (s *Server) ssoVersion(ctx context.Context, op operation, key string) (string, error) {
	if key != op.targets[0] {
		return "sso-scope:" + key, nil
	}
	g, e := s.identityGraph(ctx, op)
	if e != nil {
		return "", e
	}
	if catalog.SSOProviderWrite(op.a.ID) {
		return g.SSOProviderVersion(ctx, op.a, op.input)
	}
	return g.SSOVersion(ctx)
}
func (s *Server) ssoChange(ctx context.Context, op operation) (adapters.Reference, error) {
	g, e := s.identityGraph(ctx, op)
	if e != nil {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	secret := ""
	if ref, ok := op.input["credential_ref"].(string); ok {
		var found bool
		secret, found = s.vault.take(ref, op.sub.ID, op.a.ID, op.targets[0], s.Now())
		if !found {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
	}
	return g.SSOChange(ctx, op.a, op.input, secret)
}
