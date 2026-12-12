package catalog

import "testing"

func TestHostInventoryActions(t *testing.T) {
	for _, id := range []string{"storage.disk.list", "storage.usage.list", "system.resources.get", "vm.vm.list", "shares.share.list", "software.plugin.list"} {
		var a Action
		found := false
		for _, cand := range Actions {
			if cand.ID == id {
				a, found = cand, true
				break
			}
		}
		if !found {
			t.Fatalf("%s not found", id)
		}
		if a.Effect != "read" {
			t.Fatalf("%s effect = %q, want read", id, a.Effect)
		}
		if a.Target != "host" {
			t.Fatalf("%s target kind = %q, want host", id, a.Target)
		}
		for _, in := range []M{{}, {"target": "host"}} {
			got, err := a.Targets(in)
			if err != nil {
				t.Fatalf("%s Targets(%v): %v", id, in, err)
			}
			if len(got) != 1 || got[0] != "host" {
				t.Fatalf("%s Targets(%v) = %v, want [host]", id, in, got)
			}
		}
	}
}
