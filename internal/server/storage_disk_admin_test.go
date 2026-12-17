package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"testing"

	"github.com/lrvy/unraid-cli/internal/runs"
)

type diskAdminCase struct {
	action, key          string
	input, invalid, want M
}

func init() {
	for _, tc := range []diskAdminCase{
		{"storage.disk.smart.test.start", "disk:serial-1", M{"target": "serial-1", "test": "short"}, M{"target": "serial-1", "test": "offline"}, M{"state": "running", "test": "short", "disk_id": "serial-1"}},
		{"storage.disk.smart.test.abort", "disk:serial-1", M{"target": "serial-1"}, M{"target": "serial-1", "test": "short"}, M{"state": "aborted", "disk_id": "serial-1"}},
		{"storage.disk.smart.settings.update", "disk:serial-1", M{"target": "disk:serial-1", "hotTemp": "42", "maxTemp": "55"}, M{"target": "serial-1", "hotTemp": "42"}, M{"hotTemp": "42", "maxTemp": "55"}},
		{"storage.disk.settings.update", "disk:serial-1", M{"target": "serial-1", "comment": "cold disk"}, M{"target": "serial-1", "warning": "101"}, M{"comment": "cold disk"}},
		{"storage.disk.settings.global.update", "host", M{"spindownDelay": "30", "md_scheduler": "bfq"}, M{"spindownDelay": "14"}, M{"spindownDelay": "30", "md_scheduler": "bfq"}},
		{"storage.trim.settings.update", "host", M{"mode": "hourly", "interval_hours": 4}, M{"mode": "hourly", "interval_hours": 5}, M{"mode": "1", "hour": "*/4", "min": "0"}},
		{"storage.parity.schedule.update", "host", M{"mode": "weekly", "hour": 2, "minute": 30, "days": "0", "correct": false}, M{"mode": "weekly", "hour": 2, "minute": 5, "days": "0", "correct": false}, M{"mode": "2", "hour": "30 2", "day": "0", "write": "NOCORRECT", "cumulative": ""}},
	} {
		domainWorkflowTests[tc.action] = func(t *testing.T) { testDiskAdminAction(t, tc) }
	}
	domainWorkflowTests["storage.trim.run"] = testDiskTrimHTTP
}

func adminReceipt(t *testing.T, r M, key, status string) M {
	t.Helper()
	rows, ok := r["results"].([]any)
	if !ok || len(rows) != 1 || r["status"] != status || !reflect.DeepEqual(r["targets"], []any{key}) {
		t.Fatalf("invalid %s run: %#v", status, r)
	}
	row, ok := rows[0].(M)
	if !ok || row["target"] != key || row["status"] != status {
		t.Fatalf("invalid scoped result %#v", row)
	}
	ev, ok := row["evidence"].(M)
	ref, hasRef := ev["ref"].(string)
	if !ok || !hasRef || ref == "" {
		t.Fatalf("missing receipt %#v", row)
	}
	return ev
}

func checkDiskAdminPlan(t *testing.T, f *domainsFixture, id, key string) {
	t.Helper()
	saved, err := f.s.plans.Get(id)
	if err != nil || !reflect.DeepEqual(saved.Targets, []string{key}) || len(saved.Versions) != 1 || saved.Versions[key] == "" {
		t.Fatalf("plan lacks the stable target and its native generation: %+v, %v", saved.Targets, err)
	}
}

