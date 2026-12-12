package server

import "github.com/lrvy/unraid-cli/internal/adapters"

// Check all variable references together. Preflight only inspects them. The
// approved dispatch consumes the entire set after owner, scope and TTL checks.
func (s *Server) templateCredentials(op operation, consume bool) (map[string]string, error) {
	rows, _ := op.input["config"].([]any)
	secrets := map[string]string{}
	s.vault.mu.Lock()
	defer s.vault.mu.Unlock()
	now := s.Now()
	for _, item := range rows {
		ref, ok := item.(M)["credential_ref"].(string)
		if !ok {
			continue
		}
		c, found := s.vault.items[ref]
		if !found || c.owner != op.sub.ID || c.action != op.a.ID || c.target != op.targets[0] || !now.Before(c.expires) {
			return nil, adapters.ErrNotApplied
		}
		secrets[ref] = c.secret
	}
	if consume {
		for ref := range secrets {
			delete(s.vault.items, ref)
		}
	}
	return secrets, nil
}
