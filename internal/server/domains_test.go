package server

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

const vmID = "12345678-1111-2222-3333-444444444444"
const mockSecret = "secret-synthetic-fixture-only"

type domainsFixture struct {
	*fixture
	model *adapters.FakeState
}

func setupDomains(t *testing.T) *domainsFixture {
	f := setup(t)
	a, m := adapters.NewFake()
	f.s.Adapters = a
	for _, key := range []string{"disk:serial-1", "share:media", "share:backup", "vm:" + vmID, "user:alice", "plugin:sample"} {
		m.Versions[key] = "initial"
	}
	m.DisksByID["serial-1"] = adapters.Disk{ID: "serial-1", Device: "sdb", SMART: json.RawMessage(`{"temperature":35}`)}
	m.Configs["media"] = map[string]string{"comment": "original"}
	m.Configs["backup"] = map[string]string{}
	m.Directories["media/."] = []string{"song.flac"}
	m.VMStates[vmID] = "shut off"
	m.Names = []string{"alice"}
	m.Installed["sample"] = true
	m.Messages = []string{"existing"}
	m.SensorValues["cpu"] = "41000"
	m.USBValues["1-1"] = "example"
	m.Addresses = []json.RawMessage{json.RawMessage(`{"ifname":"eth0"}`)}
	m.RouteTable = []json.RawMessage{json.RawMessage(`{"dst":"default"}`)}
	return &domainsFixture{f, m}
}
func paths(id string) (string, string) {
	i := strings.LastIndexByte(id, '.')
	base := "/workflows/" + id[:i]
	return base + "/plans", base + "/actions/" + id[i+1:]
}
func (f *domainsFixture) domainPlan(id string, in M) string {
	f.t.Helper()
	path, _ := paths(id)
	return check(f.t, f.req("POST", path, f.admin, "", M{"action": id, "input": in}), 200)["id"].(string)
}
func (f *domainsFixture) domainApply(id string, in M, plan, key string) M {
	f.t.Helper()
	_, path := paths(id)
	return check(f.t, f.req("POST", path, f.admin, key, M{"plan": plan, "input": in}), 200)
}

type actionCase struct {
	id       string
	in       M
	expected string
	call     string
}

// Expected is a fragment of the decoded JSON (encoded compactly below).
// For a write the table checks the state of its own backend, not just HTTP 200.
var domainCases = []actionCase{
	{"storage.array.status.get", M{}, `"mdState":"STARTED"`, "array"},
	{"storage.disk.list.get", M{"target": "serial-1"}, `"temperature":35`, "disks"},
	{"storage.pool.maintenance.start", M{"target": "serial-1"}, "", "maintenance"}, {"storage.pool.maintenance.stop", M{"target": "serial-1"}, "", "maintenance"},
	{"storage.parity.start", M{}, "", "changeParity"}, {"storage.parity.stop", M{}, "", "changeParity"}, {"storage.parity.status", M{}, `"active":"false"`, "parity"},
	{"shares.list.get", M{"target": "media"}, `"items":["media"]`, "shares"}, {"shares.config.get", M{"target": "media"}, `"comment":"original"`, "config"}, {"shares.config.update", M{"target": "media", "comment": "changed"}, "", "update"}, {"shares.files.list", M{"target": "media"}, `"items":["song.flac"]`, "files"},
	{"vm.list.get", M{}, vmID, "domains"}, {"vm.lifecycle.start", M{"target": vmID}, "", "lifecycle"}, {"vm.lifecycle.stop", M{"target": vmID}, "", "lifecycle"}, {"vm.snapshot.create", M{"target": vmID, "name": "before-upgrade"}, "", "snapshot"},
	{"network.interfaces.get", M{}, `"ifname":"eth0"`, "interfaces"}, {"network.routes.get", M{}, `"dst":"default"`, "routes"}, {"network.settings.get", M{}, `"hostname":"mock"`, "settings"}, {"network.settings.update", M{"hostname": "new-host"}, "", "hostname"},
	{"identity.users.get", M{}, `"items":["alice"]`, "users"}, {"identity.share_access.update", M{"target": "alice", "shares": []string{"media", "backup"}, "access": "write"}, "", "shareAccess"}, {"identity.credential.set", M{"target": "alice"}, "", "credential"},
	{"software.plugins.get", M{}, `"items":["sample"]`, "plugins"}, {"software.plugin.install", M{"target": "sample"}, "", "plugin"}, {"software.plugin.remove", M{"target": "sample"}, "", "plugin"}, {"software.os_update.check", M{}, `"installed":"mock"`, "osUpdate"},
	{"hardware.sensors.get", M{}, `"cpu":"41000"`, "sensors"}, {"hardware.usb.get", M{}, `"1-1":"example"`, "usb"}, {"hardware.ups.get", M{}, `"available":false,"reason":"no UPS configured"`, "ups"},
	{"system.time.get", M{}, `2023-11-14T22:13:20Z`, "time"}, {"system.time.set", M{"time": "2030-03-01T12:00:00Z"}, "", "setTime"}, {"system.notifications.list", M{}, `"items":["existing"]`, "notifications"}, {"system.notifications.send", M{"message": "Hello"}, "", "send"}, {"system.diagnostics.export", M{}, `"target":"host"`, "diagnostics"},
}