func testDiskAdminAction(t *testing.T, tc diskAdminCase) {
	t.Helper()
	f := setupDomains(t)
	if tc.action == "storage.disk.smart.test.abort" {
		f.model.Tasks["smart:disk:serial-1"] = "running"
	}
	planPath, applyPath := paths(tc.action)
	request := M{"action": tc.action, "input": tc.input}
	check(t, f.req("POST", planPath, f.reader, "", request), 403)
	f.state.Tokens[0].Actions = []string{tc.action}
	f.state.Tokens[0].Targets = []string{"disk:other"}
	f.save()
	check(t, f.req("POST", planPath, f.admin, "", request), 403)
	f.state.Tokens[0].Targets = []string{tc.key}
	f.save()
	check(t, f.req("POST", planPath, f.admin, "", M{"action": tc.action, "input": tc.invalid}), 422)
	if tc.key == "disk:serial-1" && tc.action != "storage.disk.smart.settings.update" {
		alias := maps.Clone(tc.input)
		alias["target"] = "sdb"
		check(t, f.req("POST", planPath, f.admin, "", M{"action": tc.action, "input": alias}), 403)
	}
	if len(f.model.Calls) != 0 {
		t.Fatal("invalid input or unauthorized scope reached adapter", f.model.Calls)
	}
	stale := f.domainPlan(tc.action, tc.input)
	checkDiskAdminPlan(t, f, stale, tc.key)
	f.model.Versions[tc.key] = "changed"
	check(t, f.req("POST", applyPath, f.admin, "stale", M{"plan": stale, "input": tc.input}), 409)
	if f.model.Calls[tc.action] != 0 {
		t.Fatal("stale request dispatched")
	}
	plan := f.domainPlan(tc.action, tc.input)
	run := f.domainApply(tc.action, tc.input, plan, "storage-work")
	evidence := adminReceipt(t, run, tc.key, "succeeded")
	if !reflect.DeepEqual(evidence["values"], tc.want) {
		t.Fatalf("wrong readback %#v, want %#v", evidence["values"], tc.want)
	}
	modelKey := tc.action + ":" + tc.key
	if tc.action == "storage.parity.schedule.update" || tc.action == "storage.trim.settings.update" {
		modelKey = tc.action
	}
	var observed M
	if json.Unmarshal([]byte(f.model.Tasks[modelKey]), &observed) != nil || !reflect.DeepEqual(observed, tc.want) {
		t.Fatal("receipt differs from saved native model", observed)
	}
	replay := f.domainApply(tc.action, tc.input, plan, "storage-work")
	if f.model.Calls[tc.action] != 1 || replay["id"] != run["id"] || !reflect.DeepEqual(replay["results"], run["results"]) {
		t.Fatal("replay changed or dispatched the operation", replay)
	}
}

func testDiskTrimHTTP(t *testing.T) {
	f := setupDomains(t)
	const action = "storage.trim.run"
	const key = "pool:cache"
	in := M{"target": "cache"}
	f.model.Versions[key] = "pool-uuid1"
	planPath, applyPath := paths(action)
	request := M{"action": action, "input": in}
	check(t, f.req("POST", planPath, f.reader, "", request), 403)
	f.state.Tokens[0].Actions = []string{action}
	f.state.Tokens[0].Targets = []string{"disk:cache"}
	f.save()
	check(t, f.req("POST", planPath, f.admin, "", request), 403)
	f.state.Tokens[0].Targets = []string{key}
	f.save()
	for _, bad := range []M{{}, {"target": "../cache"}, {"target": "cache", "path": "/mnt/other"}} {
		check(t, f.req("POST", planPath, f.admin, "", M{"action": action, "input": bad}), 422)
	}
	if len(f.model.Calls) != 0 {
		t.Fatal("unscoped TRIM contacted backend")
	}
	plan := f.domainPlan(action, in)
	checkDiskAdminPlan(t, f, plan, key)
	f.model.Versions[key] = "pool-uuid2"
	check(t, f.req("POST", applyPath, f.admin, "old-trim", M{"plan": plan, "input": in}), 409)
	if f.model.Calls[action] != 0 {
		t.Fatal("trimmed a replacement filesystem")
	}
	plan = f.domainPlan(action, in)
	run := f.domainApply(action, in, plan, "trim-work")
	id := run["id"].(string)
	ev := adminReceipt(t, run, key, "running")
	if ev["ref"] != id || f.model.Tasks["trim:"+id] != "pool-uuid2" || ev["values"].(M)["pool"] != "cache" {
		t.Fatal("TRIM run did not identify the selected filesystem")
	}
	// Another worker's completed observation cannot close this receipt.
	f.model.Tasks["trim.done:other"] = "100"
	again := f.domainApply(action, in, plan, "trim-work")
	adminReceipt(t, again, key, "running")
	if again["id"] != id || f.model.Calls[action] != 1 {
		t.Fatal("pending replay launched another operation")
	}
	installed := f.s.Adapters
	f.restart()
	f.s.Adapters = installed
	checkRunning := check(t, f.req("GET", "/runs/by-request/trim-work", f.admin, "", nil), 200)
	adminReceipt(t, checkRunning, key, "running")
	f.model.Tasks["trim.done:"+id] = "1048576"
	finished := check(t, f.req("GET", "/runs/by-request/trim-work", f.admin, "", nil), 200)
	ev = adminReceipt(t, finished, key, "succeeded")
	if ev["ref"] != id || ev["values"].(M)["bytes_trimmed"] != "1048576" {
		t.Fatal("missing native trim amount", ev)
	}
	stored, err := f.s.runs.Get(id)
	if err != nil || stored.Status != "succeeded" {
		t.Fatal("completion was not persisted", err)
	}
	delete(f.model.Tasks, "trim.done:"+id)
	f.restart()
	f.s.Adapters = installed
	replay := f.domainApply(action, in, plan, "trim-work")
	if replay["id"] != id || !reflect.DeepEqual(replay["results"], finished["results"]) || f.model.Calls[action] != 1 {
		t.Fatal("finished TRIM redispatched or lost evidence")
	}
}

