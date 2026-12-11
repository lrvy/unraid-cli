package server

import (
	"strings"
	"testing"
)

func init() {
	domainWorkflowTests["shares.directory.create"] = testCreateShareDirectory
	domainWorkflowTests["shares.files.search"] = testSearchShare
	domainWorkflowTests["shares.jobs.active.get"] = testActiveShareJob
	domainWorkflowTests["shares.jobs.cancel"] = testCancelShareJob
}
func testCreateShareDirectory(t *testing.T) {
	f := setupDomains(t)
	ev := exerciseShareChange(t, f, "shares.directory.create", "share:media", M{"target": "media", "path": "drafts"})
	values := ev["values"].(M)
	entries, ok := f.model.Directories["media/drafts"]
	if values["uid"] != "99" || values["gid"] != "100" || values["mode"] != "777" || !ok || len(entries) != 0 {
		t.Fatal("created directory does not match returned evidence")
	}
	in := M{"target": "media", "path": "drafts", "recursive": true, "mode": "755"}
	receipt := f.domainApply("shares.file.permissions.update", in, f.domainPlan("shares.file.permissions.update", in), "chmod-tree")
	if receipt["status"] != "succeeded" {
		t.Fatal("recursive mode change failed")
	}
}
func testSearchShare(t *testing.T) {
	f := setupDomains(t)
	const action = "shares.files.search"
	_, where := paths(action)
	in := M{"target": "media", "pattern": "*.FLAC", "limit": 1}
	f.state.Tokens[0].Targets = []string{"share:backup"}
	f.save()
	check(t, f.req("POST", where, f.admin, "", M{"input": in}), 403)
	if f.model.Calls[action] != 0 {
		t.Fatal("search reached denied share")
	}
	f.state.Tokens[0].Targets = []string{"share:media"}
	f.save()
	for _, p := range []string{"bad[", "../*.flac", ""} {
		in["pattern"] = p
		check(t, f.req("POST", where, f.admin, "", M{"input": in}), 422)
	}
	in["pattern"] = "*.FLAC"
	f.model.Directories["media/."] = []string{"a.flac", "b.FLAC"}
	got := check(t, f.req("POST", where, f.admin, "", M{"input": in}), 200)
	if got["truncated"] != true || len(got["items"].([]any)) != 1 || got["items"].([]any)[0] != "a.flac" {
		t.Fatal("missing sorted and bounded search result")
	}
}
func testActiveShareJob(t *testing.T) {
	f := setupDomains(t)
	_, where := paths("shares.jobs.active.get")
	f.state.Tokens[0].Targets = []string{"share:media"}
	f.save()
	check(t, f.req("POST", where, f.admin, "", M{"input": M{}}), 403)
	if f.model.Calls["shares.jobs.active.get"] != 0 {
		t.Fatal("denied observer reached native jobs")
	}
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	if got := check(t, f.req("POST", where, f.admin, "", M{"input": M{}}), 200)["values"].(M); got["active"] != "no" {
		t.Fatal("missing empty state")
	}
	id := strings.Repeat("a", 64)
	f.model.Tasks["file.manager.active"] = id
	got := check(t, f.req("POST", where, f.admin, "", M{"input": M{}}), 200)["values"].(M)
	if got["job"] != id || got["cancellable"] != "true" {
		t.Fatal("missing current job identity")
	}
}
func testCancelShareJob(t *testing.T) {
	f := setupDomains(t)
	id := strings.Repeat("a", 64)
	f.model.Tasks["file.manager.active"] = id
	const action = "shares.jobs.cancel"
	in := M{"job": id}
	plan := f.domainPlan(action, in)
	f.model.Tasks["file.manager.active"] = strings.Repeat("b", 64)
	_, where := paths(action)
	check(t, f.req("POST", where, f.admin, "stale", M{"plan": plan, "input": in}), 409)
	if f.model.Calls[action] != 0 {
		t.Fatal("replaced job was cancelled")
	}
	f.model.Tasks["file.manager.active"] = id
	ev := exerciseShareChange(t, f, action, "host", in)
	if ev["ref"] != id || ev["values"].(M)["state"] != "stopped" || f.model.Tasks["file.manager.active"] != "" {
		t.Fatal("job termination unconfirmed")
	}
}