func TestDomainActions(t *testing.T) {
	seen := map[string]bool{}
	for _, tc := range domainCases {
		seen[tc.id] = true
		t.Run(tc.id, func(t *testing.T) {
			f := setupDomains(t)
			m := f.model
			in := maps.Clone(tc.in)
			a, ok := actionID(tc.id)
			if !ok {
				t.Fatal("missing catalog action")
			}
			planPath, actionPath := paths(tc.id)
			path := actionPath
			body := M{"input": in}
			if a.Preflight {
				path = planPath
				body["action"] = tc.id
			}
			if tc.id == "identity.credential.set" {
				ref := check(t, f.req("POST", "/credentials", f.admin, "", M{"target": "user:alice", "action": tc.id, "secret": mockSecret}), 200)
				in["credential_ref"] = ref["ref"]
			}
			// The action itself is granted; denial must be based on the target(s).
			f.state.Tokens[0].Targets = []string{"share:unrelated"}
			f.save()
			check(t, f.req("POST", path, f.admin, "", body), 403)
			if len(m.Calls) != 0 {
				t.Fatal("denied request reached adapter")
			}
			f.state.Tokens[0].Targets = nil
			f.save()
			in["unexpected"] = true
			check(t, f.req("POST", path, f.admin, "", body), 422)
			delete(in, "unexpected")
			if len(m.Calls) != 0 {
				t.Fatal("invalid input reached adapter")
			}
			if !a.Preflight {
				res := check(t, f.req("POST", actionPath, f.admin, "", body), 200)
				b, _ := json.Marshal(res)
				if !strings.Contains(string(b), tc.expected) {
					t.Fatal("missing expected native output")
				}
			} else {
				switch tc.id {
				case "vm.lifecycle.stop":
					m.VMStates[vmID] = "running"
				case "storage.parity.stop":
					m.ParityState["active"] = "true"
				case "storage.pool.maintenance.stop":
					m.Tasks["serial-1"] = "previous-task"
				case "software.plugin.install":
					m.Installed["sample"] = false
				}
				check(t, f.req("POST", actionPath, f.admin, "test-key", M{"input": in}), 409)
				plan := f.domainPlan(tc.id, in)
				res := f.domainApply(tc.id, in, plan, "test-key")
				if res["status"] != "succeeded" {
					t.Fatal("missing success evidence")
				}
				row := res["results"].([]any)[0].(M)
				evidence := row["evidence"].(M)
				if evidence["ref"] == "" {
					t.Fatal("missing reference")
				}
				assertApplied(t, f, tc, evidence)
				if got := f.domainApply(tc.id, in, plan, "test-key"); !reflect.DeepEqual(got, res) {
					t.Fatal("retry changed receipt")
				}
			}
			if m.Calls[tc.call] != 1 {
				t.Fatalf("%s invoked %d times", tc.call, m.Calls[tc.call])
			}
		})
	}
	for _, a := range catalog.Actions {
		if a.Domain() != "docker" && a.ID != "system.info.get" && a.ID != "system.exec.host" && !seen[a.ID] {
			t.Errorf("missing test for %s", a.ID)
		}
	}
}
func assertApplied(t *testing.T, f *domainsFixture, tc actionCase, e M) {
	t.Helper()
	m := f.model
	ok := false
	switch tc.id {
	case "storage.pool.maintenance.start":
		ok = m.Tasks["serial-1"] == e["ref"]
	case "storage.pool.maintenance.stop":
		ok = m.Tasks["serial-1"] == ""
	case "storage.parity.start":
		ok = m.ParityState["active"] == "true"
	case "storage.parity.stop":
		ok = m.ParityState["active"] == "false"
	case "shares.config.update":
		ok = m.Configs["media"]["comment"] == "changed" && len(m.Configs["backup"]) == 0
	case "vm.lifecycle.start":
		ok = m.VMStates[vmID] == "running"
	case "vm.lifecycle.stop":
		ok = m.VMStates[vmID] == "shut off"
	case "vm.snapshot.create":
		ok = e["ref"] == "before-upgrade" && len(m.Snapshots[vmID]) == 1
	case "network.settings.update":
		ok = m.NetworkConfig["hostname"] == "new-host"
	case "identity.share_access.update":
		ok = m.Access["media"]["alice"] == "write" && m.Access["backup"]["alice"] == "write"
	case "identity.credential.set":
		expiry, err := time.Parse(time.RFC3339Nano, e["expires_at"].(string))
		rec := f.req("GET", "/runs/by-request/test-key", f.admin, "", nil)
		stored, match := f.s.vault.take(e["ref"].(string), "operator", tc.id, "user:alice", f.s.Now())
		ok = stored == mockSecret && match && err == nil && expiry.After(f.s.Now()) && !strings.Contains(rec.Body.String(), mockSecret) && rec.Code == 200
	case "software.plugin.install":
		ok = m.Installed["sample"]
	case "software.plugin.remove":
		ok = !m.Installed["sample"]
	case "system.time.set":
		ok = m.Clock.Format(time.RFC3339) == tc.in["time"]
	case "system.notifications.send":
		ok = reflect.DeepEqual(m.Messages, []string{"existing", "Hello"})
	}
	if !ok {
		t.Fatal("native state/evidence mismatch")
	}
}
func TestBatchAccessIsAtomic(t *testing.T) {
	f := setupDomains(t)
	id := "identity.share_access.update"
	in := M{"target": "alice", "shares": []string{"media", "backup"}, "access": "read"}
	planPath, _ := paths(id)
	f.state.Tokens[0].Targets = []string{"user:alice", "share:media"}
	f.save()
	check(t, f.req("POST", planPath, f.admin, "", M{"action": id, "input": in}), 403)
	if len(f.model.Calls) != 0 {
		t.Fatal("partial authorization inspected backend")
	}
	f.state.Tokens[0].Targets = append(f.state.Tokens[0].Targets, "share:backup")
	f.save()
	p := f.domainPlan(id, in)
	f.model.Versions["share:backup"] = "changed"
	_, path := paths(id)
	check(t, f.req("POST", path, f.admin, "key", M{"plan": p, "input": in}), 409)
	if f.model.Calls["shareAccess"] != 0 {
		t.Fatal("stale share changed")
	}
	f.model.Fail["share:backup"] = true
	before := maps.Clone(f.model.Versions)
	res := f.domainApply(id, in, f.domainPlan(id, in), "key")
	if res["status"] != "failed" || !maps.Equal(before, f.model.Versions) || len(f.model.Access) != 0 {
		t.Fatal("batch partially applied")
	}
}
func TestDomainInputBoundaries(t *testing.T) {
	f := setupDomains(t)
	for _, c := range []struct {
		id string
		in M
	}{{"shares.files.list", M{"target": "media", "path": "dir/../backup"}}, {"shares.files.list", M{"target": "media", "path": "/mnt/user/backup"}}, {"shares.files.list", M{"target": "../backup"}}, {"shares.config.update", M{"target": "media", "allocator": "unsafe"}}, {"system.time.set", M{"time": "tomorrow"}}, {"network.settings.update", M{"hostname": "-bad"}}, {"vm.lifecycle.stop", M{"target": "friendly-name"}}, {"software.plugin.install", M{"target": "/tmp/sample.plg"}}, {"identity.share_access.update", M{"target": "alice", "shares": []string{"backup", "backup"}, "access": "read"}}, {"identity.credential.set", M{"target": "alice", "secret": mockSecret}}} {
		_, path := paths(c.id)
		check(t, f.req("POST", path, f.admin, "key", M{"input": c.in}), 422)
	}
	if len(f.model.Calls) != 0 {
		t.Fatal("invalid inputs reached backend")
	}
}
func TestDiagnosticDownload(t *testing.T) {
	f := setupDomains(t)
	_, path := paths("system.diagnostics.export")
	res := check(t, f.req("POST", path, f.admin, "", M{"input": M{}}), 200)
	download := "/artifacts/" + res["id"].(string)
	if w := f.req("GET", download, f.admin, "", nil); w.Code != 200 || w.Body.String() != string(f.model.Report.Bytes) {
		t.Fatal("missing diagnostic artifact")
	}
	check(t, f.req("GET", download, f.reader, "", nil), 403)
	f.state.Tokens[0].Targets = []string{"share:media"}
	f.save()
	check(t, f.req("GET", download, f.admin, "", nil), 403)
}
func TestCredentialReferenceScope(t *testing.T) {
	f := setupDomains(t)
	id := "identity.credential.set"
	f.model.Versions["user:bob"] = "1"
	in := M{"target": "bob", "credential_ref": check(t, f.req("POST", "/credentials", f.admin, "", M{"action": id, "target": "user:alice", "secret": mockSecret}), 200)["ref"]}
	if f.domainApply(id, in, f.domainPlan(id, in), disk.ID())["status"] != "failed" || f.model.Calls["credential"] != 0 {
		t.Fatal("credential bound to wrong user")
	}
	in["target"] = "alice"
	p := f.domainPlan(id, in)
	if f.domainApply(id, in, p, disk.ID())["status"] != "succeeded" {
		t.Fatal("expected scoped reference to work")
	}
	if f.domainApply(id, in, f.domainPlan(id, in), disk.ID())["status"] != "failed" || f.model.Calls["credential"] != 1 {
		t.Fatal("reference replay")
	}
}
