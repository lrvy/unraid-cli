package catalog

import (
	"maps"
	"slices"
	"testing"
)

func TestPermissionGroupsCoverCatalog(t *testing.T) {
	actions := map[string]Action{}
	for _, a := range Actions {
		if _, duplicate := actions[a.ID]; duplicate {
			t.Fatalf("duplicate catalog action %q", a.ID)
		}
		actions[a.ID] = a
	}
	groups := PermissionGroups()
	direct := map[string]int{}
	seen := map[string]bool{}
	for _, g := range groups {
		if g.Title == "" || g.ID != g.Domain+":"+g.Effect || seen[g.ID] {
			t.Fatalf("invalid or duplicate group: %+v", g)
		}
		seen[g.ID] = true
		members := map[string]bool{}
		for _, id := range g.Actions {
			if _, ok := actions[id]; !ok || members[id] {
				t.Fatalf("unknown or duplicate action %q in %s", id, g.ID)
			}
			members[id] = true
		}
		for id, a := range actions {
			effect := a.Effect
			if effect == "external" {
				effect = "write"
			}
			own := g.Domain == a.Domain() && g.Effect == effect
			implied := effect == "read" && (g.ID == "*:read" || g.ID == a.Domain()+":write")
			if members[id] != (own || implied) {
				t.Errorf("%s membership of %s (%s) = %v", g.ID, id, a.Effect, members[id])
			}
			if own && members[id] {
				direct[id]++
			}
		}
	}
	if !seen["*:read"] {
		t.Error("missing all-domain read group")
	}
	for id, a := range actions {
		if !seen[a.Domain()+":read"] || !seen[a.Domain()+":write"] || direct[id] != 1 {
			t.Errorf("%s (%s) has %d direct groups or a missing domain tier", id, a.Effect, direct[id])
		}
	}
	t.Logf("%d actions, %d groups", len(actions), len(groups))
}

func TestExpandGroups(t *testing.T) {
	edit, err := ExpandGroups([]string{"docker:write"})
	if err != nil || !slices.Contains(edit, "docker.inspect.get") || !slices.Contains(edit, "docker.lifecycle.stop") || slices.Contains(edit, "docker.container.exec") {
		t.Fatal("unexpected Docker write tier", edit, err)
	}
	union, err := ExpandGroups([]string{"docker:read", "docker:write", "docker:write"})
	if err != nil || !slices.Equal(union, edit) {
		t.Fatal("redundant groups changed the expansion", union, err)
	}
	for _, unknown := range []string{"", "nope:write", "*:write", "docker:all", "docker:write:read"} {
		if ids, err := ExpandGroups([]string{"docker:read", unknown}); err == nil || len(ids) > 0 {
			t.Errorf("unknown group %q gave %v, %v", unknown, ids, err)
		}
	}
}

func TestTokenTemplates(t *testing.T) {
	presets := map[string][]string{}
	for _, template := range TokenTemplates() {
		ids, err := ExpandGroups(template.Groups)
		if err != nil || len(ids) == 0 || template.Title == "" || template.Description == "" || presets[template.ID] != nil {
			t.Fatalf("bad preset %+v: %v", template, err)
		}
		presets[template.ID] = ids
	}
	if !slices.Equal(slices.Sorted(maps.Keys(presets)), []string{"admin", "automation", "docker", "read-only", "storage"}) {
		t.Fatal("unexpected template set")
	}
	for _, a := range Actions {
		if !slices.Contains(presets["admin"], a.ID) ||
			slices.Contains(presets["automation"], a.ID) != (a.Effect != "exec") ||
			slices.Contains(presets["read-only"], a.ID) != (a.Effect == "read") {
			t.Errorf("incorrect preset membership for %s (%s)", a.ID, a.Effect)
		}
	}
}
