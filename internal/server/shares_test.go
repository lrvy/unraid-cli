package server

import (
	"bytes"
	"maps"
	"net/http/httptest"
	"os"
	"path"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func init() {
	for _, action := range []string{"shares.create", "shares.delete", "shares.cleanup", "shares.global.settings.update", "shares.nfs.export.update", "shares.smb.export.update"} {
		domainWorkflowTests[action] = func(t *testing.T) { testShareSettings(t, action) }
	}
	for _, action := range []string{"shares.file.read", "shares.file.write", "shares.file.delete", "shares.file.copy", "shares.file.rename", "shares.file.permissions.update", "shares.usage.compute"} {
		domainWorkflowTests[action] = func(t *testing.T) { testShareFile(t, action) }
	}
}

// Exercise scope denial and stale-plan rejection before a successful write,
// and prove that an identical retry returns its receipt without redispatch.
func exerciseShareChange(t *testing.T, f *domainsFixture, action, changedKey string, input M) M {
	t.Helper()
	planPath, actionPath := paths(action)
	originalCalls := maps.Clone(f.model.Calls)
	f.state.Tokens[0].Targets = []string{"share:unrelated"}
	if action == "shares.file.copy" {
		f.state.Tokens[0].Targets = []string{"share:media"}
	}
	f.save()
	check(t, f.req("POST", planPath, f.admin, "", M{"action": action, "input": input}), 403)
	if !maps.Equal(f.model.Calls, originalCalls) {
		t.Fatal("denied preflight inspected the backend")
	}
	f.state.Tokens[0].Targets = nil
	f.save()
	invalid := maps.Clone(input)
	invalid["unsupported"] = true
	check(t, f.req("POST", planPath, f.admin, "", M{"action": action, "input": invalid}), 422)
	plan := f.domainPlan(action, input)
	old, existed := f.model.Versions[changedKey]
	f.model.Versions[changedKey] = disk.ID()
	check(t, f.req("POST", actionPath, f.admin, "stale", M{"plan": plan, "input": input}), 409)
	if f.model.Calls[action] != originalCalls[action] {
		t.Fatal("stale plan reached writer")
	}
	if existed {
		f.model.Versions[changedKey] = old
	} else {
		delete(f.model.Versions, changedKey)
	}
	plan = f.domainPlan(action, input)
	run := f.domainApply(action, input, plan, "apply")
	if run["status"] != "succeeded" {
		t.Fatalf("share action failed: %v", run)
	}
	again := f.domainApply(action, input, plan, "apply")
	if !reflect.DeepEqual(again, run) || f.model.Calls[action] != originalCalls[action]+1 {
		t.Fatal("request retry redispatched")
	}
	return run["results"].([]any)[0].(M)["evidence"].(M)
}

func testShareSettings(t *testing.T, action string) {
	f := setupDomains(t)
	in := M{"target": "media"}
	key := "share:media"
	switch action {
	case "shares.create":
		in = M{"target": "fixture-new", "comment": "Synthetic share", "allocator": "mostfree"}
		key = "share:fixture-new"
	case "shares.delete", "shares.cleanup":
		in = M{"target": "backup", "confirm": true}
		key = "share:backup"
		if action == "shares.delete" {
			f.model.Directories["backup/."] = []string{}
		}
	case "shares.global.settings.update":
		in = M{"exclusive": "yes", "direct_io": "auto"}
		key = "host"
		f.model.ArrayState["mdState"] = "STOPPED"
	case "shares.nfs.export.update":
		in["export"] = "yes"
		in["security"] = "private"
		in["host_rules"] = "192.0.2.0/24(ro,sync)"
	case "shares.smb.export.update":
		in["export"] = "hidden"
		in["security"] = "private"
	}
	oldBackup := maps.Clone(f.model.Configs["backup"])
	ev := exerciseShareChange(t, f, action, key, in)
	if ev["ref"] == "" {
		t.Fatal("missing verified generation")
	}
	switch action {
	case "shares.create":
		_, mounted := f.model.Directories["fixture-new/."]
		if !mounted || f.model.Configs["fixture-new"]["allocator"] != "mostfree" || f.model.Configs["fixture-new"]["comment"] != "Synthetic share" {
			t.Fatal("share not created")
		}
	case "shares.delete", "shares.cleanup":
		if _, ok := f.model.Configs["backup"]; ok {
			t.Fatal("configuration retained")
		}
		if f.model.Configs["media"]["comment"] != "original" {
			t.Fatal("other share changed")
		}
	case "shares.global.settings.update":
		if f.model.ArrayState["exclusive"] != "yes" || f.model.ArrayState["direct_io"] != "auto" {
			t.Fatal("global settings mismatch")
		}
	case "shares.nfs.export.update":
		if f.model.Configs["media"]["nfs_export"] != "yes" || f.model.Configs["media"]["nfs_security"] != "private" || f.model.Configs["media"]["host_rules"] != in["host_rules"] {
			t.Fatal("NFS configuration mismatch")
		}
	case "shares.smb.export.update":
		if f.model.Configs["media"]["export"] != "hidden" || f.model.Configs["media"]["security"] != "private" {
			t.Fatal("SMB configuration mismatch")
		}
	}
	if key != "share:backup" && !maps.Equal(oldBackup, f.model.Configs["backup"]) {
		t.Fatal("another share was changed")
	}
}

func uploadShareFixture(t *testing.T, f *domainsFixture, token, action, share string, payload []byte) string {
	t.Helper()
	r := httptest.NewRequest("POST", base+"/artifacts", bytes.NewReader(payload))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-Filename", "fixture.dat")
	r.Header.Set("X-Action", action)
	r.Header.Set("X-Target", "share:"+share)
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, r)
	return check(t, w, 200)["id"].(string)
}

