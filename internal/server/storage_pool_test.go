package server

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
)

type poolFixture struct {
	adapters.Storage
	generation, disk, pool, operation string
	currentRun, observedRun, state    string
	probes, reads, changes            int
}

func (f *poolFixture) PoolVersion(_ context.Context, _ string, disk, pool, op string) (string, error) {
	f.probes++
	f.disk, f.pool, f.operation = disk, pool, op
	return f.generation, nil
}
func (f *poolFixture) PoolStatus(_ context.Context, _ string, disk, pool, op string) (adapters.Fields, error) {
	f.reads++
	return adapters.Fields{Values: map[string]string{"disk": disk, "pool": pool, "operation": op, "state": f.state}}, nil
}
func (f *poolFixture) ChangePool(_ context.Context, action, disk, pool, op, dir, id, version string) (string, adapters.Reference, error) {
	f.changes++
	if disk != f.disk || pool != f.pool || op != f.operation || version != f.generation || dir == "" || id == "" {
		return "failed", adapters.Reference{}, adapters.ErrNotApplied
	}
	f.currentRun, f.observedRun = id, id
	if strings.HasSuffix(action, ".start") {
		f.state = "running"
	} else {
		f.state = "succeeded"
	}
	return f.state, adapters.Reference{Ref: id, Values: map[string]string{"state": f.state}}, nil
}
func (f *poolFixture) ObservePool(_ context.Context, dir, id string) (string, adapters.Reference, error) {
	if dir == "" || id != f.currentRun {
		return "unknown", adapters.Reference{}, nil
	}
	return f.state, adapters.Reference{Ref: f.observedRun, Values: map[string]string{"state": f.state}}, nil
}

func init() {
	for _, a := range catalog.Actions {
		if catalog.StoragePoolAction(a.ID) {
			domainWorkflowTests[a.ID] = func(t *testing.T) { testPoolGateway(t, a) }
		}
	}
}

func testPoolGateway(t *testing.T, a catalog.Action) {
	if a.ID == catalog.PoolConvert || catalog.PoolScheduleAction(a.ID) {
		testPoolPolicyChange(t, a)
		return
	}
	f := setupDomains(t)
	f.s.Exec = f.exec
	b := &poolFixture{Storage: f.s.Storage, generation: "serial+filesystem-v1", state: "idle"}
	f.s.Storage = b
	planPath, applyPath := paths(a.ID)
	in := M{"target": "serial-1", "pool": "cache"}
	op := "scrub"
	if strings.Contains(a.ID, ".balance.") {
		op = "balance"
	}
	if a.Target == "pool" {
		in["operation"] = "balance"
		op = "balance"
	}
	if a.ID == "storage.disk.zfs.upgrade" {
		in["confirm"] = true
		op = "upgrade"
	}
	body := M{"input": in}
	path := applyPath
	if a.Preflight {
		path = planPath
		body["action"] = a.ID
	}
	for _, allowed := range []string{"disk:serial-1", "pool:cache"} {
		f.state.Tokens[0].Targets = []string{allowed}
		f.save()
		check(t, f.req("POST", path, f.admin, "", body), 403)
	}
	if b.probes+b.changes+b.reads != 0 {
		t.Fatal("partial authorization contacted native filesystem")
	}
	f.state.Tokens[0].Targets = []string{"disk:serial-1", "pool:cache"}
	f.save()
	in["argv"] = []string{"/usr/bin/printf", "bad"}
	check(t, f.req("POST", path, f.admin, "", body), 422)
	delete(in, "argv")
	if a.ID == "storage.disk.zfs.upgrade" {
		in["confirm"] = false
		check(t, f.req("POST", path, f.admin, "", body), 422)
		in["confirm"] = true
	}
	if !a.Preflight {
		for _, selector := range []string{"target", "pool"} {
			prior := in[selector]
			delete(in, selector)
			got := check(t, f.req("POST", path, f.admin, "", body), 200)["values"].(M)
			if got["state"] != "idle" || got["operation"] != op {
				t.Fatal("missing scoped progress")
			}
			in[selector] = prior
		}
		return
	}
	stale := f.domainPlan(a.ID, in)
	b.generation = "replacement-filesystem"
	check(t, f.req("POST", applyPath, f.admin, "stale", M{"plan": stale, "input": in}), 409)
	if b.changes != 0 {
		t.Fatal("replacement filesystem mutated")
	}
	plan := f.domainPlan(a.ID, in)
	result := f.domainApply(a.ID, in, plan, "work")
	if b.disk != "serial-1" || b.pool != "cache" || b.operation != op || b.changes != 1 {
		t.Fatal("incorrect native dispatch")
	}
	expect := "succeeded"
	if strings.HasSuffix(a.ID, ".start") {
		expect = "running"
	}
	if result["status"] != expect {
		t.Fatalf("got status %v, want %s", result["status"], expect)
	}
	if !reflect.DeepEqual(result["targets"], []any{"disk:serial-1", "pool:cache"}) {
		t.Fatal("receipt missing authorized selectors")
	}
	if expect == "running" {
		b.observedRun = "other-run"
		b.state = "succeeded"
		got := check(t, f.req("GET", "/runs/by-request/work", f.admin, "", nil), 200)
		if got["status"] != "unknown" {
			t.Fatal("accepted another task as completion")
		}
		b.observedRun = b.currentRun
	}
	updated := f.domainApply(a.ID, in, plan, "work")
	if updated["status"] != "succeeded" || updated["id"] != result["id"] || b.changes != 1 || len(f.exec.Calls) != 0 {
		t.Fatal("lost same-task evidence or redispatched job")
	}
}

