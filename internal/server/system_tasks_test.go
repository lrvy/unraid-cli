package server

import (
	"github.com/lrvy/unraid-cli/internal/adapters"
	"testing"
)

func init() {
	for _, id := range []string{"system.tasks.list", "system.tasks.get", "system.tasks.log", "system.tasks.dismiss", "system.tasks.cancel"} {
		domainWorkflowTests[id] = func(t *testing.T) {
			f := setupDomains(t)
			const target = "fed10"
			in := M{"target": target}
			pre, act := paths(id)
			f.model.SystemTasks = map[string]adapters.SystemTask{target: {ID: target, Type: "docker", Status: "running", Created: 7}, "fee10": {ID: "fee10", Type: "docker", Status: "queued", Created: 9}}
			f.model.SystemLogs = map[string]string{target: "fixture task output"}
			if id == "system.tasks.dismiss" {
				t := f.model.SystemTasks[target]
				t.Status = "done"
				f.model.SystemTasks[target] = t
			}
			write := id == "system.tasks.dismiss" || id == "system.tasks.cancel"
			path := act
			body := M{"input": in}
			if write {
				path = pre
				body["action"] = id
			}
			f.state.Tokens[0].Targets = []string{"task:ea01"}
			f.save()
			check(t, f.req("POST", path, f.admin, "", body), 403)
			if len(f.model.Calls) != 0 {
				t.Fatal("unauthorized task touched backend")
			}
			f.state.Tokens[0].Targets = []string{"task:" + target}
			f.save()
			if !write {
				r := check(t, f.req("POST", act, f.admin, "", body), 200)
				switch id {
				case "system.tasks.list":
					items := r["items"].([]any)
					if len(items) != 1 || items[0].(M)["id"] != target {
						t.Fatal("sibling task leaked")
					}
					check(t, f.req("POST", act, f.admin, "", M{"input": M{}}), 403)
				case "system.tasks.get":
					if r["id"] != target || r["status"] != "running" {
						t.Fatal("missing observed state")
					}
				case "system.tasks.log":
					if r["file"] != target || r["text"] != "fixture task output" {
						t.Fatal("wrong log")
					}
				}
				return
			}
			plan := f.domainPlan(id, in)
			r := f.domainApply(id, in, plan, "task-execute")
			if id == "system.tasks.dismiss" {
				if _, ok := f.model.SystemTasks[target]; ok || r["status"] != "succeeded" {
					t.Fatal("task not dismissed")
				}
				return
			}
			if r["status"] != "unknown" || f.model.SystemTasks[target].Status != "aborting" {
				t.Fatal("signal acknowledgement treated as completion")
			}
			changed := f.model.SystemTasks[target]
			changed.Status = "error"
			f.model.SystemTasks[target] = changed
			if res := f.domainApply(id, in, plan, "task-execute"); res["status"] != "succeeded" || f.model.Calls[id] != 1 {
				t.Fatal("task observation did not reconcile receipt")
			}
		}
	}
}
func init() {
	domainWorkflowTests["system.tasks.clear"] = func(t *testing.T) {
		f := setupDomains(t)
		const action = "system.tasks.clear"
		in := M{"targets": []string{"a1", "b2"}}
		pre, _ := paths(action)
		f.model.SystemTasks = map[string]adapters.SystemTask{"a1": {ID: "a1", Status: "done"}, "b2": {ID: "b2", Status: "error"}, "c3": {ID: "c3", Status: "done"}}
		f.state.Tokens[0].Targets = []string{"task:a1"}
		f.save()
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
		f.state.Tokens[0].Targets = []string{"task:a1", "task:b2"}
		f.save()
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": M{"targets": []string{"a1", "a1"}}}), 422)
		plan := f.domainPlan(action, in)
		f.model.Fail["task:b2"] = true
		r := f.domainApply(action, in, plan, "clear-selected")
		if r["status"] != "partial" || f.model.SystemTasks["a1"].ID != "" || f.model.SystemTasks["b2"].ID != "b2" || f.model.SystemTasks["c3"].ID != "c3" {
			t.Fatal("batch did not preserve per-task outcomes")
		}
	}
}
