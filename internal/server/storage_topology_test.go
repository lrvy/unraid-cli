package server

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func init() {
	groups := []struct {
		action, target  string
		fields          M
		members         []string
		observed, value string
	}{
		{"storage.array.maintenance_mode.start", "", M{}, []string{"a", "b"}, "start_mode", "Maintenance"},
		{"storage.array.new_config", "", M{"preserve_array": true, "preserve_pools": false}, []string{"a", "b"}, "md_state", "NEW_ARRAY"},
		{"storage.disk.slot.assign", "a", M{"slot": "disk3"}, []string{"a"}, "assigned_id", "a"},
		{"storage.disk.slot.unassign", "a", M{"slot": "disk1"}, []string{"a"}, "assigned_id", ""},
		{"storage.disk.format", "a", M{}, []string{"a", "b", "parity"}, "fs_state", "Mounted"},
		{"storage.disk.clear", "a", M{}, []string{"a", "parity"}, "state", "running"},
		{"storage.disk.rebuild.start", "a", M{}, []string{"a", "b", "parity"}, "state", "running"},
		{"storage.disk.rebuild.cancel", "a", M{}, []string{"a", "b", "parity"}, "state", "inactive"},
		{"storage.disk.wipe", "a", M{}, []string{"a"}, "signatures", "0"},
		{"storage.pool.create", "cache", M{"slots": 2}, []string{}, "pool", "cache"},
		{"storage.pool.remove", "cache", M{}, []string{}, "pool", "cache"},
		{"storage.pool.erase", "cache", M{}, []string{"a", "b"}, "signatures", "0"},
		{"storage.pool.disk.assign", "cache", M{"slot": 2, "disk": "b"}, []string{"a", "b"}, "assigned_id", "b"},
		{"storage.pool.disk.unassign", "cache", M{"slot": 2, "disk": "b"}, []string{"a", "b"}, "assigned_id", ""},
	}
	for _, c := range groups {
		domainWorkflowTests[c.action] = func(t *testing.T) {
			f := setupDomains(t)
			in := maps.Clone(c.fields)
			in["confirm"] = true
			members := make([]any, 0, len(c.members))
			for _, id := range c.members {
				members = append(members, id)
			}
			in["members"] = members
			if c.target != "" {
				in["target"] = c.target
			}
			if _, ok := in["slot"].(int); ok {
				in["slot"] = float64(in["slot"].(int))
			}
			if _, ok := in["slots"].(int); ok {
				in["slots"] = float64(in["slots"].(int))
			}
			f.model.TopologyMembers[c.action] = slices.Clone(c.members)
			a, ok := actionID(c.action)
			if !ok {
				t.Fatal("missing action")
			}
			keys, e := a.Targets(in)
			if e != nil {
				t.Fatal(e)
			}
			pre, p := paths(c.action)
			for i := range keys {
				f.state.Tokens[0].Targets = append([]string{"disk:unrelated"}, slices.Delete(slices.Clone(keys), i, i+1)...)
				f.save()
				check(t, f.req("POST", pre, f.admin, "", M{"action": c.action, "input": in}), 403)
			}
			if f.model.Calls["topologyVersion"] != 0 {
				t.Fatal("incomplete grant read native inventory")
			}
			f.state.Tokens[0].Targets = keys
			f.save()
			plan := f.domainPlan(c.action, in)
			f.model.Versions[keys[len(keys)-1]] = "replaced"
			check(t, f.req("POST", p, f.admin, "stale", M{"plan": plan, "input": in}), 409)
			if f.model.Calls["changeTopology"] != 0 {
				t.Fatal("stale generation dispatched")
			}
			plan = f.domainPlan(c.action, in)
			r := f.domainApply(c.action, in, plan, "once")
			f.domainApply(c.action, in, plan, "once")
			if r["status"] != "succeeded" || f.model.Calls["changeTopology"] != 1 || f.model.TopologyChanges[c.action][c.observed] != c.value {
				t.Fatal(r)
			}
			for _, rr := range r["results"].([]any) {
				values := rr.(map[string]any)["evidence"].(map[string]any)["values"].(map[string]any)
				if values[c.observed] != c.value || values["members"] != strings.Join(c.members, ",") {
					t.Fatal("incomplete native evidence")
				}
			}
			check(t, f.req("GET", "/runs/by-request/once", f.admin, "", nil), 200)
		}
	}
}
