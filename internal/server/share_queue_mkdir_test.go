package server

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const queueMkdirStart = "shares.jobs.start"
const queueMkdirCreate = "shares.directory.create"
const stockMkdirRow = `{"action":0,"title":"Create folder","source":"\/mnt\/user\/media\/drafts","target":"new folder","H":"","sparse":"","exist":"--ignore-existing","zfs":"","task":"Create folder"}` + "\n"

func prepareQueuedMkdir(t *testing.T, raw string) (*domainsFixture, M) {
	t.Helper()
	f := setupDomains(t)
	f.model.Directories["media/."] = append(f.model.Directories["media/."], "drafts")
	f.model.Directories["media/drafts"] = []string{"keep.txt"}
	f.model.Tasks["file.manager.jobs"] = raw
	q := readQueueFixture(t, f)
	in := M{"generation": q["generation"], "job": q["items"].([]any)[0].(M)["id"], "operation": "mkdir", "share": "media", "path": "drafts/new folder"}
	return f, in
}

func TestShareQueueMkdirStart(t *testing.T) {
	f, in := prepareQueuedMkdir(t, stockMkdirRow)
	expectedJob := disk.Hash([]byte(strings.TrimSuffix(stockMkdirRow, "\n")))
	if in["job"] != expectedJob {
		t.Fatal("queue changed the identity of the original WebGUI record")
	}
	f.state.Tokens[0].Actions = []string{queueMkdirStart, queueMkdirCreate, "shares.jobs.queue.get"}
	f.state.Tokens[0].Targets = []string{"host", "share:media"}
	f.save()
	plan := f.domainPlan(queueMkdirStart, in)
	got := f.domainApply(queueMkdirStart, in, plan, "mkdir-once")
	if got["status"] != "succeeded" || !reflect.DeepEqual(got, f.domainApply(queueMkdirStart, in, plan, "mkdir-once")) {
		t.Fatal("repeat request did not return the original successful receipt")
	}
	q := readQueueFixture(t, f)
	evidence := got["results"].([]any)[0].(M)["evidence"].(M)
	values := evidence["values"].(M)
	if evidence["ref"] != expectedJob || values["job"] != expectedJob || values["state"] != "created" || values["generation"] != q["generation"] || q["generation"] == in["generation"] {
		t.Fatalf("receipt missing job identity or post-creation queue generation: %v", evidence)
	}
	created, exists := f.model.Directories["media/drafts/new folder"]
	siblings := slices.Clone(f.model.Directories["media/drafts"])
	slices.Sort(siblings)
	if !exists || len(created) != 0 || !slices.Equal(siblings, []string{"keep.txt", "new folder"}) || values["mode"] != "777" || values["uid"] != "99" || values["gid"] != "100" {
		t.Fatal("created directory or its metadata differs from the WebGUI mkdir result")
	}
	if len(q["items"].([]any)) != 0 || f.model.Tasks["file.manager.active"] != "" || f.model.Calls[queueMkdirStart] != 1 {
		t.Fatal("mkdir remained active, remained queued, or was dispatched twice")
	}

	// Replay must still pass both action grants after the first receipt exists.
	f.state.Tokens[0].Actions = []string{queueMkdirStart}
	f.save()
	_, apply := paths(queueMkdirStart)
	check(t, f.req("POST", apply, f.admin, "mkdir-once", M{"plan": plan, "input": in}), 403)
	if f.model.Calls[queueMkdirStart] != 1 {
		t.Fatal("revoked create grant reached the adapter on replay")
	}
}

// Browse.page can send the stock hard-link switch even for a mkdir job.
func TestShareQueueMkdirAcceptsStockHardlinkOption(t *testing.T) {
	row := strings.Replace(stockMkdirRow, `"H":""`, `"H":"H"`, 1)
	f, in := prepareQueuedMkdir(t, row)
	ev := applyQueueRequest(t, f, queueMkdirStart, in, "stock-hardlink")
	if ev["ref"] != in["job"] || ev["values"].(M)["state"] != "created" {
		t.Fatal("stock hard-link option changed mkdir dispatch")
	}
}

