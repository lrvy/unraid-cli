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
	if !p.Visible(t, a) {
		return false
	}
	if t.Targets == nil || slices.Contains(t.Targets, target) {
		return true
	}
	// Container actions name targets by bare full ID. A token may spell the
	// same grant as "container:<id>"; both forms authorize that container.
	return a.Target == "container" && slices.Contains(t.Targets, "container:"+target)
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