func TestPoolActionSelectorCompatibility(t *testing.T) {
	a, _ := catalog.Find("storage.pool.maintenance", "start")
	for _, tc := range []struct {
		in   M
		want []string
	}{
		{M{"target": "serial-1"}, []string{"disk:serial-1"}},
		{M{"pool": "cache"}, []string{"pool:cache"}},
		{M{"target": "serial-1", "pool": "cache"}, []string{"disk:serial-1", "pool:cache"}},
	} {
		keys, err := a.Targets(tc.in)
		if err != nil || !reflect.DeepEqual(keys, tc.want) {
			t.Fatal("invalid selector binding")
		}
	}
	for _, bad := range []M{{}, {"pool": "../cache"}, {"pool": "cache", "operation": "repair"}} {
		if _, err := a.Targets(bad); err == nil {
			t.Fatal("accepted invalid pool operation")
		}
	}
}

func TestPoolTaskLifecycle(t *testing.T) {
	f := setupDomains(t)
	f.model.Versions["pool:cache"] = "generation"
	f.state.Tokens[0].Targets = []string{"pool:cache"}
	f.save()
	in := M{"pool": "cache"}
	const start = "storage.pool.maintenance.start"
	rec := f.domainApply(start, in, f.domainPlan(start, in), "scrub")
	if rec["status"] != "running" || f.model.Tasks["cache"] != rec["id"] {
		t.Fatal("no running native task")
	}
	_, statusPath := paths("storage.pool.maintenance.status")
	read := func() M { return check(t, f.req("POST", statusPath, f.admin, "", M{"input": in}), 200)["values"].(M) }
	if got := read(); got["state"] != "running" || got["operation"] != "scrub" {
		t.Fatal("active scrub missing from status")
	}
	const stop = "storage.pool.maintenance.stop"
	ack := f.domainApply(stop, in, f.domainPlan(stop, in), "cancel")
	if ack["status"] != "succeeded" || read()["state"] != "idle" {
		t.Fatal("cancellation unverified")
	}
	res := check(t, f.req("GET", "/runs/by-request/scrub", f.admin, "", nil), 200)
	if res["status"] != "failed" || res["id"] != rec["id"] || f.model.Calls["maintenance"] != 2 {
		t.Fatal("cancel lost original task outcome")
	}
}

func testPoolPolicyChange(t *testing.T, a catalog.Action) {
	f := setupDomains(t)
	f.model.Versions["pool:cache"] = "original-v1"
	in := M{"pool": "cache"}
	if a.ID == catalog.PoolConvert {
		in["profile"] = "raid1"
		in["confirm"] = true
	} else {
		in["mode"] = "weekly"
		in["day"] = 2
		in["hour"] = 3
		in["minute"] = 35
		if strings.Contains(a.ID, "balance") {
			in["usage"] = 0
		}
	}
	planPath, applyPath := paths(a.ID)
	preflight := func(code int) { check(t, f.req("POST", planPath, f.admin, "", M{"action": a.ID, "input": in}), code) }
	f.state.Tokens[0].Targets = []string{"disk:serial-1"}
	f.save()
	preflight(403)
	if len(f.model.Calls) != 0 {
		t.Fatal("disk-only grant reached pool")
	}
	f.state.Tokens[0].Targets = []string{"pool:cache"}
	f.save()
	in["target"] = "serial-1"
	preflight(422)
	delete(in, "target")
	if a.ID == catalog.PoolConvert {
		in["profile"] = "invalid"
		preflight(422)
		in["profile"] = "raid1"
		// A profile conversion rewrites every block group: without an explicit
		// confirm the plan is rejected before the backend is touched (P1#12).
		in["confirm"] = false
		preflight(422)
		delete(in, "confirm")
		preflight(422)
		in["confirm"] = true
	} else {
		in["minute"] = 31
		preflight(422)
		in["minute"] = 35
	}
	if len(f.model.Calls) != 0 {
		t.Fatal("invalid pool configuration reached backend")
	}
	p := f.domainPlan(a.ID, in)
	f.model.Versions["pool:cache"] = "replacement-v2"
	check(t, f.req("POST", applyPath, f.admin, "stale", M{"plan": p, "input": in}), 409)
	p = f.domainPlan(a.ID, in)
	got := f.domainApply(a.ID, in, p, "configured")
	ev := got["results"].([]any)[0].(M)["evidence"].(M)
	if a.ID == catalog.PoolConvert {
		if got["status"] != "running" || ev["ref"] != got["id"] || f.model.Tasks["cache"] != got["id"] {
			t.Fatal("missing conversion task")
		}
	} else {
		cfg := ev["values"].(M)
		if got["status"] != "succeeded" || cfg["pool"] != "cache" || cfg["day"] != "2" || cfg["min"] != "35" || cfg["hour"] != "3" || f.model.Tasks[a.ID+":cache"] != ev["ref"] {
			t.Fatal("pool schedule readback mismatch")
		}
		if strings.Contains(a.ID, "balance") && cfg["usage"] != "0" {
			t.Fatal("explicit zero usage was defaulted")
		}
	}
	f.domainApply(a.ID, in, p, "configured")
	if f.model.Calls["poolSchedule"]+f.model.Calls["maintenance"] != 1 {
		t.Fatal("replayed pool write")
	}
}
