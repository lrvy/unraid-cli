package server

import (
	"maps"
	"strings"
	"testing"
)

const managedUndo = "shares.jobs.undo"

func newManagedUndoFixture(t *testing.T) (*domainsFixture, M, string) {
	t.Helper()
	f, in := prepareQueuedMkdir(t, stockMkdirRow)
	delete(f.model.Tasks, "file.manager.jobs")
	delete(in, "job")
	in["generation"] = readQueueFixture(t, f)["generation"]
	e := applyQueueRequest(t, f, "shares.jobs.enqueue", in, "new-managed")
	in["job"] = e["ref"]
	in["generation"] = readQueueFixture(t, f)["generation"]
	in["confirm"] = true
	return f, in, f.model.Tasks["file.manager.jobs"]
}

func TestManagedMkdirTypedUndo(t *testing.T) {
	const survivor = "{\"action\":15,\"source\":\"/mnt/user/backup\",\"target\":\"*.txt\"}\n"
	for _, tc := range []string{"sole", "with-sibling", "already-absent", "replaced-by-sibling"} {
		t.Run(tc, func(t *testing.T) {
			f, in, orig := newManagedUndoFixture(t)
			want := "canceled"
			switch tc {
			case "with-sibling":
				f.model.Tasks["file.manager.jobs"] = orig + survivor
			case "already-absent":
				delete(f.model.Tasks, "file.manager.jobs")
				want = "abandoned"
			case "replaced-by-sibling":
				f.model.Tasks["file.manager.jobs"] = survivor
				want = "abandoned"
			}
			q := readQueueFixture(t, f)
			in["generation"] = q["generation"]
			ev := applyQueueRequest(t, f, managedUndo, in, "managed-undo")
			after := readQueueFixture(t, f)
			values := ev["values"].(M)
			if ev["ref"] != in["job"] || values["state"] != want || values["job"] != in["job"] || values["generation"] != after["generation"] {
				t.Fatal("wrong retirement receipt", ev, after)
			}
			if want == "abandoned" && q["generation"] != after["generation"] {
				t.Fatal("stage-only retirement changed the queue generation")
			}
			if tc == "with-sibling" || tc == "replaced-by-sibling" {
				last := q["items"].([]any)
				remaining := after["items"].([]any)
				if len(remaining) != 1 || remaining[0].(M)["id"] != last[len(last)-1].(M)["id"] || !strings.HasSuffix(f.model.Tasks["file.manager.jobs"], survivor) {
					t.Fatal("changed unrelated job")
				}
			} else if len(after["items"].([]any)) != 0 {
				t.Fatal("unexpected survivor")
			}
			if _, ok := f.model.Directories["media/drafts/new folder"]; ok {
				t.Fatal("undo created a user directory")
			}
			// Even if an external writer later restores the old private record,
			// its retired stage can neither start nor be treated as a stock job.
			f.model.Tasks["file.manager.jobs"] = orig
			in["generation"] = readQueueFixture(t, f)["generation"]
			for _, a := range []string{managedUndo, queueMkdirStart} {
				input := maps.Clone(in)
				if a == queueMkdirStart {
					delete(input, "confirm")
				}
				pre, _ := paths(a)
				if w := f.req("POST", pre, f.admin, "", M{"action": a, "input": input}); w.Code < 400 {
					t.Fatal("reused retired binding", a)
				}
			}
			legacy := M{"generation": in["generation"], "job": in["job"], "confirm": true}
			pre, _ := paths(managedUndo)
			if w := f.req("POST", pre, f.admin, "", M{"action": managedUndo, "input": legacy}); w.Code < 400 {
				t.Fatal("orphaned private record passed through plain undo")
			}
			if f.model.Tasks["file.manager.jobs"] != orig {
				t.Fatal("refusal altered external row")
			}
		})
	}
}