func TestDiskAdminSMARTSettingsFieldScope(t *testing.T) {
	f := setupDomains(t)
	const action = "storage.disk.smart.settings.update"
	planPath, _ := paths(action)
	f.state.Tokens[0].Actions = []string{action}
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	for _, bad := range []M{{"hotTemp": "50"}, {"target": "host", "smDevice": "sdc"}, {"target": "host", "smPort1": "2"}, {"target": "host"}} {
		check(t, f.req("POST", planPath, f.admin, "", M{"action": action, "input": bad}), 422)
	}
	check(t, f.req("POST", planPath, f.admin, "", M{"action": action, "input": M{"target": "disk:serial-1", "hotTemp": "48"}}), 403)
	if len(f.model.Calls) != 0 {
		t.Fatal("mis-scoped fields reached backend", f.model.Calls)
	}
	in := M{"smSelect": "1", "smLevel": "1.05"}
	plan := f.domainPlan(action, in)
	run := f.domainApply(action, in, plan, "host-smart")
	if got := adminReceipt(t, run, "host", "succeeded")["values"]; !reflect.DeepEqual(got, in) {
		t.Fatal("wrong global SMART settings", got)
	}
	if f.model.Tasks[action+":disk:serial-1"] != "" {
		t.Fatal("host settings touched a per-disk record")
	}
}

