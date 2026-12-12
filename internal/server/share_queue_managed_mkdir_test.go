package server

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func TestManagedMkdirEnqueueAndStart(t *testing.T) {
	const enqueue = "shares.jobs.enqueue"
	f, in := prepareQueuedMkdir(t, stockMkdirRow)
	delete(f.model.Tasks, "file.manager.jobs")
	delete(in, "job")
	in["generation"] = readQueueFixture(t, f)["generation"]
	pre, where := paths(enqueue)
	plan := f.domainPlan(enqueue, in)
	for _, tc := range []struct{ actions, keys []string }{
		{[]string{enqueue}, []string{"host", "share:media"}},
		{[]string{queueMkdirCreate}, []string{"host", "share:media"}},
		{[]string{enqueue, queueMkdirCreate}, []string{"share:media"}},
		{[]string{enqueue, queueMkdirCreate}, []string{"host"}},
		{[]string{enqueue, queueMkdirCreate}, []string{"host", "share:backup"}},
	} {
		f.state.Tokens[0].Actions, f.state.Tokens[0].Targets = tc.actions, tc.keys
		f.save()
		check(t, f.req("POST", pre, f.admin, "", M{"action": enqueue, "input": in}), 403)
		check(t, f.req("POST", where, f.admin, "denied", M{"input": in, "plan": plan}), 403)
	}
	f.state.Tokens[0].Actions = []string{enqueue, queueMkdirStart, queueMkdirCreate, "shares.jobs.queue.get"}
	f.state.Tokens[0].Targets = []string{"host", "share:media", "share:backup"}
	f.save()
	// Both the active job and the PID file independently prevent enqueue.
	for _, k := range []string{"file.manager.active", "file.manager.pid"} {
		f.model.Tasks[k] = "occupied"
		if w := f.req("POST", pre, f.admin, "", M{"action": enqueue, "input": in}); w.Code < 400 {
			t.Fatal("queued despite", k)
		}
		delete(f.model.Tasks, k)
	}
	if f.model.Tasks["file.manager.jobs"] != "" || f.model.Calls[enqueue] != 0 {
		t.Fatal("denied or busy request changed the queue")
	}
	ev := applyQueueRequest(t, f, enqueue, in, "managed-mkdir-enqueue")
	r := f.model.Tasks["file.manager.jobs"]
	q := readQueueFixture(t, f)
	jobs := q["items"].([]any)
	if len(jobs) != 1 || jobs[0].(M)["operation"] != "mkdir" || jobs[0].(M)["id"] != ev["ref"] || ev["ref"] != disk.Hash([]byte(strings.TrimSuffix(r, "\n"))) {
		t.Fatal("queue identity mismatch", ev, q)
	}
	if _, ok := f.model.Directories["media/drafts/new folder"]; ok {
		t.Fatal("enqueue created the requested directory")
	}
	var row struct {
		Action         int
		Source, Target string
	}
	if json.Unmarshal([]byte(r), &row) != nil || row.Action != 0 || !strings.HasPrefix(row.Source, "/synthetic/queue/") || !strings.HasSuffix(row.Source, "/root") || row.Target != "new-directory" || strings.Contains(r, "drafts") || strings.Contains(r, "new folder") {
		t.Fatal("private queued row exposed the user destination")
	}
	values := ev["values"].(M)
	if values["state"] != "queued" || values["generation"] != q["generation"] || values["job"] != ev["ref"] || values["mode"] != nil || f.model.Calls[enqueue] != 1 {
		t.Fatal("incorrect enqueue or replay evidence", ev)
	}
	start := maps.Clone(in)
	start["generation"], start["job"] = q["generation"], ev["ref"]
	again := maps.Clone(start)
	delete(again, "job")
	if w := f.req("POST", pre, f.admin, "", M{"action": enqueue, "input": again}); w.Code < 400 {
		t.Fatal("accepted a second queued mkdir")
	}
	startPre, _ := paths(queueMkdirStart)
	for _, field := range []string{"path", "share"} {
		mismatch := maps.Clone(start)
		if field == "share" {
			mismatch[field] = "backup"
			mismatch["path"] = "other"
		} else {
			mismatch[field] = "drafts/other"
		}
		if w := f.req("POST", startPre, f.admin, "", M{"action": queueMkdirStart, "input": mismatch}); w.Code < 400 {
			t.Fatal("accepted another bound destination")
		}
	}
	if f.model.Tasks["file.manager.jobs"] != r || f.model.Calls[queueMkdirStart] != 0 {
		t.Fatal("failed starts changed queued row")
	}
	ev = applyQueueRequest(t, f, queueMkdirStart, start, "managed-mkdir-start")
	v := ev["values"].(M)
	if v["state"] != "created" || ev["ref"] != start["job"] || v["mode"] != "777" || v["uid"] != "99" || v["gid"] != "100" {
		t.Fatal("missing directory receipt", ev)
	}
	if entries, ok := f.model.Directories["media/drafts/new folder"]; !ok || len(entries) != 0 || f.model.Tasks["file.manager.jobs"] != "" || f.model.Calls[queueMkdirStart] != 1 {
		t.Fatal("start failed to create exactly one directory")
	}
}

func TestManagedMkdirEnqueueInput(t *testing.T) {
	f, in := prepareQueuedMkdir(t, stockMkdirRow)
	delete(in, "job")
	pre, _ := paths("shares.jobs.enqueue")
	for _, extra := range []M{{"job": strings.Repeat("0", 64)}, {"source": "flash_config"}, {"pattern": "*"}, {"path": "../elsewhere"}, {"path": ""}, {"operation": "search"}} {
		bad := maps.Clone(in)
		maps.Copy(bad, extra)
		check(t, f.req("POST", pre, f.admin, "", M{"action": "shares.jobs.enqueue", "input": bad}), 422)
	}
	if f.model.Calls["shares.jobs.enqueue"] != 0 || f.model.Tasks["file.manager.jobs"] != stockMkdirRow {
		t.Fatal("invalid shape changed the queue")
	}
}