func downloadShareFile(t *testing.T, f *domainsFixture, share, name string, payload []byte) string {
	t.Helper()
	_, readPath := paths("shares.file.read")
	meta := check(t, f.req("POST", readPath, f.admin, "", M{"input": M{"target": share, "path": name}}), 200)
	if meta["filename"] != path.Base(name) || meta["target"] != "share:"+share || meta["action"] != "shares.file.read" || meta["sha256"] != disk.Hash(payload) || meta["size"] != float64(len(payload)) {
		t.Fatalf("bad artifact metadata: %v", meta)
	}
	download := "/artifacts/" + meta["id"].(string)
	if w := f.req("GET", download, f.admin, "", nil); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), payload) {
		t.Fatal("downloaded file mismatch")
	}
	return download
}

func testShareFile(t *testing.T, action string) {
	f := setupDomains(t)
	payload := []byte{0, 10, 128, 255}
	write := "shares.file.write"
	artifact := uploadShareFixture(t, f, f.admin, write, "media", payload)
	in := M{"target": "media", "path": "fixture.dat"}
	writeInput := maps.Clone(in)
	writeInput["artifact_id"] = artifact
	if action == write {
		e := exerciseShareChange(t, f, action, "share:media", writeInput)
		if e["ref"] != disk.Hash(payload) || e["values"].(M)["size"] != "4" {
			t.Fatal("incorrect upload digest or size")
		}
		downloadShareFile(t, f, "media", "fixture.dat", payload)
		return
	}
	seed := f.domainApply(write, writeInput, f.domainPlan(write, writeInput), "seed")
	if seed["status"] != "succeeded" {
		t.Fatal("failed to seed file")
	}
	key := "share:media"
	switch action {
	case "shares.file.read":
		_, readPath := paths(action)
		f.state.Tokens[0].Targets = []string{"share:backup"}
		f.save()
		check(t, f.req("POST", readPath, f.admin, "", M{"input": in}), 403)
		if f.model.Calls[action] != 0 {
			t.Fatal("denied read reached adapter")
		}
		f.state.Tokens[0].Targets = nil
		f.save()
		url := downloadShareFile(t, f, "media", "fixture.dat", payload)
		f.state.Tokens[0].Targets = []string{"share:backup"}
		f.save()
		check(t, f.req("GET", url, f.admin, "", nil), 403)
		return
	case "shares.file.copy":
		f.model.Directories["backup/."] = []string{}
		in["destination_share"] = "backup"
		in["destination"] = "copy.dat"
		key = "share:backup"
	case "shares.file.rename":
		in["destination"] = "renamed.dat"
	case "shares.file.delete":
		in["confirm"] = true
	case "shares.file.permissions.update":
		in["mode"] = "640"
		in["uid"] = 99
		in["gid"] = 100
	case "shares.usage.compute":
		delete(in, "path")
	}
	ev := exerciseShareChange(t, f, action, key, in)
	values := ev["values"].(M)
	switch action {
	case "shares.file.copy":
		if ev["ref"] != disk.Hash(payload) {
			t.Fatal("copied digest mismatch")
		}
		downloadShareFile(t, f, "backup", "copy.dat", payload)
		downloadShareFile(t, f, "media", "fixture.dat", payload)
		in["move"] = true
		in["destination"] = "moved.dat"
		move := f.domainApply(action, in, f.domainPlan(action, in), "move")
		if move["status"] != "succeeded" || slices.Contains(f.model.Directories["media/."], "fixture.dat") {
			t.Fatal("move did not remove source")
		}
		downloadShareFile(t, f, "backup", "moved.dat", payload)
	case "shares.file.rename":
		if slices.Contains(f.model.Directories["media/."], "fixture.dat") {
			t.Fatal("old name persisted")
		}
		downloadShareFile(t, f, "media", "renamed.dat", payload)
	case "shares.file.delete":
		if values["state"] != "absent" || slices.Contains(f.model.Directories["media/."], "fixture.dat") {
			t.Fatal("file still present")
		}
	case "shares.file.permissions.update":
		if values["mode"] != "640" || values["uid"] != "99" || values["gid"] != "100" {
			t.Fatal("unexpected ownership or mode")
		}
		downloadShareFile(t, f, "media", "fixture.dat", payload)
	case "shares.usage.compute":
		if values["disk1"] != "4" || values["disk.total"] != "4" {
			t.Fatal("usage missing or wrong")
		}
	}
}