func TestShareQueueMkdirRequiresBothGrants(t *testing.T) {
	f, in := prepareQueuedMkdir(t, stockMkdirRow)
	pre, apply := paths(queueMkdirStart)
	both := []string{queueMkdirStart, queueMkdirCreate}
	full := []string{"host", "share:media"}
	plan := f.domainPlan(queueMkdirStart, in)
	for _, tc := range []struct {
		name             string
		actions, targets []string
	}{
		{"search-only grant", []string{queueMkdirStart}, full},
		{"create without start", []string{queueMkdirCreate}, full},
		{"no host", both, []string{"share:media"}},
		{"host only", both, []string{"host"}},
		{"wrong share", both, []string{"host", "share:backup"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.state.Tokens[0].Actions, f.state.Tokens[0].Targets = tc.actions, tc.targets
			f.save()
			before := maps.Clone(f.model.Calls)
			check(t, f.req("POST", pre, f.admin, "", M{"action": queueMkdirStart, "input": in}), 403)
			check(t, f.req("POST", apply, f.admin, "denied", M{"plan": plan, "input": in}), 403)
			if !maps.Equal(before, f.model.Calls) || f.model.Tasks["file.manager.jobs"] != stockMkdirRow {
				t.Fatal("denied request reached the adapter or modified the queue")
			}
		})
	}

	// Start-only tokens with a host grant can still plan a stock flash search.
	f.model.Tasks["file.manager.jobs"] = `{"action":15,"title":"Search","source":"/boot/config","target":"*.cfg","H":"","sparse":"","exist":"--ignore-existing","zfs":"","task":"Search"}` + "\n"
	f.state.Tokens[0].Actions = []string{queueMkdirStart, "shares.jobs.queue.get"}
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	q := readQueueFixture(t, f)
	search := M{"operation": "search", "source": "flash_config", "pattern": "*.cfg", "generation": q["generation"], "job": q["items"].([]any)[0].(M)["id"]}
	f.domainPlan(queueMkdirStart, search)
}

func TestShareQueueMkdirInput(t *testing.T) {
	f, in := prepareQueuedMkdir(t, stockMkdirRow)
	pre, _ := paths(queueMkdirStart)
	before := maps.Clone(f.model.Calls)
	invalid := func(input M) {
		t.Helper()
		check(t, f.req("POST", pre, f.admin, "", M{"action": queueMkdirStart, "input": input}), 422)
	}
	for _, key := range []string{"generation", "job", "operation", "share", "path"} {
		missing := maps.Clone(in)
		delete(missing, key)
		invalid(missing)
		wrongType := maps.Clone(in)
		wrongType[key] = 42
		invalid(wrongType)
	}
	for _, p := range []string{"", ".", "..", "../test", "drafts/../test", "drafts/./test", "drafts//test", "/mnt/user/media/test", "drafts/", `drafts\test`, "bad\x00name", "bad\rname", "bad\nname", ".unraid-cli-private", "drafts/.unraid-cli-private/child"} {
		v := maps.Clone(in)
		v["path"] = p
		invalid(v)
	}
	for _, add := range []M{{"pattern": "*"}, {"source": "flash_config"}, {"source": ""}, {"operation": "search", "pattern": "*"}} {
		v := maps.Clone(in)
		maps.Copy(v, add)
		invalid(v)
	}
	v := maps.Clone(in)
	delete(v, "share")
	v["source"] = "flash_config"
	invalid(v)
	enqueue, _ := paths("shares.jobs.enqueue")
	delete(v, "source")
	// An enqueue request cannot supply a pre-existing job.
	v["share"] = "media"
	check(t, f.req("POST", enqueue, f.admin, "", M{"action": "shares.jobs.enqueue", "input": v}), 422)
	if !maps.Equal(before, f.model.Calls) || f.model.Tasks["file.manager.jobs"] != stockMkdirRow {
		t.Fatal("invalid request reached the adapter")
	}
}

