package catalog

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// PermissionGroup describes a selectable set of actions, including implied reads.
type PermissionGroup struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Domain  string   `json:"domain"`
	Effect  string   `json:"effect"`
	Actions []string `json:"actions"`
}

// Keep one direct membership per action. External effects (sending a
// notification) are writes. Exec is subject to the same policy ceiling but
// always needs its own opt-in, even for non-shell jobs such as image pulls.
var permissionTiers = func() map[string]map[string][]string {
	domains := make(map[string]map[string][]string)
	for _, a := range Actions {
		domain, effect := a.Domain(), a.Effect
		if domains[domain] == nil {
			domains[domain] = map[string][]string{"read": {}, "write": {}}
		}
		if effect == "external" {
			effect = "write"
		}
		domains[domain][effect] = append(domains[domain][effect], a.ID)
	}
	return domains
}()

// ExpandGroups returns a stable union. Write includes Read in the same
// domain; Exec is independent and never implied by another tier.
func ExpandGroups(ids []string) ([]string, error) {
	var actions []string
	for _, id := range ids {
		if id == "*:read" {
			for _, tiers := range permissionTiers {
				actions = append(actions, tiers["read"]...)
			}
			continue
		}
		domain, effect, _ := strings.Cut(id, ":")
		members, ok := permissionTiers[domain][effect]
		if !ok {
			return nil, fmt.Errorf("unknown permission group %q", id)
		}
		actions = append(actions, members...)
		if effect == "write" {
			actions = append(actions, permissionTiers[domain]["read"]...)
		}
	}
	slices.Sort(actions)
	return slices.Compact(actions), nil
}

// PermissionGroups returns fresh picker entries ordered by domain, then tier.
func PermissionGroups() []PermissionGroup {
	var groups []PermissionGroup
	add := func(domain, effect, title string) {
		id := domain + ":" + effect
		actions, err := ExpandGroups([]string{id})
		if err != nil {
			panic(err) // Internal group definitions must agree with the catalog.
		}
		groups = append(groups, PermissionGroup{id, title, domain, effect, actions})
	}
	add("*", "read", "All domains — read")
	for _, domain := range slices.Sorted(maps.Keys(permissionTiers)) {
		title := strings.ToUpper(domain[:1]) + domain[1:]
		if domain == "vm" {
			title = "Virtual machines"
		}
		add(domain, "read", title+" — read")
		add(domain, "write", title+" — read & write")
		if len(permissionTiers[domain]["exec"]) > 0 {
			add(domain, "exec", title+" — execute")
		}
	}
	return groups
}

// TokenTemplate is a named preset of permission groups, not a separate grant.
type TokenTemplate struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Groups      []string `json:"groups"`
}

func TokenTemplates() []TokenTemplate {
	var writes, all []string
	for _, g := range PermissionGroups() {
		all = append(all, g.ID)
		if g.Effect == "write" {
			writes = append(writes, g.ID)
		}
	}
	return []TokenTemplate{
		{"read-only", "Monitoring (read only)", "Read all domains without changing anything.", []string{"*:read"}},
		{"docker", "Docker management", "Read and manage containers without Exec actions such as image pulls.", []string{"docker:write"}},
		{"storage", "Storage & array maintenance", "Read and manage storage and shares without Exec jobs.", []string{"storage:write", "shares:write"}},
		{"automation", "Full automation (no exec)", "Read and write every domain, excluding Exec actions.", writes},
		{"admin", "Full administrator (includes exec)", "All groups, including privileged Exec actions. Local policy and command allowlists still apply.", all},
	}
}
