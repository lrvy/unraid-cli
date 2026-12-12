package server

import (
	"slices"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func TestVMSnapshotPlanScopeAndGeneration(t *testing.T) {
	for _, action := range []string{"vm.snapshot.revert", "vm.snapshot.delete"} {
		t.Run(action, func(t *testing.T) {
			f := setupDomains(t)
			key := catalog.SnapshotKey(vmID, savedSnapshot)
			f.state.Tokens[0].Targets = []string{key}
			f.save()
			in := M{"target": vmID, "name": savedSnapshot}
			planPath, actionPath := paths(action)
			for _, wrong := range []M{{"target": vmID, "name": "latest"}, {"target": "12345678-1111-2222-3333-444444444445", "name": savedSnapshot}} {
				check(t, f.req("POST", planPath, f.admin, "", M{"action": action, "input": wrong}), 403)
			}
			check(t, f.req("POST", planPath, f.admin, "", M{"action": action, "input": M{"target": vmID, "name": "--children"}}), 422)
			if len(f.model.Calls) != 0 {
				t.Fatal("scope or input denial reached VM backend")
			}
			plan := f.domainPlan(action, in)
			f.model.SnapshotVersions[key] = "replacement-under-same-name"
			check(t, f.req("POST", actionPath, f.admin, "request", M{"plan": plan, "input": in}), 409)
			if !slices.Contains(f.model.Snapshots[vmID], savedSnapshot) || f.model.CurrentSnapshot[vmID] != "latest" ||
				f.model.Calls["revertSnapshot"]+f.model.Calls["deleteSnapshot"] != 0 {
				t.Fatal("stale plan mutated snapshot")
			}
			res := f.domainApply(action, in, f.domainPlan(action, in), "fresh")
			if res["status"] != "succeeded" || res["targets"].([]any)[0] != key {
				t.Fatalf("missing scoped receipt: %+v", res)
			}
		})
	}
}

func TestVMAutostartRejectsChangedFlag(t *testing.T) {
	f := setupDomains(t)
	action := "vm.autostart.update"
	in := M{"target": vmID, "enabled": true}
	plan := f.domainPlan(action, in)
	f.model.VMAutostart[vmID] = true
	_, path := paths(action)
	check(t, f.req("POST", path, f.admin, "request", M{"plan": plan, "input": in}), 409)
	if f.model.Calls["setAutostart"] != 0 {
		t.Fatal("stale autostart plan dispatched")
	}
}

func init() {
	for _, action := range []string{"vm.create", "vm.update", "vm.delete", "vm.boot_order.update", "vm.lifecycle.reset", "vm.lifecycle.managed_save", "vm.lifecycle.managed_restore", "vm.lifecycle.wakeup", "vm.lifecycle.restart", "vm.lifecycle.hibernate", "vm.cdrom.change", "vm.config.get", "vm.logs.get"} {
		domainWorkflowTests[action] = func(t *testing.T) {
			f := setupDomains(t)
			id := vmID
			in := M{"target": id}
			wantKey, wantVal := "", ""
			switch action {
			case "vm.create":
				id = "12345678-1111-2222-3333-444444444449"
				in["target"] = id
				in["name"] = "new guest"
				fallthrough
			case "vm.update":
				in["memory_mib"] = 256
				in["vcpus"] = 2
				wantKey, wantVal = "saved_memory_kib", "262144"
			case "vm.delete":
				in["confirm"] = true
				wantKey, wantVal = "definition", "absent"
			case "vm.boot_order.update":
				in["order"] = []string{"cdrom", "hd"}
				wantKey, wantVal = "saved_boot_order", "cdrom,hd"
			case "vm.lifecycle.wakeup":
				f.model.VMStates[id] = "pmsuspended"
				wantKey, wantVal = "state", "running"
			case "vm.lifecycle.managed_save":
				f.model.VMStates[id] = "running"
				wantKey, wantVal = "managed_save", "yes"
			case "vm.lifecycle.managed_restore":
				f.model.VMConfigs["vm:"+id] = map[string]string{"managed_save": "yes"}
				wantKey, wantVal = "managed_save", "no"
			case "vm.lifecycle.reset":
				in["confirm"] = true
				fallthrough
			case "vm.lifecycle.restart":
				f.model.VMStates[id] = "running"
				wantKey, wantVal = "event", "reboot"
			case "vm.lifecycle.hibernate":
				f.model.VMStates[id] = "running"
				wantKey, wantVal = "state", "shut off"
			case "vm.cdrom.change":
				in["drive"] = "sda"
				in["iso"] = "install.iso"
				f.model.Versions["vm-media:install.iso"] = "media1"
				wantKey, wantVal = "saved_media", "install.iso"
			case "vm.logs.get":
				f.model.VMLogs[id] = []string{"ready"}
				wantKey, wantVal = "text", "ready"
			case "vm.config.get":
				wantKey, wantVal = "state", "shut off"
			}
			a, _ := actionID(action)
			pre, invoke := paths(action)
			endpoint := pre
			body := M{"action": action, "input": in}
			if a.Effect == "read" {
				endpoint = invoke
				body = M{"input": in}
			}
			f.state.Tokens[0].Targets = []string{"vm:12345678-1111-2222-3333-444444444447"}
			f.save()
			check(t, f.req("POST", endpoint, f.admin, "", body), 403)
			f.state.Tokens[0].Targets = []string{"vm:" + id}
			f.save()
			if action == "vm.cdrom.change" {
				check(t, f.req("POST", pre, f.admin, "", body), 403)
				f.state.Tokens[0].Targets = append(f.state.Tokens[0].Targets, "vm-media:install.iso")
				f.save()
			}
			if a.Effect == "read" {
				r := check(t, f.req("POST", invoke, f.admin, "", body), 200)
				if r["values"].(map[string]any)[wantKey] != wantVal {
					t.Fatal("incorrect scoped result")
				}
				return
			}
			p := f.domainPlan(action, in)
			if action == "vm.create" {
				f.model.VMStates[id] = "shut off"
			} else {
				f.model.Versions["vm:"+id] = "changed"
			}
			check(t, f.req("POST", invoke, f.admin, "stale", M{"plan": p, "input": in}), 409)
			if action == "vm.create" {
				delete(f.model.VMStates, id)
			}
			r := f.domainApply(action, in, f.domainPlan(action, in), "once")
			if r["status"] != "succeeded" || f.model.Calls["vmManage"] != 1 {
				t.Fatal("VM action failed", r)
			}
			e := r["results"].([]any)[0].(map[string]any)["evidence"].(map[string]any)
			if e["ref"] != id || e["values"].(map[string]any)[wantKey] != wantVal {
				t.Fatal("incorrect evidence", e)
			}
			check(t, f.req("GET", "/runs/by-request/once", f.admin, "", nil), 200)
		}
	}
}

func init() {
	const dst = "dae87130-8040-4f52-82da-5481f5bc42ca"
	for _, tc := range []struct {
		action    string
		in        M
		keys      []string
		ref, k, v string
	}{
		{"vm.clone", M{"target": vmID, "new_uuid": dst, "name": "Clone"}, []string{"vm:" + vmID, "vm:" + dst}, dst, "source_uuid", vmID},
		{"vm.template.save", M{"target": vmID, "name": "User-example"}, []string{"vm:" + vmID, "vm-template:User-example"}, "User-example", "template", "User-example"},
		{"vm.template.import", M{"target": "User-example", "template": M{"os": "linux", "memory_mib": 512, "vcpus": 2}}, []string{"vm-template:User-example"}, "User-example", "template", "User-example"},
		{"vm.template.delete", M{"target": "User-example", "confirm": true}, []string{"vm-template:User-example"}, "User-example", "registry", "absent"},
		{"vm.usb.hotplug", M{"target": vmID, "port": "1-3.2", "attach": true}, []string{"vm:" + vmID, "usb:1-3.2"}, vmID, "live_attached", "true"},
		{"vm.settings.update", M{"service": "enable"}, []string{"host"}, "host", "observed_service", "running"},
		{"vm.console.open", M{"target": vmID, "webui_host": "[2001:db8::7]:30443"}, []string{"vm:" + vmID}, vmID, "authentication", "webui_session"},
	} {
		domainWorkflowTests[tc.action] = func(t *testing.T) {
			f := setupDomains(t)
			if tc.action == "vm.console.open" || tc.action == "vm.usb.hotplug" {
				f.model.VMStates[vmID] = "running"
			}
			if tc.action == "vm.template.delete" {
				f.model.VMConfigs[tc.keys[0]] = map[string]string{"os": "linux"}
			}
			if tc.action == "vm.usb.hotplug" {
				f.model.Versions["usb:1-3.2"] = "first"
			}
			pre, apply := paths(tc.action)
			f.state.Tokens[0].Targets = []string{"vm:" + dst}
			f.save()
			check(t, f.req("POST", pre, f.admin, "", M{"action": tc.action, "input": tc.in}), 403)
			if len(tc.keys) == 2 {
				f.state.Tokens[0].Targets = tc.keys[:1]
				f.save()
				check(t, f.req("POST", pre, f.admin, "", M{"action": tc.action, "input": tc.in}), 403)
			}
			f.state.Tokens[0].Targets = tc.keys
			f.save()
			plan := f.domainPlan(tc.action, tc.in)
			key := tc.keys[len(tc.keys)-1]
			orig := f.model.Versions[key]
			f.model.Versions[key] = "replaced"
			if tc.action == "vm.clone" {
				f.model.VMStates[dst] = "running"
			}
			check(t, f.req("POST", apply, f.admin, "stale", M{"plan": plan, "input": tc.in}), 409)
			if f.model.Calls["vmManage"] != 0 {
				t.Fatal("stale request mutated VM backend")
			}
			f.model.Versions[key] = orig
			if tc.action == "vm.clone" {
				delete(f.model.VMStates, dst)
			}
			r := f.domainApply(tc.action, tc.in, f.domainPlan(tc.action, tc.in), "do")
			if r["status"] != "succeeded" {
				t.Fatal(r)
			}
			e := r["results"].([]any)[0].(map[string]any)["evidence"].(map[string]any)
			if e["ref"] != tc.ref || e["values"].(map[string]any)[tc.k] != tc.v {
				t.Fatal(e)
			}
			check(t, f.req("GET", "/runs/by-request/do", f.admin, "", nil), 200)
			if tc.action == "vm.clone" && f.model.VMStates[dst] != "shut off" {
				t.Fatal("destination missing")
			}
			if tc.action == "vm.template.delete" {
				if _, ok := f.model.VMConfigs[key]; ok {
					t.Fatal("template persisted")
				}
			}
		}
	}
}

func TestVMSavedAndLiveConfigurationAcrossColdStart(t *testing.T) {
	f := setupDomains(t)
	key := "vm:" + vmID
	f.state.Tokens[0].Targets = []string{key}
	f.save()
	f.model.VMStates[vmID] = "running"
	f.model.VMConfigs[key] = map[string]string{"live_vcpus": "1", "saved_vcpus": "1"}
	in := M{"target": vmID, "vcpus": 4}
	action := "vm.vcpu.update"
	r := f.domainApply(action, in, f.domainPlan(action, in), "resize")
	values := r["results"].([]any)[0].(map[string]any)["evidence"].(map[string]any)["values"].(map[string]any)
	if values["saved_vcpus"] != "4" || values["live_vcpus"] != "1" {
		t.Fatal("pending change reported as active")
	}
	in = M{"target": vmID}
	for _, a := range []string{"vm.lifecycle.stop", "vm.lifecycle.start"} {
		r = f.domainApply(a, in, f.domainPlan(a, in), a)
		if r["status"] != "succeeded" {
			t.Fatal("cold restart failed")
		}
	}
	_, p := paths("vm.config.get")
	got := check(t, f.req("POST", p, f.admin, "", M{"input": in}), 200)["values"].(map[string]any)
	if got["saved_vcpus"] != "4" || got["live_vcpus"] != "4" || got["state"] != "running" {
		t.Fatal("cold-start readback failed")
	}
}

func init() {
	for _, action := range []string{"vm.disk.create", "vm.disk.resize", "vm.disk.detach", "vm.disks.get"} {
		domainWorkflowTests[action] = func(t *testing.T) {
			f := setupDomains(t)
			drive := "vdb"
			vm := "vm:" + vmID
			key := "vm-disk:" + vmID + "/" + drive
			in := M{"target": vmID}
			if action != "vm.disk.create" {
				f.model.VMConfigs[key] = map[string]string{"format": "raw", "capacity_bytes": "1048576"}
			}
			if action == "vm.disks.get" {
				_, p := paths(action)
				f.state.Tokens[0].Targets = []string{key}
				f.save()
				check(t, f.req("POST", p, f.admin, "", M{"input": in}), 403)
				f.state.Tokens[0].Targets = []string{vm}
				f.save()
				r := check(t, f.req("POST", p, f.admin, "", M{"input": in}), 200)
				if r["values"].(map[string]any)["vdb.format"] != "raw" {
					t.Fatal("missing image")
				}
				return
			}
			in["drive"] = drive
			if action != "vm.disk.detach" {
				in["size_mib"] = 2
			}
			if action == "vm.disk.create" {
				in["format"] = "raw"
			}
			pre, p := paths(action)
			f.state.Tokens[0].Targets = []string{vm}
			f.save()
			check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
			f.state.Tokens[0].Targets = []string{vm, key}
			f.save()
			plan := f.domainPlan(action, in)
			f.model.Versions[key] = "replaced"
			check(t, f.req("POST", p, f.admin, "stale", M{"plan": plan, "input": in}), 409)
			r := f.domainApply(action, in, f.domainPlan(action, in), "fresh")
			if r["status"] != "succeeded" || f.model.Calls["vmManage"] != 1 {
				t.Fatal(r)
			}
			_, exists := f.model.VMConfigs[key]
			if exists == (action == "vm.disk.detach") {
				t.Fatal("wrong disk state")
			}
		}
	}
}
