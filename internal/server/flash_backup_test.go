package server

import (
	"archive/zip"
	"bytes"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func init() {
	domainWorkflowTests[adapters.FlashBackupCreate] = testFlashCreate
	domainWorkflowTests[adapters.FlashBackupDownload] = testFlashDownload
}

func testFlashCreate(t *testing.T) {
	f := setupDomains(t)
	f.model.Versions["host"] = "mount fixture"
	a := adapters.FlashBackupCreate
	in := M{"target": "host", "compression": 0}
	p, _ := paths(a)
	f.state.Tokens[0].Targets = []string{"user:other"}
	f.save()
	check(t, f.req("POST", p, f.admin, "", M{"action": a, "input": in}), 403)
	if f.model.Calls["flashVersion"] != 0 {
		t.Fatal("denied preflight inspected native state")
	}
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	for _, level := range []int{-1, 10} {
		check(t, f.req("POST", p, f.admin, "", M{"action": a, "input": M{"compression": level}}), 422)
	}
	plan := f.domainPlan(a, in)
	const key = "create-flash-fixture"
	run := f.domainApply(a, in, plan, key)
	if run["status"] != "running" {
		t.Fatal("native writer did not start", run["status"])
	}
	evidence := func(m M) M { return m["results"].([]any)[0].(M)["evidence"].(M) }
	ref := evidence(run)["ref"].(string)
	deadline := time.Now().Add(5 * time.Second)
	for run["status"] == "running" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
		run = check(t, f.req("GET", "/runs/by-request/"+key, f.admin, "", nil), 200)
	}
	if run["status"] != "succeeded" || evidence(run)["ref"] != ref {
		t.Fatal("backup was not published", run["status"])
	}
	retry := f.domainApply(a, in, plan, key)
	if retry["id"] != run["id"] || retry["status"] != "succeeded" || f.model.Calls["flashBackup"] != 1 {
		t.Fatal("idempotent replay redispatched")
	}
	// Simulate losing the final receipt after the ZIP and its
	// owner/run metadata were already committed.
	saved, err := f.s.runs.Get(run["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	running := flashResult(saved, "running", M{"ref": ref})
	if err := f.s.runs.Save(running); err != nil {
		t.Fatal(err)
	}
	f.restart()
	recovered := check(t, f.req("GET", "/runs/by-request/"+key, f.admin, "", nil), 200)
	if recovered["status"] != "succeeded" || evidence(recovered)["ref"] != ref {
		t.Fatal("restart failed to reconcile published archive")
	}
	_, readPath := paths(adapters.FlashBackupDownload)
	body := M{"input": M{"backup_ref": ref}}
	meta := check(t, f.req("POST", readPath, f.admin, "", body), 200)
	data := f.req("GET", "/artifacts/"+ref, f.admin, "", nil)
	values := evidence(run)["values"].(M)
	if data.Code != 200 || data.Header().Get("Content-Type") != "application/zip" || data.Header().Get("Content-Digest") == "" || meta["id"] != ref || disk.Hash(data.Body.Bytes()) != meta["sha256"] || values["sha256"] != meta["sha256"] || values["size_bytes"] != strconv.Itoa(data.Body.Len()) {
		t.Fatal("stream and receipt differ")
	}
	if _, err := zip.NewReader(bytes.NewReader(data.Body.Bytes()), int64(data.Body.Len())); err != nil {
		t.Fatal(err)
	}
	f.state.Tokens[1].Actions = []string{a, adapters.FlashBackupDownload}
	f.save()
	check(t, f.req("POST", readPath, f.reader, "", body), 403)
	check(t, f.req("GET", "/artifacts/"+ref, f.reader, "", nil), 403)
	for _, grants := range [][]string{{a}, {adapters.FlashBackupDownload}} {
		f.state.Tokens[0].Actions = grants
		f.save()
		check(t, f.req("POST", readPath, f.admin, "", body), 403)
		check(t, f.req("GET", "/artifacts/"+ref, f.admin, "", nil), 403)
	}
	f.state.Tokens[0].Actions = nil
	f.state.Tokens[0].Targets = []string{"user:other"}
	f.save()
	check(t, f.req("GET", "/artifacts/"+ref, f.admin, "", nil), 403)
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	f.s.Now = func() time.Time { return time.Now().Add(f.s.TTL + time.Hour) }
	check(t, f.req("GET", "/artifacts/"+ref, f.admin, "", nil), 410)
	check(t, f.req("POST", readPath, f.admin, "", body), 404)
}

func testFlashDownload(t *testing.T) {
	f := setupDomains(t)
	a := adapters.FlashBackupDownload
	_, p := paths(a)
	const name = "fixture-v7.4.1-boot-backup-20200101-0000.zip"
	body := M{"input": M{"filename": name}}
	f.state.Tokens[0].Actions = []string{a}
	f.state.Tokens[0].Targets = []string{"user:other"}
	f.save()
	check(t, f.req("POST", p, f.admin, "", body), 403)
	if f.model.Calls["savedFlash"] != 0 {
		t.Fatal("denied download read saved native file")
	}
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	check(t, f.req("POST", p, f.admin, "", M{"input": M{"filename": "../" + name}}), 422)
	check(t, f.req("POST", p, f.admin, "", M{"input": M{"filename": name, "backup_ref": disk.ID()}}), 422)
	check(t, f.req("POST", p, f.admin, "", M{"input": M{"filename": "missing-v1-boot-backup-20200101-0000.zip"}}), 404)
	meta := check(t, f.req("POST", p, f.admin, "", body), 200)
	id := meta["id"].(string)
	read := f.req("GET", "/artifacts/"+id, f.admin, "", nil)
	if read.Code != 200 || disk.Hash(read.Body.Bytes()) != meta["sha256"] || int(meta["size_bytes"].(float64)) != read.Body.Len() || read.Header().Get("Content-Length") != strconv.Itoa(read.Body.Len()) {
		t.Fatal("saved archive metadata differs from streamed bytes")
	}
	lookup := check(t, f.req("POST", p, f.admin, "", M{"input": M{"backup_ref": id}}), 200)
	if lookup["id"] != id || meta["filename"] != name {
		t.Fatal("saved native backup reference changed")
	}
	if f.model.Calls["savedFlash"] != 2 {
		t.Fatal("saved reference recreated native file")
	}
	f.state.Tokens[0].Actions = nil
	f.save()
	injected := check(t, f.upload(f.admin, "system.info.get", "host", strings.NewReader("ordinary artifact bytes")), 200)
	check(t, f.req("POST", p, f.admin, "", M{"input": M{"backup_ref": injected["id"]}}), 404)
}
