package server

import (
	"context"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

func init() {
	const name = "First"
	const iso = "virtio-win-0.1.208-1.iso"
	for _, action := range []string{"vm.external_snapshots.get", "vm.external_snapshot.create", "vm.external_snapshot.revert", "vm.external_snapshot.remove", "vm.virtio.info", "vm.virtio.select"} {
		domainWorkflowTests[action] = func(t *testing.T) {
			f := setupDomains(t)
			capture := "snapshot:" + vmID + "/" + name
			drive := "vm-disk:" + vmID + "/vda"
			media := "vm-media:" + iso
			keys := []string{"vm:" + vmID, capture, drive}
			in := M{"target": vmID, "name": name, "drive": "vda", "confirm": true}
			if action != "vm.external_snapshot.create" {
				active := "yes"
				if action == "vm.external_snapshot.remove" {
					active = "no"
				}
				f.model.VMConfigs[capture] = map[string]string{"method": "QEMU", "active": active, "registered": "true"}
			}
			sum := strings.Repeat("1", 64)
			switch action {
			case "vm.external_snapshots.get":
				keys = keys[:1]
				in = M{"target": vmID}
			case "vm.virtio.info", "vm.virtio.select":
				keys = []string{media}
				in = M{"target": iso}
				f.model.VMConfigs[media] = map[string]string{"iso": iso, "sha256": sum, "selected": "no"}
				if action == "vm.virtio.select" {
					keys = append(keys, "host")
					in["sha256"] = sum
				}
			}
			for _, k := range keys {
				f.model.Versions[k] = "initial"
			}
			pre, apply := paths(action)
			read := action == "vm.virtio.info" || action == "vm.external_snapshots.get"
			for i := range keys {
				grants := []string{"vm:12345678-1111-2222-3333-444444444449"}
				grants = append(grants, keys[:i]...)
				grants = append(grants, keys[i+1:]...)
				f.state.Tokens[0].Targets = grants
				f.save()
				if read {
					check(t, f.req("POST", apply, f.admin, "", M{"input": in}), 403)
				} else {
					check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
				}
			}
			f.state.Tokens[0].Targets = keys
			f.save()
			if read {
				r := check(t, f.req("POST", apply, f.admin, "", M{"input": in}), 200)
				v := r["values"].(map[string]any)
				if read && ((action == "vm.virtio.info" && v["sha256"] != sum) || (action == "vm.external_snapshots.get" && v["First.method"] != "QEMU")) {
					t.Fatal(v)
				}
				return
			}
			plan := f.domainPlan(action, in)
			f.model.Versions[keys[0]] = "changed"
			check(t, f.req("POST", apply, f.admin, "stale", M{"plan": plan, "input": in}), 409)
			r := f.domainApply(action, in, f.domainPlan(action, in), "once")
			if r["status"] != "succeeded" || f.model.Calls["vmManage"] != 1 {
				t.Fatal(r)
			}
			if action == "vm.virtio.select" && f.model.VMConfigs[media]["selected"] != "yes" {
				t.Fatal("image not selected")
			}
			if action == "vm.external_snapshot.create" && f.model.VMConfigs[capture]["active"] != "yes" {
				t.Fatal("missing snapshot")
			}
			if action == "vm.external_snapshot.revert" && f.model.VMConfigs[capture]["active"] != "no" {
				t.Fatal("not reverted")
			}
			if action == "vm.external_snapshot.remove" && f.model.VMConfigs[capture] != nil {
				t.Fatal("still present")
			}
			check(t, f.req("GET", "/runs/by-request/once", f.admin, "", nil), 200)
		}
	}
}

func init() {
	for _, a := range []string{"vm.virtio.download", "vm.virtio.cancel", "vm.virtio.remove"} {
		domainWorkflowTests[a] = func(t *testing.T) {
			const iso = "virtio-win-0.1.208-1.iso"
			const transfer = "12345678-1111-2222-3333-444444444449"
			key := "vm-media:" + iso
			sum := strings.Repeat("1", 64)
			f := setupDomains(t)
			in := M{"target": iso}
			switch a {
			case "vm.virtio.download":
				in["transfer_id"] = transfer
				in["sha256"] = sum
			case "vm.virtio.cancel":
				in["transfer_id"] = transfer
				f.model.VMConfigs[key] = map[string]string{"transfer_id": transfer}
			case "vm.virtio.remove":
				in["sha256"] = sum
				in["confirm"] = true
				f.model.VMConfigs[key] = map[string]string{"sha256": sum, "selected": "no"}
			}
			f.model.Versions[key] = "initial"
			pre, run := paths(a)
			f.state.Tokens[0].Targets = []string{"vm:" + vmID}
			f.save()
			check(t, f.req("POST", pre, f.admin, "", M{"action": a, "input": in}), 403)
			f.state.Tokens[0].Targets = []string{key}
			f.save()
			plan := f.domainPlan(a, in)
			f.model.Versions[key] = "changed"
			check(t, f.req("POST", run, f.admin, "stale", M{"plan": plan, "input": in}), 409)
			r := f.domainApply(a, in, f.domainPlan(a, in), "once")
			if r["status"] != "succeeded" || f.model.Calls["vmManage"] != 1 {
				t.Fatal(r)
			}
			if a == "vm.virtio.download" && f.model.VMConfigs[key]["sha256"] != sum || a != "vm.virtio.download" && f.model.VMConfigs[key] != nil {
				t.Fatal("wrong final state")
			}
			check(t, f.req("GET", "/runs/by-request/once", f.admin, "", nil), 200)
		}
	}
}

func TestVMExternalSnapshotCrossDiskAndAncestorGrants(t *testing.T) {
	f := setupDomains(t)
	const op = "vm.external_snapshot.revert"
	in := M{"target": vmID, "name": "First", "drives": []string{"vdb", "vda"}, "newer": []string{"Second"}, "confirm": true}
	prefix := "snapshot:" + vmID + "/"
	keys := []string{"vm:" + vmID, prefix + "First", "vm-disk:" + vmID + "/vda", "vm-disk:" + vmID + "/vdb", prefix + "Second"}
	for _, k := range keys {
		f.model.Versions[k] = "before"
	}
	for _, k := range []string{prefix + "First", prefix + "Second"} {
		f.model.VMConfigs[k] = map[string]string{"active": "yes", "method": "QEMU"}
	}
	pre, run := paths(op)
	for i := range keys {
		partial := append([]string{}, keys[:i]...)
		partial = append(partial, keys[i+1:]...)
		f.state.Tokens[0].Targets = partial
		f.save()
		check(t, f.req("POST", pre, f.admin, "", M{"action": op, "input": in}), 403)
	}
	f.state.Tokens[0].Targets = keys
	f.save()
	plan := f.domainPlan(op, in)
	f.model.Versions[prefix+"Second"] = "changed"
	check(t, f.req("POST", run, f.admin, "stale", M{"plan": plan, "input": in}), 409)
	if f.model.Calls["vmManage"] != 0 {
		t.Fatal("authorization or stale plan dispatched")
	}
	r := f.domainApply(op, in, f.domainPlan(op, in), "restore")
	if r["status"] != "succeeded" || f.model.Calls["vmManage"] != 1 || len(r["results"].([]any)) != len(keys) {
		t.Fatal(r)
	}
	if f.model.VMConfigs[prefix+"First"]["active"] != "no" || f.model.VMConfigs[prefix+"Second"]["active"] != "no" {
		t.Fatal("incorrect final heads")
	}
}

func TestVMExternalMemoryRestoreScopes(t *testing.T) {
	f := setupDomains(t)
	const action = "vm.external_snapshot.revert"
	prefix := "snapshot:" + vmID + "/"
	target := "vm:" + vmID
	keys := []string{target, prefix + "Saved", prefix + "Restored", "vm-disk:" + vmID + "/vda", "vm-disk:" + vmID + "/vdb", prefix + "Current"}
	in := M{"target": vmID, "name": "Saved", "branch": "Restored", "memory": true, "drives": []string{"vda", "vdb"}, "newer": []string{"Current"}, "confirm": true}
	f.model.VMConfigs[prefix+"Saved"] = map[string]string{"active": "no", "method": "QEMU", "memory": "true"}
	f.model.VMConfigs[prefix+"Current"] = map[string]string{"active": "yes", "method": "QEMU"}
	for _, key := range keys {
		f.model.Versions[key] = "initial"
	}
	pre, route := paths(action)
	for i := range keys {
		subset := append([]string{}, keys[:i]...)
		f.state.Tokens[0].Targets = append(subset, keys[i+1:]...)
		f.save()
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
	}
	f.state.Tokens[0].Targets = keys
	f.save()
	plan := f.domainPlan(action, in)
	f.model.Versions[prefix+"Restored"] = "destination changed"
	check(t, f.req("POST", route, f.admin, "stale-branch", M{"plan": plan, "input": in}), 409)
	if f.model.Calls["vmManage"] != 0 || f.model.VMStates[vmID] != "shut off" {
		t.Fatal("unapproved branch dispatched")
	}
	result := f.domainApply(action, in, f.domainPlan(action, in), "restore-memory")
	if result["status"] != "succeeded" || f.model.VMStates[vmID] != "running" || f.model.VMConfigs[prefix+"Restored"]["active"] != "yes" {
		t.Fatal(result)
	}
}

type aggregateSnapshotVMs struct {
	adapters.VMs
	version string
	calls   int
}

func (v *aggregateSnapshotVMs) ExternalSnapshotGeneration(context.Context, string, map[string]any) (string, error) {
	v.calls++
	return v.version, nil
}

func TestVMExternalAggregateObservationScope(t *testing.T) {
	f := setupDomains(t)
	probe := &aggregateSnapshotVMs{VMs: f.s.VMs, version: "first"}
	f.s.VMs = probe
	const op = "vm.external_snapshot.revert"
	in := M{"target": vmID, "name": "Origin", "branch": "Next", "drives": []string{"vda", "vdb"}, "confirm": true}
	resources := []string{"vm:" + vmID, "snapshot:" + vmID + "/Origin", "snapshot:" + vmID + "/Next", "vm-disk:" + vmID + "/vda", "vm-disk:" + vmID + "/vdb"}
	f.state.Tokens[0].Targets = resources[:4]
	f.save()
	pre, apply := paths(op)
	check(t, f.req("POST", pre, f.admin, "", M{"action": op, "input": in}), 403)
	if probe.calls != 0 {
		t.Fatal("native scan before grants")
	}
	f.state.Tokens[0].Targets = resources
	f.save()
	plan := f.domainPlan(op, in)
	if probe.calls != 1 {
		t.Fatal("expected a single per-plan inventory", probe.calls)
	}
	probe.version = "changed"
	check(t, f.req("POST", apply, f.admin, "stale", M{"plan": plan, "input": in}), 409)
	if probe.calls != 2 || f.model.Calls["vmManage"] != 0 {
		t.Fatal("stale observation reused between requests")
	}
}
