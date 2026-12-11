package server

import (
	"maps"
	"reflect"
	"strings"
	"testing"
)

func readQueueFixture(t *testing.T, f *domainsFixture) M {
	t.Helper()
	_, where := paths("shares.jobs.queue.get")
	return check(t, f.req("POST", where, f.admin, "", M{"input": M{}}), 200)
}

func TestShareQueueDoesNotExposeUnscopedPaths(t *testing.T) {
	f := setupDomains(t)
	// The queue is host-wide. Even an authorized read returns references and
	// operation types without revealing paths or a user-entered title.
	f.model.Tasks["file.manager.jobs"] = `{"task":"private-label","action":8,"source":"/mnt/user/secret/source","target":"/mnt/user/secret-target/"}` + "\n"
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	_, where := paths("shares.jobs.queue.get")
	r := f.req("POST", where, f.admin, "", M{"input": M{}})
	q := check(t, r, 200)
	if len(q["items"].([]any)) != 1 {
		t.Fatal("expected one queued job")
	}
	for _, private := range []string{"private-label", "/mnt/", "secret", "source", "target/"} {
		if strings.Contains(r.Body.String(), private) {
			t.Fatalf("queue exposed native metadata %q", private)
		}
	}
}

func init() {
	domainWorkflowTests["shares.jobs.enqueue"] = testShareQueueEnqueue
	domainWorkflowTests["shares.jobs.start"] = testShareQueueStart
}

func queueSearchInput(t *testing.T, f *domainsFixture, share, pattern string) M {
	t.Helper()
	in := M{"generation": readQueueFixture(t, f)["generation"], "operation": "search", "pattern": pattern}
	if share == "" {
		in["source"] = "flash_config"
	} else {
		in["share"] = share
	}
	return in
}

func applyQueueRequest(t *testing.T, f *domainsFixture, action string, in M, key string) M {
	t.Helper()
	plan := f.domainPlan(action, in)
	result := f.domainApply(action, in, plan, key)
	if result["status"] != "succeeded" {
		t.Fatalf("unexpected queue receipt %v", result)
	}
	replay := f.domainApply(action, in, plan, key)
	if !reflect.DeepEqual(result, replay) {
		t.Fatal("same request returned a different receipt")
	}
	return result["results"].([]any)[0].(M)["evidence"].(M)
}

func assertQueueScope(t *testing.T, f *domainsFixture, action string, in M) {
	t.Helper()
	before := maps.Clone(f.model.Calls)
	pre, _ := paths(action)
	for _, keys := range [][]string{{"share:media"}, {"host"}, {"host", "share:backup"}} {
		f.state.Tokens[0].Targets = keys
		f.save()
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
	}
	if !maps.Equal(before, f.model.Calls) {
		t.Fatal("incomplete host/share grants reached queue")
	}
	f.state.Tokens[0].Targets = []string{"host", "share:media"}
	f.save()
}

func testShareQueueEnqueue(t *testing.T) {
	f := setupDomains(t)
	const action = "shares.jobs.enqueue"
	in := queueSearchInput(t, f, "media", "*.flac")
	assertQueueScope(t, f, action, in)
	pre, where := paths(action)
	for _, invalid := range []M{
		{"generation": in["generation"], "operation": "delete", "share": "media", "pattern": "*.flac"},
		{"generation": in["generation"], "operation": "search", "source": "flash_config", "share": "media", "pattern": "*.flac"},
		{"generation": in["generation"], "operation": "search", "source": "/boot", "pattern": "*.flac"},
		{"generation": in["generation"], "operation": "search", "share": "media", "pattern": "../outside"},
		{"operation": "search", "share": "media", "pattern": "*.flac"},
	} {
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": invalid}), 422)
	}
	stale := f.domainPlan(action, in)
	f.model.Tasks["file.manager.jobs"] = "{\"action\":8,\"source\":\"/mnt/user/backup/demo\"}\n"
	unchanged := f.model.Tasks["file.manager.jobs"]
	check(t, f.req("POST", where, f.admin, "stale", M{"plan": stale, "input": in}), 409)
	if f.model.Calls[action] != 0 || f.model.Tasks["file.manager.jobs"] != unchanged {
		t.Fatal("stale queue appended a record")
	}
	in["generation"] = readQueueFixture(t, f)["generation"]
	evidence := applyQueueRequest(t, f, action, in, "enqueue")
	queue := readQueueFixture(t, f)
	rows := queue["items"].([]any)
	if len(rows) != 2 || rows[1].(M)["operation"] != "search" || rows[1].(M)["id"] != evidence["ref"] || f.model.Calls[action] != 1 {
		t.Fatalf("request did not append exactly one observed job: %v", queue)
	}
	values := evidence["values"].(M)
	if values["state"] != "queued" || values["job"] != evidence["ref"] || values["generation"] != queue["generation"] {
		t.Fatalf("unbound enqueue receipt: %v", values)
	}
	if !strings.HasPrefix(f.model.Tasks["file.manager.jobs"], unchanged) {
		t.Fatal("unrelated queued record was modified")
	}
	// The only host-only source is the named flash configuration root.
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	in = queueSearchInput(t, f, "", "*.cfg")
	applyQueueRequest(t, f, action, in, "flash")
	if len(readQueueFixture(t, f)["items"].([]any)) != 3 || f.model.Calls[action] != 2 {
		t.Fatal("host-only flash search was not queued")
	}
}