func TestDiskSettingsPoolAuthorization(t *testing.T) {
	const action = "storage.disk.settings.update"
	f := setupDomains(t)
	planPath, applyPath := paths(action)
	in := M{"target": "serial-2", "pool": "fast", "members": []any{"serial-2", "serial-1"}, "compression": "on"}
	request := M{"action": action, "input": in}
	f.state.Tokens[0].Actions = []string{action}
	for _, keys := range [][]string{{"disk:serial-2", "disk:serial-1"}, {"disk:serial-2", "pool:fast"}, {"disk:serial-1", "pool:fast"}} {
		f.state.Tokens[0].Targets = keys
		f.save()
		check(t, f.req("POST", planPath, f.admin, "", request), 403)
	}
	f.state.Tokens[0].Targets = []string{"disk:serial-1", "disk:serial-2", "pool:fast"}
	f.save()
	for _, members := range [][]any{{"serial-1"}, {"serial-2", "serial-2"}} {
		bad := maps.Clone(in)
		bad["members"] = members
		check(t, f.req("POST", planPath, f.admin, "", M{"action": action, "input": bad}), 422)
	}
	if len(f.model.Calls) != 0 {
		t.Fatal("unscoped disk settings reached adapter")
	}
	f.model.Versions["disk:serial-2"] = "v2"
	f.model.Versions["pool:fast"] = "p1"
	plan := f.domainPlan(action, in)
	f.model.Versions["disk:serial-1"] = "changed"
	check(t, f.req("POST", applyPath, f.admin, "stale-pool-settings", M{"plan": plan, "input": in}), 409)
	plan = f.domainPlan(action, in)
	run := f.domainApply(action, in, plan, "disk-settings-pool")
	if !reflect.DeepEqual(run["dependencies"], []any{"disk:serial-1", "pool:fast"}) {
		t.Fatal("pool and sibling disk grants missing from receipt")
	}
	adminReceipt(t, run, "disk:serial-2", "succeeded")
	if f.model.Calls[action] != 1 || f.model.Tasks[action+":disk:serial-2"] == "" || f.model.Tasks[action+":disk:serial-1"] != "" {
		t.Fatal("pool settings dispatched to wrong disk or multiple times")
	}
	// Dependencies are not outcomes, but remain mandatory for both lookup routes.
	for _, narrowed := range [][]string{{"disk:serial-1", "disk:serial-2"}, {"pool:fast", "disk:serial-2"}} {
		f.state.Tokens[0].Targets = narrowed
		f.save()
		check(t, f.req("GET", "/runs/"+run["id"].(string), f.admin, "", nil), 403)
		check(t, f.req("GET", "/runs/by-request/disk-settings-pool", f.admin, "", nil), 403)
		check(t, f.req("POST", applyPath, f.admin, "disk-settings-pool", M{"input": in, "plan": plan}), 403)
	}
}

func TestDiskSettingsPoolReceiptLimit(t *testing.T) {
	const action = "storage.disk.settings.update"
	const maxMembers = 256
	f := setupDomains(t)
	members := make([]any, maxMembers)
	for i := range members {
		id := fmt.Sprintf("serial-%03d", i)
		members[i] = id
		f.model.Versions["disk:"+id] = "v1"
	}
	f.model.Versions["pool:fast"] = "v1"
	f.state.Tokens[0].Actions = []string{action}
	f.save()
	input := M{"target": members[64], "pool": "fast", "members": members, "compression": "on"}
	pre, apply := paths(action)
	bad := maps.Clone(input)
	bad["members"] = append(members, "one-too-many")
	check(t, f.req("POST", pre, f.admin, "", M{"input": bad, "action": action}), 422)
	check(t, f.req("POST", apply, f.admin, "oversize", M{"input": bad}), 422)
	if _, err := f.s.runs.Get(runs.ID("operator", "oversize")); !errors.Is(err, os.ErrNotExist) || len(f.model.Calls) != 0 {
		t.Fatal("oversized pool reached admission")
	}
	plan := f.domainPlan(action, input)
	saved, err := f.s.plans.Get(plan)
	if err != nil || len(saved.Targets) != maxMembers+1 || len(saved.Versions) != maxMembers+1 {
		t.Fatal("plan did not pin every dependency", err)
	}
	const key = "full-pool"
	run := f.domainApply(action, input, plan, key)
	adminReceipt(t, run, "disk:"+members[64].(string), "succeeded")
	if len(run["dependencies"].([]any)) != maxMembers || !reflect.DeepEqual(f.domainApply(action, input, plan, key), run) || f.model.Calls[action] != 1 {
		t.Fatal("full pool did not produce a replayable single-dispatch receipt")
	}
	// An abandoned write must not invent one outcome per grant either.
	rec, err := f.s.runs.Get(run["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	rec.Status, rec.Results = "pending", []runs.Result{}
	if err := f.s.runs.Save(rec); err != nil {
		t.Fatal(err)
	}
	got := check(t, f.req("GET", "/runs/by-request/"+key, f.admin, "", nil), 200)
	if got["status"] != "unknown" || !reflect.DeepEqual(got["results"], []any{M{"target": rec.Targets[0], "status": "unknown"}}) || !reflect.DeepEqual(got["dependencies"], run["dependencies"]) {
		t.Fatal("recovery reported dependencies as writes or lost grants")
	}
}
