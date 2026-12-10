package policy

import (
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
	"slices"
)

type Policy struct{ State config.State }

func (p Policy) Visible(t config.Token, a catalog.Action) bool {
	return t.Revoked == nil && (t.Actions == nil || slices.Contains(t.Actions, a.ID)) && (t.Targets == nil || len(t.Targets) > 0) && (a.Effect == "read" || p.State.Mode == config.RW && p.State.Domains[a.Domain()] != config.RO)
}
func (p Policy) Allowed(t config.Token, a catalog.Action, target string) bool {
	if target == "*" && t.Targets != nil {
		return false
	}
	return p.Visible(t, a) && (t.Targets == nil || slices.Contains(t.Targets, target))
}
func (p Policy) Command(argv []string) bool {
	for _, rule := range p.State.Allowlist {
		if slices.Equal(rule, argv) {
			return true
		}
	}
	return false
}