func init() { domainWorkflowTests["shares.rename"] = testRenameShare }
func testRenameShare(t *testing.T) {
	f := setupDomains(t)
	const action = "shares.rename"
	in := M{"target": "media", "new_name": "Archive"}
	p, _ := paths(action)
	f.state.Tokens[0].Targets = []string{"share:media"}
	f.save()
	check(t, f.req("POST", p, f.admin, "", M{"action": action, "input": in}), 403)
	if len(f.model.Calls) != 0 {
		t.Fatal("incomplete rename grant reached backend")
	}
	f.state.Tokens[0].Targets = nil
	f.save()
	ev := exerciseShareChange(t, f, action, "share:Archive", in)
	if ev["values"].(M)["name"] != "Archive" || f.model.Configs["Archive"]["comment"] != "original" || f.model.Directories["Archive/."][0] != "song.flac" || f.model.Configs["media"] != nil {
		t.Fatal("renamed share lost original files or configuration")
	}
}

func init() { domainWorkflowTests["shares.files.properties.get"] = testFileProperties }
func testFileProperties(t *testing.T) {
	f := setupDomains(t)
	const action = "shares.files.properties.get"
	_, where := paths(action)
	in := M{"target": "media", "paths": []string{"."}}
	f.state.Tokens[0].Targets = []string{"share:backup"}
	f.save()
	check(t, f.req("POST", where, f.admin, "", M{"input": in}), 403)
	if f.model.Calls[action] != 0 {
		t.Fatal("denied properties reached backend")
	}
	f.state.Tokens[0].Targets = []string{"share:media"}
	f.save()
	for _, paths := range [][]string{{".", "song.flac"}, {"../backup"}, {"song.flac", "song.flac"}} {
		check(t, f.req("POST", where, f.admin, "", M{"input": M{"target": "media", "paths": paths}}), 422)
	}
	got := check(t, f.req("POST", where, f.admin, "", M{"input": in}), 200)
	if got["files"] != float64(1) || got["directories"] != float64(1) || got["locations"].([]any)[0] != "disk1" {
		t.Fatalf("incorrect file properties %v", got)
	}
}

func init() {
	domainWorkflowTests["shares.jobs.queue.get"] = testShareQueue
	domainWorkflowTests["shares.jobs.undo"] = testShareQueueUndo
}
func testShareQueue(t *testing.T) {
	f := setupDomains(t)
	_, where := paths("shares.jobs.queue.get")
	f.state.Tokens[0].Targets = []string{"share:media"}
	f.save()
	check(t, f.req("POST", where, f.admin, "", M{"input": M{}}), 403)
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	q := check(t, f.req("POST", where, f.admin, "", M{"input": M{}}), 200)
	if len(q["generation"].(string)) != 64 || len(q["items"].([]any)) != 0 {
		t.Fatal("empty native queue generation absent")
	}
}
func testShareQueueUndo(t *testing.T) {
	f := setupDomains(t)
	const action = "shares.jobs.undo"
	_, get := paths("shares.jobs.queue.get")
	a := `{"action":8,"source":"/mnt/user/media/music.flac","target":"/mnt/user/backup/"}` + "\n"
	b := `{"action":8,"source":"/mnt/user/media/second.flac","target":"/mnt/user/backup/"}` + "\n"
	f.model.Tasks["file.manager.jobs"] = a + b
	q := check(t, f.req("POST", get, f.admin, "", M{"input": M{}}), 200)
	rows := q["items"].([]any)
	if len(rows) != 2 {
		t.Fatal("wrong queued job count")
	}
	in := M{"generation": q["generation"], "job": rows[1].(M)["id"], "confirm": true}
	pre, where := paths(action)
	f.state.Tokens[0].Targets = []string{"share:media"}
	f.save()
	check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
	if f.model.Tasks["file.manager.jobs"] != a+b {
		t.Fatal("unauthorized queue changed")
	}
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	plan := f.domainPlan(action, in)
	f.model.Tasks["file.manager.jobs"] += a
	check(t, f.req("POST", where, f.admin, "uncertain", M{"input": in, "plan": plan}), 409)
	f.model.Tasks["file.manager.jobs"] = a + b
	res := f.domainApply(action, in, f.domainPlan(action, in), "remove-tail")
	if res["status"] != "succeeded" || f.model.Tasks["file.manager.jobs"] != a {
		t.Fatal("wrong job cancelled")
	}
}