func testShareQueueStart(t *testing.T) {
	f := setupDomains(t)
	const action = "shares.jobs.start"
	applyQueueRequest(t, f, "shares.jobs.enqueue", queueSearchInput(t, f, "media", "*.flac"), "first")
	applyQueueRequest(t, f, "shares.jobs.enqueue", queueSearchInput(t, f, "", "*.cfg"), "second")
	f.model.Directories["backup/."] = []string{}
	applyQueueRequest(t, f, "shares.jobs.enqueue", queueSearchInput(t, f, "backup", "*.bak"), "third")
	q := readQueueFixture(t, f)
	rows := q["items"].([]any)
	first, second := rows[0].(M)["id"], rows[1].(M)["id"]
	in := M{"generation": q["generation"], "operation": "search", "share": "media", "pattern": "*.flac", "job": first}
	assertQueueScope(t, f, action, in)
	pre, where := paths(action)
	before := f.model.Tasks["file.manager.jobs"]
	_, tail, _ := strings.Cut(before, "\n")
	// A matching digest alone cannot authorize a different scope or pattern.
	for _, wrong := range []M{
		{"generation": q["generation"], "operation": "search", "pattern": "*.flac", "source": "flash_config", "job": first},
		{"generation": q["generation"], "operation": "search", "pattern": "*.cfg", "source": "flash_config", "job": second},
		{"generation": q["generation"], "operation": "search", "pattern": "*.jpg", "share": "media", "job": first},
	} {
		w := f.req("POST", pre, f.admin, "", M{"action": action, "input": wrong})
		if w.Code < 400 {
			t.Fatalf("mismatched head accepted for dispatch: %v", wrong)
		}
	}
	origin := f.model.Versions["share:media"]
	f.model.Versions["share:media"] = "recreated-share"
	if w := f.req("POST", pre, f.admin, "", M{"action": action, "input": in}); w.Code < 400 {
		t.Fatal("job transferred to a replacement share")
	}
	f.model.Versions["share:media"] = origin
	f.model.Fail["file.manager.worker"] = true
	if w := f.req("POST", pre, f.admin, "", M{"action": action, "input": in}); w.Code < 400 {
		t.Fatal("start accepted a missing file-manager consumer")
	}
	delete(f.model.Fail, "file.manager.worker")
	for _, busy := range []string{"file.manager.active", "file.manager.pid"} {
		f.model.Tasks[busy] = "occupied"
		if w := f.req("POST", pre, f.admin, "", M{"action": action, "input": in}); w.Code < 400 {
			t.Fatal("active worker was replaced")
		}
		delete(f.model.Tasks, busy)
	}
	stale := f.domainPlan(action, in)
	f.model.Tasks["file.manager.jobs"] += "{\"action\":8,\"source\":\"/mnt/user/other/demo\"}\n"
	check(t, f.req("POST", where, f.admin, "stale", M{"plan": stale, "input": in}), 409)
	if f.model.Calls[action] != 0 {
		t.Fatal("stale plan dispatched a job")
	}
	f.model.Tasks["file.manager.jobs"] = before
	e := applyQueueRequest(t, f, action, in, "start")
	after := readQueueFixture(t, f)
	remaining := after["items"].([]any)
	values := e["values"].(M)
	if values["state"] != "published" || values["job"] != first || values["generation"] != after["generation"] {
		t.Fatalf("unbound start receipt: %v", values)
	}
	if e["ref"] != first || !reflect.DeepEqual(remaining, rows[1:]) || f.model.Tasks["file.manager.jobs"] != tail || f.model.Calls[action] != 1 {
		t.Fatalf("queue dispatch did not consume exactly one job: %v %v", e, after)
	}
	_, activePath := paths("shares.jobs.active.get")
	active := check(t, f.req("POST", activePath, f.admin, "", M{"input": M{}}), 200)["values"].(M)
	if active["job"] != first || active["operation"] != "search" || active["cancellable"] != "false" {
		t.Fatalf("incorrect active job evidence: %v", active)
	}
	cancelPath, _ := paths("shares.jobs.cancel")
	if w := f.req("POST", cancelPath, f.admin, "", M{"action": "shares.jobs.cancel", "input": M{"job": first}}); w.Code < 400 {
		t.Fatal("unobserved worker advertised as cancellable")
	}

	// The remaining head requires a fresh request. Even a fully authorized
	// caller cannot publish it while the first search is still active.
	next := M{"source": "flash_config", "generation": after["generation"], "operation": "search", "pattern": "*.cfg", "job": second}
	if w := f.req("POST", pre, f.admin, "", M{"action": action, "input": next}); w.Code < 400 {
		t.Fatal("overwrote the active search")
	}
	delete(f.model.Tasks, "file.manager.active")
	secondEvidence := applyQueueRequest(t, f, action, next, "start-next")
	last := readQueueFixture(t, f)
	if secondEvidence["ref"] != second || !reflect.DeepEqual(last["items"], rows[2:]) || f.model.Calls[action] != 2 {
		t.Fatal("second dispatch changed the final job")
	}
	denied := M{"share": "backup", "generation": last["generation"], "operation": "search", "pattern": "*.bak", "job": rows[2].(M)["id"]}
	check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": denied}), 403)

}