func TestShareQueueMkdirBindsNativeRow(t *testing.T) {
	const unrelated = `{"action":8,"source":"/mnt/user/other/file","target":"/mnt/user/other/"}` + "\n"
	for _, tc := range []struct{ name, raw string }{
		{"wrong action", strings.Replace(stockMkdirRow, `"action":0`, `"action":2`, 1)},
		{"different root", strings.Replace(stockMkdirRow, "media", "backup", 1)},
		{"different parent", strings.Replace(stockMkdirRow, "drafts", "private", 1)},
		{"different name", strings.Replace(stockMkdirRow, "new folder", "other folder", 1)},
		{"multiple sources", strings.Replace(stockMkdirRow, `drafts"`, `drafts\r/mnt/user/other"`, 1)},
		{"path in target", strings.Replace(stockMkdirRow, "new folder", "../new folder", 1)},
		{"missing field", strings.Replace(stockMkdirRow, `"sparse":"",`, "", 1)},
		{"unexpected option", strings.Replace(stockMkdirRow, `"H":""`, `"H":"invalid"`, 1)},
		{"duplicate title", strings.Replace(stockMkdirRow, `"title":`, `"title":"Other","title":`, 1)},
		{"null title", strings.Replace(stockMkdirRow, `"title":"Create folder"`, `"title":null`, 1)},
		{"wrong key case", strings.Replace(stockMkdirRow, `"title":`, `"Title":`, 1)},
		{"additional key", strings.Replace(stockMkdirRow, `"task":`, `"command":"unused","task":`, 1)},
		{"duplicate row", stockMkdirRow + stockMkdirRow},
		{"extra queued job", stockMkdirRow + unrelated},
		{"mkdir behind another job", unrelated + stockMkdirRow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, in := prepareQueuedMkdir(t, tc.raw)
			if tc.name == "mkdir behind another job" {
				rows := readQueueFixture(t, f)["items"].([]any)
				in["job"] = rows[1].(M)["id"]
			}
			pre, _ := paths(queueMkdirStart)
			if w := f.req("POST", pre, f.admin, "", M{"action": queueMkdirStart, "input": in}); w.Code < 400 {
				t.Fatal("unmatched native queue row was accepted")
			}
			if _, exists := f.model.Directories["media/drafts/new folder"]; exists || f.model.Tasks["file.manager.jobs"] != tc.raw || f.model.Calls[queueMkdirStart] != 0 {
				t.Fatal("rejection changed the queue or share")
			}
		})
	}
}

func TestShareQueueMkdirStale(t *testing.T) {
	for _, tc := range []string{"new queue generation", "row replaced", "share replaced", "parent disappeared", "destination appeared"} {
		t.Run(tc, func(t *testing.T) {
			f, in := prepareQueuedMkdir(t, stockMkdirRow)
			plan := f.domainPlan(queueMkdirStart, in)
			switch tc {
			case "new queue generation":
				f.model.Tasks["file.manager.queue.generation"] = "another-generation"
			case "row replaced":
				f.model.Tasks["file.manager.jobs"] = strings.Replace(stockMkdirRow, "Create folder", "Other title", 1)
			case "share replaced":
				f.model.Versions["share:media"] = "replacement-share"
			case "parent disappeared":
				delete(f.model.Directories, "media/drafts")
			case "destination appeared":
				f.model.Directories["media/drafts"] = append(f.model.Directories["media/drafts"], "new folder")
				f.model.Directories["media/drafts/new folder"] = []string{"preserve-me"}
			}
			jobs := f.model.Tasks["file.manager.jobs"]
			_, apply := paths(queueMkdirStart)
			check(t, f.req("POST", apply, f.admin, "stale", M{"input": in, "plan": plan}), 409)
			if f.model.Calls[queueMkdirStart] != 0 || f.model.Tasks["file.manager.jobs"] != jobs || f.model.Tasks["file.manager.active"] != "" {
				t.Fatal("stale request dispatched or changed the queue")
			}
			if tc == "destination appeared" && !slices.Equal(f.model.Directories["media/drafts/new folder"], []string{"preserve-me"}) {
				t.Fatal("changed the directory that appeared after planning")
			}
		})
	}
}
