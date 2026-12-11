package server

import (
	"maps"
	"reflect"
	"slices"
	"testing"
)

type ethernetWorkflowCase struct {
	id       string
	input    M
	invalid  M
	targets  []string
	initial  map[string]string
	want     map[string]string
	absent   string
	mutation string
}

func init() {
	const vlan = "interface:eth1.vlan.103"
	cases := []ethernetWorkflowCase{
		{
			id: "network.interface.update", mutation: "changeEthernet",
			input:   M{"target": "eth1", "address": "198.51.100.15/24", "mtu": 1400, "confirm": true},
			invalid: M{"target": "eth1", "address": "198.51.100.15/24", "confirm": false}, targets: []string{"interface:eth1"},
			want: map[string]string{"interface:eth1.address": "198.51.100.15/24", "interface:eth1.mtu": "1400"},
		},
		{
			id: "network.vlan.add", mutation: "changeEthernet",
			input:   M{"target": "eth1", "vlan_id": 103, "address": "203.0.113.61/27"},
			invalid: M{"target": "eth1", "vlan_id": 4095}, targets: []string{"interface:eth1"},
			want: map[string]string{vlan: "203.0.113.61/27"},
		},
		{
			id: "network.vlan.remove", mutation: "changeEthernet",
			input:   M{"target": "eth1", "vlan_id": 103, "confirm": true},
			invalid: M{"target": "eth1", "vlan_id": 103, "confirm": false}, targets: []string{"interface:eth1"},
			initial: map[string]string{vlan: "203.0.113.61/27"}, absent: vlan,
		},
		{
			id: "network.bond.update", mutation: "updateTopology",
			input:   M{"target": "eth1", "previous_members": []string{"eth1", "eth3"}, "members": []string{"eth1", "eth2"}, "mode": 1},
			invalid: M{"target": "eth1", "previous_members": []string{"eth1", "eth3"}, "members": []string{"eth1", "eth2"}, "mode": 7},
			targets: []string{"interface:eth1", "interface:bond1", "interface:eth2", "interface:eth3"},
			initial: map[string]string{"interface:bond1.members": "eth1 eth3", "interface:bond1.mode": "2"},
			want:    map[string]string{"interface:bond1.members": "eth1 eth2", "interface:bond1.mode": "1"},
		},
		{
			id: "network.bridge.update", mutation: "updateTopology",
			input:   M{"target": "eth1", "previous_members": []string{"eth1", "eth3"}, "members": []string{"eth1", "eth2"}},
			invalid: M{"target": "eth1", "previous_members": []string{"eth1", "eth3"}, "members": []string{"eth1", "eth1"}},
			targets: []string{"interface:eth1", "interface:br1", "interface:eth2", "interface:eth3"},
			initial: map[string]string{"interface:br1.members": "eth1 eth3"}, want: map[string]string{"interface:br1.members": "eth1 eth2"},
		},
		{
			id: "network.network_extra.update", mutation: "updateExtra",
			input:   M{"include": []string{"eth3", "203.0.113.18"}, "exclude": []string{"eth2"}},
			invalid: M{"include": []string{"eth3"}, "exclude": []string{"eth3"}}, targets: []string{"host"},
			want: map[string]string{"extra.include": "eth3 203.0.113.18", "extra.exclude": "eth2"},
		},
	}
	for _, tc := range cases {
		domainWorkflowTests[tc.id] = func(t *testing.T) { checkEthernetWorkflow(t, tc) }
	}
}

func checkEthernetWorkflow(t *testing.T, tc ethernetWorkflowCase) {
	t.Helper()
	f := setupDomains(t)
	maps.Copy(f.model.NetworkConfig, tc.initial)
	f.model.NetworkConfig["interface:eth7.mtu"] = "1520"
	before := maps.Clone(f.model.NetworkConfig)
	for _, name := range tc.targets {
		f.model.Versions[name] = "present"
	}
	pp, ap := paths(tc.id)
	request := M{"action": tc.id, "input": tc.input}
	check(t, f.req("POST", pp, "", "", request), 401)
	for i := range tc.targets {
		// An empty grant list is unrestricted. Keep a disjoint grant, then
		// omit each expected selector in turn, including the removed NIC.
		grants := []string{"interface:eth99"}
		grants = append(grants, tc.targets[:i]...)
		grants = append(grants, tc.targets[i+1:]...)
		f.state.Tokens[0].Targets = grants
		f.save()
		check(t, f.req("POST", pp, f.admin, "", request), 403)
		check(t, f.req("POST", ap, f.admin, "denied", M{"input": tc.input}), 403)
	}
	f.state.Tokens[0].Targets = slices.Clone(tc.targets)
	f.save()
	check(t, f.req("POST", pp, f.admin, "", M{"action": tc.id, "input": tc.invalid}), 422)
	if len(f.model.Calls) != 0 {
		t.Fatalf("denied or invalid request reached the adapter: %v", f.model.Calls)
	}
	check(t, f.req("POST", ap, f.admin, "missing-plan", M{"input": tc.input}), 409)
	plan := f.domainPlan(tc.id, tc.input)
	f.model.Versions[tc.targets[len(tc.targets)-1]] = "changed-since-plan"
	check(t, f.req("POST", ap, f.admin, "old-plan", M{"input": tc.input, "plan": plan}), 409)
	if f.model.Calls[tc.mutation] != 0 || !maps.Equal(f.model.NetworkConfig, before) {
		t.Fatal("missing or stale preflight changed settings")
	}

	plan = f.domainPlan(tc.id, tc.input)
	receipt := f.domainApply(tc.id, tc.input, plan, "ethernet")
	if receipt["status"] != "succeeded" {
		t.Fatalf("unexpected status %v", receipt["status"])
	}
	keys := receipt["targets"].([]any)
	rows := receipt["results"].([]any)
	if len(keys) != len(tc.targets) || len(rows) != len(tc.targets) {
		t.Fatal("incomplete target receipts")
	}
	for i, target := range tc.targets {
		row := rows[i].(M)
		ref, _ := row["evidence"].(M)["ref"].(string)
		if keys[i] != target || row["target"] != target || row["status"] != "succeeded" || ref == "" {
			t.Fatalf("missing applied evidence for %s", target)
		}
	}
	maps.Copy(before, tc.want)
	delete(before, tc.absent)
	if !maps.Equal(f.model.NetworkConfig, before) {
		t.Fatalf("applied settings %v, want %v", f.model.NetworkConfig, before)
	}
	retry := f.domainApply(tc.id, tc.input, plan, "ethernet")
	if !reflect.DeepEqual(retry, receipt) || f.model.Calls[tc.mutation] != 1 {
		t.Fatal("idempotent retry lost the receipt or repeated the mutation")
	}
}
