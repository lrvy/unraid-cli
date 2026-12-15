package policy

import (
	"slices"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
)

type Policy struct{ State config.State }

// Scope returns the targets for one visible action. Discovery and dispatch
// use nil to mean unrestricted, including when checking for sensitive actions
// that require exact targets. Resolve the legacy Cartesian product lazily.
func (p Policy) Scope(t config.Token, a catalog.Action) ([]string, bool) {
	if t.Revoked != nil || a.Effect != "read" && (p.State.Mode != config.RW || p.State.Domains[a.Domain()] == config.RO) {
		return nil, false
	}
	if t.Grants == nil && t.Groups == nil {
		return t.Targets, (t.Actions == nil || slices.Contains(t.Actions, a.ID)) && (t.Targets == nil || len(t.Targets) != 0)
	}
	grants := t.EffectiveGrants()
	i := slices.IndexFunc(grants, func(g config.Grant) bool { return g.Action == a.ID })
	if i < 0 || len(grants[i].Targets) == 0 {
		return nil, false
	}
	// Normalize an explicit wildcard only after matching this action.
	if grants[i].AllTargets() {
		return nil, true
	}
	return grants[i].Targets, true
}

func (p Policy) Visible(t config.Token, a catalog.Action) bool {
	_, ok := p.Scope(t, a)
	return ok
}

func (p Policy) Allowed(t config.Token, a catalog.Action, target string) bool {
	targets, ok := p.Scope(t, a)
	if !ok || target == "*" && targets != nil {
		return false
	}
	if targets == nil || slices.Contains(targets, target) {
		return true
	}
	// Container actions name targets by bare full ID. A token may spell the
	// same grant as "container:<id>"; both forms authorize that container.
	return a.Target == "container" && slices.Contains(targets, "container:"+target)
}

func (p Policy) Command(action, target string, argv []string) bool {
	var rules [][]string
	switch action {
	case "system.exec.host":
		if target != "host" {
			return false
		}
		rules = p.State.Allowlist
	case "docker.container.exec":
		rules = p.State.ContainerAllowlist[target]
	default:
		return false
	}
	for _, rule := range rules {
		if slices.Equal(rule, argv) {
			return true
		}
	}
	return false
}

// The catalog advertises in-container execution only if the caller can select
// a container for which the local administrator actually approved a command.
func (p Policy) HasContainerCommand(t config.Token, a catalog.Action) bool {
	for id, rules := range p.State.ContainerAllowlist {
		if len(rules) != 0 && p.Allowed(t, a, id) {
			return true
		}
	}
	return false
}