func TestShareFileTargetBoundaries(t *testing.T) {
	f := setupDomains(t)
	for _, tc := range []struct {
		id    string
		input M
	}{
		{"shares.file.delete", M{"target": "media", "path": "file", "confirm": false}},
		{"shares.delete", M{"target": "media", "confirm": false}},
		{"shares.file.permissions.update", M{"target": "media", "path": ".", "mode": "777"}},
		{"shares.file.read", M{"target": "media", "path": "../backup/secret"}},
		{"shares.file.rename", M{"target": "media", "path": "source", "destination": "/etc/passwd"}},
		{"shares.file.copy", M{"target": "media", "path": "file", "destination": "../other"}},
		{"shares.file.permissions.update", M{"target": "media", "path": "source", "uid": -1}},
		{"shares.file.permissions.update", M{"target": "media", "path": "source"}},
	} {
		_, path := paths(tc.id)
		check(t, f.req("POST", path, f.admin, "invalid", M{"input": tc.input}), 422)
	}
	if len(f.model.Calls) > 0 {
		t.Fatal("invalid path, confirmation or permissions reached a backend")
	}
}

func TestShareUploadScope(t *testing.T) {
	for _, restriction := range []string{"share", "action", "owner", "expired"} {
		t.Run(restriction, func(t *testing.T) {
			f := setupDomains(t)
			action := "shares.file.write"
			uploadAction, which, token := action, "media", f.admin
			switch restriction {
			case "share":
				which = "backup"
			case "action":
				uploadAction = "shares.file.read"
			case "owner":
				f.state.Tokens[1].Actions = []string{action}
				f.save()
				token = f.reader
			}
			id := uploadShareFixture(t, f, token, uploadAction, which, []byte("fixture"))
			if restriction == "expired" {
				old := f.s.Now()
				f.s.Now = func() time.Time { return old.Add(2 * time.Hour) }
			}
			in := M{"target": "media", "path": "unwritten", "artifact_id": id}
			pre, _ := paths(action)
			resp := f.req("POST", pre, f.admin, "", M{"action": action, "input": in})
			if resp.Code < 400 {
				t.Fatalf("preflight accepted unbound upload: %d", resp.Code)
			}
			if f.model.Calls[action] != 0 || slices.Contains(f.model.Directories["media/."], "unwritten") {
				t.Fatal("unbound upload reached writer")
			}
		})
	}
}

