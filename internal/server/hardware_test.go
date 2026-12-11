package server

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

func init() {
	for _, action := range []string{"hardware.pci.devices.get", "hardware.processes.get", "hardware.drivers.get", "hardware.hardware_profile.get"} {
		domainWorkflowTests[action] = func(t *testing.T) {
			f := setupDomains(t)
			_, path := paths(action)
			f.state.Tokens[0].Targets = []string{"vm:" + vmID}
			f.save()
			check(t, f.req("POST", path, f.admin, "", M{"input": M{}}), 403)
			if len(f.model.Calls) != 0 {
				t.Fatal("denial reached hardware backend")
			}
			f.state.Tokens[0].Targets = []string{"host"}
			f.save()
			check(t, f.req("POST", path, f.admin, "", M{"input": M{"extra": true}}), 422)
			absent := check(t, f.req("POST", path, f.admin, "", M{"input": M{}}), 200)
			if absent["available"] != false || absent["reason"] == "" {
				t.Fatal(absent)
			}
			data := adapters.HardwareReport{Available: true}
			switch action {
			case "hardware.hardware_profile.get":
				data.ProfileXML = "<list><node/></list>"
			case "hardware.drivers.get":
				data.Items = []map[string]string{{"name": "fixture", "state": "loaded"}}
			case "hardware.processes.get":
				data.Items = []map[string]string{{"pid": "23", "name": "fixture", "state": "S"}}
			case "hardware.pci.devices.get":
				data.Items = []map[string]string{{"address": "0000:01:00.0", "vendor": "0x1234", "device": "0x5678", "class": "0x020000", "driver": "fixture", "iommu_group": "8"}}
			}
			encoded, _ := json.Marshal(data)
			f.model.Tasks[action] = string(encoded)
			result := check(t, f.req("POST", path, f.admin, "", M{"input": M{}}), 200)
			var want M
			json.Unmarshal(encoded, &want)
			if !reflect.DeepEqual(result, want) {
				t.Fatal(result)
			}
		}
	}
	const addr = "0000:03:00.1"
	for _, tc := range []struct {
		action, key string
		input       M
	}{
		{"hardware.cpu.governor.update", "host", M{"governor": "powersave"}},
		{"hardware.power.button.update", "host", M{"behavior": "ignore"}},
		{"hardware.cpu.isolation.update", "host", M{"cpus": "1-2"}},
		{"hardware.cpu.pinning.update", "vm:" + vmID, M{"target": "vm:" + vmID, "cpus": "1"}},
		{"hardware.ups.config.update", "host", M{"service": "disable"}},
		{"hardware.pci.vfio.update", "pci:" + addr, M{"target": addr, "enabled": true}},
		{"hardware.sriov.update", "pci:" + addr, M{"target": addr, "count": float64(1)}},
		{"hardware.drivers.rebuild", "host", M{}},
	} {
		domainWorkflowTests[tc.action] = func(t *testing.T) {
			f := setupDomains(t)
			f.model.Versions[tc.key] = "initial"
			pre, apply := paths(tc.action)
			f.state.Tokens[0].Targets = []string{"share:elsewhere"}
			f.save()
			check(t, f.req("POST", pre, f.admin, "", M{"action": tc.action, "input": tc.input}), 403)
			if len(f.model.Calls) != 0 {
				t.Fatal("target denial reached backend")
			}
			f.state.Tokens[0].Targets = []string{tc.key}
			f.save()
			check(t, f.req("POST", pre, f.admin, "", M{"action": tc.action, "input": M{"invalid": true}}), 422)
			plan := f.domainPlan(tc.action, tc.input)
			f.model.Versions[tc.key] = "replaced"
			check(t, f.req("POST", apply, f.admin, "request", M{"plan": plan, "input": tc.input}), 409)
			if f.model.Calls[tc.action] != 0 {
				t.Fatal("stale plan dispatched")
			}
			plan = f.domainPlan(tc.action, tc.input)
			r := f.domainApply(tc.action, tc.input, plan, "request")
			res := r["results"].([]any)[0].(M)
			evidence := res["evidence"].(M)
			saved := f.model.Tasks[tc.action+":"+tc.key]
			raw, _ := json.Marshal(tc.input)
			if string(raw) != saved || res["target"] != tc.key || len(evidence) == 0 {
				t.Fatal(r)
			}
			if evidence["reboot_required"] == true {
				if r["status"] != "unknown" {
					t.Fatal("change confirmed before reboot")
				}
				f.model.Versions["host"] = "second-boot"
				res := check(t, f.req("GET", "/runs/by-request/request", f.admin, "", nil), 200)
				if res["status"] != "unknown" {
					t.Fatal("boot alone confirmed setting")
				}
				desired := evidence["requested"]
				if tc.action == "hardware.pci.vfio.update" {
					desired = evidence["enabled"]
				}
				live, _ := json.Marshal(desired)
				f.model.Tasks["live:"+tc.action+":"+tc.key] = string(live)
				got := check(t, f.req("GET", "/runs/by-request/request", f.admin, "", nil), 200)
				if got["status"] != "succeeded" || got["id"] != r["id"] {
					t.Fatal(got)
				}
			} else if r["status"] != "succeeded" {
				t.Fatal(r)
			}
			f.domainApply(tc.action, tc.input, plan, "request")
			if f.model.Calls[tc.action] != 1 {
				t.Fatal("retry dispatched hardware twice")
			}
		}
	}
}

func TestHardwareVFIOGroupAuthorizationAndBoot(t *testing.T) {
	f := setupDomains(t)
	const action = "hardware.pci.vfio.update"
	const first = "0000:02:00.0"
	const second = "0000:02:00.1"
	keys := []string{"pci:" + first, "pci:" + second}
	for _, k := range keys {
		f.model.Versions[k] = "initial"
	}
	input := M{"target": first, "enabled": true, "members": []any{second, first}}
	pre, path := paths(action)
	f.state.Tokens[0].Targets = keys[:1]
	f.save()
	check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": input}), 403)
	if len(f.model.Calls) != 0 {
		t.Fatal("group scope denial reached backend")
	}
	f.state.Tokens[0].Targets = keys
	f.save()
	for _, bad := range [][]any{{second}, {first, first}} {
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": M{"target": first, "enabled": true, "members": bad}}), 422)
	}
	plan := f.domainPlan(action, input)
	f.model.Versions[keys[1]] = "changed"
	check(t, f.req("POST", path, f.admin, "vfio-group", M{"plan": plan, "input": input}), 409)
	if f.model.Calls[action] != 0 {
		t.Fatal("group dispatched despite stale sibling")
	}
	plan = f.domainPlan(action, input)
	r := f.domainApply(action, input, plan, "vfio-group")
	if r["status"] != "unknown" || !reflect.DeepEqual(r["targets"], []any{keys[0], keys[1]}) {
		t.Fatal(r)
	}
	f.model.Versions["host"] = "next-boot"
	f.model.Tasks["live:"+action+":"+keys[0]] = "true"
	got := check(t, f.req("GET", "/runs/by-request/vfio-group", f.admin, "", nil), 200)
	if got["status"] != "partial" || got["results"].([]any)[0].(M)["status"] != "succeeded" {
		t.Fatal(got)
	}
	f.model.Tasks["live:"+action+":"+keys[1]] = "true"
	got = f.domainApply(action, input, plan, "vfio-group")
	if got["status"] != "succeeded" || got["id"] != r["id"] || f.model.Calls[action] != 1 {
		t.Fatal(got)
	}
}