func TestManagedMkdirUndoGrantsAndState(t *testing.T) {
	f, in, raw := newManagedUndoFixture(t)
	plan := f.domainPlan(managedUndo, in)
	pre, apply := paths(managedUndo)
	for _, tc := range []struct{ actions, keys []string }{
		{[]string{managedUndo}, []string{"host", "share:media"}},
		{[]string{queueMkdirCreate}, []string{"host", "share:media"}},
		{[]string{managedUndo, queueMkdirCreate}, []string{"share:media"}},
		{[]string{managedUndo, queueMkdirCreate}, []string{"host"}},
		{[]string{managedUndo, queueMkdirCreate}, []string{"host", "share:backup"}},
	} {
		f.state.Tokens[0].Actions, f.state.Tokens[0].Targets = tc.actions, tc.keys
		f.save()
		check(t, f.req("POST", pre, f.admin, "", M{"action": managedUndo, "input": in}), 403)
		check(t, f.req("POST", apply, f.admin, "denied", M{"input": in, "plan": plan}), 403)
	}
	f.state.Tokens[0].Actions = []string{managedUndo, queueMkdirCreate, "shares.jobs.queue.get", queueMkdirStart}
	f.state.Tokens[0].Targets = []string{"host", "share:media", "share:backup"}
	f.save()
	legacy := M{"generation": in["generation"], "job": in["job"], "confirm": true}
	if w := f.req("POST", pre, f.admin, "", M{"action": managedUndo, "input": legacy}); w.Code < 400 {
		t.Fatal("plain undo removed managed queue authority")
	}
	for _, bad := range []M{{"path": "drafts/other"}, {"share": "backup", "path": "other"}, {"generation": strings.Repeat("e", 64)}, {"job": strings.Repeat("0", 64)}} {
		input := maps.Clone(in)
		maps.Copy(input, bad)
		if w := f.req("POST", pre, f.admin, "", M{"action": managedUndo, "input": input}); w.Code < 400 {
			t.Fatal("accepted unbound typed undo", bad)
		}
	}
	for _, k := range []string{"file.manager.active", "file.manager.pid"} {
		f.model.Tasks[k] = "occupied"
		if w := f.req("POST", pre, f.admin, "", M{"action": managedUndo, "input": in}); w.Code < 400 {
			t.Fatal("accepted busy undo", k)
		}
		delete(f.model.Tasks, k)
	}
	f.model.Tasks["file.manager.jobs"] = raw + raw
	duplicate := maps.Clone(in)
	duplicate["generation"] = readQueueFixture(t, f)["generation"]
	if w := f.req("POST", pre, f.admin, "", M{"action": managedUndo, "input": duplicate}); w.Code < 400 {
		t.Fatal("ambiguous record accepted")
	}
	f.model.Tasks["file.manager.jobs"] = raw
	start := maps.Clone(in)
	delete(start, "confirm")
	applyQueueRequest(t, f, queueMkdirStart, start, "actual-start")
	in["generation"] = readQueueFixture(t, f)["generation"]
	if w := f.req("POST", pre, f.admin, "", M{"action": managedUndo, "input": in}); w.Code < 400 {
		t.Fatal("retired an already started job")
	}
	if _, ok := f.model.Directories["media/drafts/new folder"]; !ok || f.model.Calls[managedUndo] != 0 {
		t.Fatal("denial removed or mutated the destination")
	}
}

func TestPlainUndoStillRemovesStockMkdir(t *testing.T) {
	f, in, _ := newManagedUndoFixture(t)
	f.model.Tasks["file.manager.jobs"] = stockMkdirRow
	q := readQueueFixture(t, f)
	legacy := M{"generation": q["generation"], "job": q["items"].([]any)[0].(M)["id"], "confirm": true}
	f.state.Tokens[0].Targets = []string{"host"}
	f.state.Tokens[0].Actions = []string{managedUndo, "shares.jobs.queue.get"}
	f.save()
	ev := applyQueueRequest(t, f, managedUndo, legacy, "stock-undo")
	if ev["values"].(M)["state"] != "removed" || ev["ref"] == in["job"] || f.model.Tasks["file.manager.jobs"] != "" {
		t.Fatal("stock undo changed semantics", ev)
	}
}