func TestShareDirectoryOperations(t *testing.T) {
	f := setupDomains(t)
	f.model.Directories["backup/."] = []string{}
	f.model.Directories["media/."] = append(f.model.Directories["media/."], "album")
	f.model.Directories["media/album"] = []string{"track"}
	f.model.Directories["media/album/track"] = []string{}
	payload := []byte("synthetic music")
	file := M{"target": "media", "path": "album/track/song", "artifact_id": uploadShareFixture(t, f, f.admin, "shares.file.write", "media", payload)}
	if r := f.domainApply("shares.file.write", file, f.domainPlan("shares.file.write", file), "seed"); r["status"] != "succeeded" {
		t.Fatal("cannot seed nested share")
	}
	transfer := M{"target": "media", "path": "album", "destination_share": "backup", "destination": "copy"}
	if r := f.domainApply("shares.file.copy", transfer, f.domainPlan("shares.file.copy", transfer), "copy"); r["status"] != "succeeded" {
		t.Fatal("cannot copy directory")
	}
	downloadShareFile(t, f, "backup", "copy/track/song", payload)
	rename := M{"target": "media", "path": "album", "destination": "renamed"}
	if r := f.domainApply("shares.file.rename", rename, f.domainPlan("shares.file.rename", rename), "rename"); r["status"] != "succeeded" {
		t.Fatal("cannot rename directory")
	}
	downloadShareFile(t, f, "media", "renamed/track/song", payload)
	if _, ok := f.model.Directories["media/album/track"]; ok {
		t.Fatal("renamed tree retained its old location")
	}
	remove := M{"target": "backup", "path": "copy", "confirm": true}
	if r := f.domainApply("shares.file.delete", remove, f.domainPlan("shares.file.delete", remove), "remove"); r["status"] != "succeeded" {
		t.Fatal("cannot remove directory")
	}
	if len(f.model.Directories["backup/."]) != 0 {
		t.Fatal("deleted directory remains at root")
	}
	if _, ok := f.model.Directories["backup/copy/track"]; ok {
		t.Fatal("deleted directory retains descendants")
	}
	downloadShareFile(t, f, "media", "renamed/track/song", payload)
}

func TestShareChangedUploadInvalidatesPlan(t *testing.T) {
	f := setupDomains(t)
	const action = "shares.file.write"
	upload := uploadShareFixture(t, f, f.admin, action, "media", []byte("initial upload"))
	in := M{"target": "media", "path": "file", "artifact_id": upload}
	plan := f.domainPlan(action, in)
	if err := os.WriteFile(f.s.artifacts.BytesPath(upload), []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	_, apply := paths(action)
	check(t, f.req("POST", apply, f.admin, "request", M{"plan": plan, "input": in}), 409)
	if f.model.Calls[action] != 0 || slices.Contains(f.model.Directories["media/."], "file") {
		t.Fatal("stale artifact bytes reached the writer")
	}
}

func TestShareLifecyclePreconditions(t *testing.T) {
	f := setupDomains(t)
	for _, tc := range []struct {
		action string
		in     M
	}{
		{"shares.create", M{"target": "media"}},
		{"shares.cleanup", M{"target": "media", "confirm": true}},
		{"shares.delete", M{"target": "media", "confirm": true}},
		{"shares.global.settings.update", M{"exclusive": "yes"}},
	} {
		pre, _ := paths(tc.action)
		w := f.req("POST", pre, f.admin, "", M{"action": tc.action, "input": tc.in})
		if w.Code < 400 || f.model.Calls[tc.action] != 0 {
			t.Fatalf("%s precondition not enforced", tc.action)
		}
	}
}