func TestShareQueueDispatchRejectsUnboundNativeRow(t *testing.T) {
	f := setupDomains(t)
	const raw = `{"action":15,"source":"/boot/config","target":"*.cfg","task":"search"}` + "\n"
	f.model.Tasks["file.manager.jobs"] = raw
	q := readQueueFixture(t, f)
	in := M{"generation": q["generation"], "job": q["items"].([]any)[0].(M)["id"], "source": "flash_config", "operation": "search", "pattern": "*.cfg"}
	pre, _ := paths("shares.jobs.start")
	w := f.req("POST", pre, f.admin, "", M{"action": "shares.jobs.start", "input": in})
	if w.Code < 400 || f.model.Tasks["file.manager.jobs"] != raw || f.model.Tasks["file.manager.active"] != "" || f.model.Calls["shares.jobs.start"] != 0 {
		t.Fatal("unbound pre-existing row advanced into active state")
	}
}

func TestShareQueueDispatchImportsStockSearch(t *testing.T) {
	f := setupDomains(t)
	const head = `{"action":15,"title":"Search","source":"\/boot\/config","target":"*.cfg","H":"","sparse":"","exist":"--ignore-existing","zfs":"","task":"Search"}` + "\n"
	const tail = `{"action":8,"source":"/mnt/user/backup/example","target":"/mnt/user/archive/"}` + "\n"
	f.model.Tasks["file.manager.jobs"] = head + tail
	q := readQueueFixture(t, f)
	job := q["items"].([]any)[0].(M)["id"]
	in := M{"generation": q["generation"], "job": job, "source": "flash_config", "operation": "search", "pattern": "*.cfg"}
	out := applyQueueRequest(t, f, "shares.jobs.start", in, "native-search")
	if out["ref"] != job || out["values"].(M)["state"] != "published" || f.model.Tasks["file.manager.jobs"] != tail {
		t.Fatal(out)
	}
}

func TestShareQueueRejectsAmbiguousHead(t *testing.T) {
	f := setupDomains(t)
	applyQueueRequest(t, f, "shares.jobs.enqueue", queueSearchInput(t, f, "media", "*.flac"), "seed")
	original := f.model.Tasks["file.manager.jobs"]
	before := original + `{"action":8,"source":"/mnt/user/backup/example"}` + "\n  " + original
	f.model.Tasks["file.manager.jobs"] = before
	q := readQueueFixture(t, f)
	rows := q["items"].([]any)
	if len(rows) != 3 || rows[0].(M)["id"] != rows[2].(M)["id"] {
		t.Fatal("invalid duplicate-job fixture")
	}
	const action = "shares.jobs.start"
	in := M{"share": "media", "operation": "search", "pattern": "*.flac", "job": rows[0].(M)["id"], "generation": q["generation"]}
	pre, _ := paths(action)
	w := f.req("POST", pre, f.admin, "", M{"action": action, "input": in})
	if w.Code < 400 || f.model.Tasks["file.manager.active"] != "" || f.model.Tasks["file.manager.jobs"] != before || f.model.Calls[action] != 0 {
		t.Fatal("ambiguous head reached dispatch")
	}
}
