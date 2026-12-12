package server

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/cli"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/runs"
)

const preparedApplyAction = "software.os_update.apply"

func preparedApplyFixture(t *testing.T, downgrade bool) (*domainsFixture, string) {
	t.Helper()
	f, sha, _ := prepareReleaseFixture(t)
	f.state.Tokens[0].ID = disk.ID()
	f.state.Tokens[0].Actions = []string{catalog.OSPrepare, preparedApplyAction}
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	key := disk.ID()
	in := M{"sha256": sha}
	if downgrade {
		f.model.OS["installed"] = "7.4.2"
		f.model.Configs["os-release:"+sha]["version"] = "7.4.1"
		in["version"] = "7.4.1"
	}
	if got := f.domainApply(catalog.OSPrepare, in, f.domainPlan(catalog.OSPrepare, in), key); got["status"] != "succeeded" {
		t.Fatal("fixture failed to prepare release")
	}
	return f, key
}

func TestPreparedOSApplyRejectsInvalidReceipts(t *testing.T) {
	f, key := preparedApplyFixture(t, false)
	owner := f.state.Tokens[0].ID
	pre, _ := paths(preparedApplyAction)
	plan := func(token string, in M) *httptest.ResponseRecorder {
		return f.req("POST", pre, token, "", M{"action": preparedApplyAction, "input": in})
	}
	in := M{"prepared_request": key}
	for _, bad := range []M{
		{"prepared_request": ""}, {"prepared_request": key + "0"}, {"prepared_request": nil},
		{"prepared_request": "12345678-1111-0123-a333-444444444444"},
		{"prepared_request": "12345678-1111-4123-3333-444444444444"},
		{"prepared_request": key, "target": "host"}, {"prepared_request": key, "version": "7.4.2"},
		{"prepared_request": key, "sha256": strings.Repeat("a", 64)},
	} {
		check(t, plan(f.admin, bad), 422)
	}

	f.state.Tokens[1].Actions = []string{catalog.OSPrepare, preparedApplyAction}
	f.state.Tokens[1].Targets = []string{"host"}
	f.save()
	foreign := plan(f.reader, in)
	missing := plan(f.reader, M{"prepared_request": disk.ID()})
	if missing.Code != 502 || foreign.Code != missing.Code || !bytes.Equal(foreign.Body.Bytes(), missing.Body.Bytes()) {
		t.Fatal("apply distinguished another owner's prepared request from an absent one")
	}
	check(t, plan(f.admin, in), 200)

	for _, tc := range []struct {
		name string
		edit func(*runs.Run)
	}{
		{"other owner", func(r *runs.Run) { r.Owner = f.state.Tokens[1].ID }},
		{"wrong request", func(r *runs.Run) { r.RequestID = disk.ID() }},
		{"other action", func(r *runs.Run) { r.Action = "software.os_update.refresh" }},
		{"unfinished run", func(r *runs.Run) { r.Status = "running" }},
		{"failed target", func(r *runs.Run) { r.Results[0].Status = "failed" }},
		{"other target", func(r *runs.Run) { r.Targets = []string{"plugin:sample"} }},
		{"other result target", func(r *runs.Run) { r.Results[0].Target = "plugin:sample" }},
		{"extra result", func(r *runs.Run) { r.Results = append(r.Results, r.Results[0]) }},
		{"missing reference", func(r *runs.Run) { delete(r.Results[0].Evidence.(M), "ref") }},
		{"mismatched plugin digest", func(r *runs.Run) { r.Results[0].Evidence.(M)["values"].(M)["plugin_sha256"] = strings.Repeat("b", 64) }},
		{"mismatched version", func(r *runs.Run) { r.Results[0].Evidence.(M)["values"].(M)["version"] = "7.4.3" }},
		{"malformed archive digest", func(r *runs.Run) { r.Results[0].Evidence.(M)["values"].(M)["release_sha256"] = "missing" }},
		{"different archive digest", func(r *runs.Run) { r.Results[0].Evidence.(M)["values"].(M)["release_sha256"] = strings.Repeat("b", 64) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := runs.ID(owner, key)
			old, err := f.s.runs.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := f.s.runs.Save(old); err != nil {
					t.Fatal(err)
				}
			})
			bad, err := f.s.runs.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			tc.edit(&bad)
			if err := f.s.runs.Save(bad); err != nil {
				t.Fatal(err)
			}
			rejected := plan(f.admin, in)
			if rejected.Code != missing.Code || rejected.Body.String() != missing.Body.String() {
				t.Fatalf("invalid receipt returned HTTP %d, expected the same response as a missing receipt (HTTP %d)", rejected.Code, missing.Code)
			}
		})
	}
	if f.model.Calls["osIntent"] != 0 || f.model.Calls["osChange"] != 0 {
		t.Fatal("receipt inspection reached staging")
	}
}

func TestPreparedOSApplyRejectsHostDriftBeforeFirstPlan(t *testing.T) {
	for _, changed := range []string{"host", "os-registration"} {
		t.Run(changed, func(t *testing.T) {
			f, key := preparedApplyFixture(t, false)
			f.model.Versions[changed] += "-changed"
			pre, _ := paths(preparedApplyAction)
			plan := func(key string) *httptest.ResponseRecorder {
				return f.req("POST", pre, f.admin, "", M{"action": preparedApplyAction, "input": M{"prepared_request": key}})
			}
			rejected := plan(key)
			check(t, rejected, 502)
			missing := plan(disk.ID())
			if missing.Code != rejected.Code || missing.Body.String() != rejected.Body.String() || f.model.Calls["osIntent"] != 0 || f.model.Calls["osChange"] != 0 {
				t.Fatal("old receipt disclosed a prior identity or reached staging")
			}
		})
	}
}

func TestPreparedOSApplyAuthorizationAndStalePlans(t *testing.T) {
	f, key := preparedApplyFixture(t, false)
	pre, apply := paths(preparedApplyAction)
	in := M{"prepared_request": key}
	body := M{"action": preparedApplyAction, "input": in}
	f.state.Tokens[0].Actions = []string{catalog.OSPrepare}
	f.save()
	check(t, f.req("POST", pre, f.admin, "", body), 403)
	f.state.Tokens[0].Actions = []string{catalog.OSPrepare, preparedApplyAction}
	f.state.Tokens[0].Targets = []string{"plugin:sample"}
	f.save()
	check(t, f.req("POST", pre, f.admin, "", body), 403)
	f.state.Tokens[0].Targets = []string{"host"}
	f.state.Mode = config.RO
	f.save()
	check(t, f.req("POST", pre, f.admin, "", body), 403)
	f.state.Mode = config.RW
	f.save()

	for _, tc := range []struct {
		state         map[string]string
		field, change string
	}{
		{f.model.Versions, "os-registration", "other-registration"},
		{f.model.Versions, "host", "another-boot"},
		{f.model.OS, "candidate_sha256", strings.Repeat("0", 64)},
		{f.model.OS, "target", "7.4.3"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			plan := f.domainPlan(preparedApplyAction, in)
			old := tc.state[tc.field]
			defer func() { tc.state[tc.field] = old }()
			tc.state[tc.field] = tc.change
			check(t, f.req("POST", apply, f.admin, disk.ID(), M{"plan": plan, "input": in}), 409)
		})
	}
	t.Run("receipt changed after planning", func(t *testing.T) {
		plan := f.domainPlan(preparedApplyAction, in)
		id := runs.ID(f.state.Tokens[0].ID, key)
		prepared, err := f.s.runs.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		changed := prepared
		changed.Status = "failed"
		if err := f.s.runs.Save(changed); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := f.s.runs.Save(prepared); err != nil {
				t.Fatal(err)
			}
		})
		check(t, f.req("POST", apply, f.admin, disk.ID(), M{"plan": plan, "input": in}), 409)
	})
	plan := f.domainPlan(preparedApplyAction, in)
	afterTTL := f.s.Now().Add(f.s.TTL + time.Second)
	f.s.Now = func() time.Time { return afterTTL }
	check(t, f.req("POST", apply, f.admin, disk.ID(), M{"plan": plan, "input": in}), 410)
	if f.model.Calls["osChange"] != 0 || f.model.Calls["osIntent"] != 0 {
		t.Fatal("denied, expired or stale selection reached staging")
	}
}

func TestPreparedOSApplyPublicCLIAcrossRestarts(t *testing.T) {
	for _, tc := range []struct {
		name, installedAfter string
		downgrade            bool
	}{
		{"reported upgrade", "7.4.2", false},
		{"explicit downgrade", "7.4.1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, key := preparedApplyFixture(t, tc.downgrade)
			srv := httptest.NewServer(f.s)
			t.Cleanup(func() { srv.Close() })
			restart := func() {
				srv.Close()
				native := f.s.Adapters
				f.restart()
				f.s.Adapters = native
				srv = httptest.NewServer(f.s)
			}
			file := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(file, []byte(f.admin), 0600); err != nil {
				t.Fatal(err)
			}
			run := func(want int, args ...string) M {
				t.Helper()
				var out, stderr bytes.Buffer
				if code := cli.Main(append([]string{"--server", srv.URL, "--token-file", file, "--json"}, args...), &out, &stderr, "test"); code != want {
					t.Fatalf("%s returned %d, expected %d: %s", args[0], code, want, stderr.String())
				}
				if want != 0 {
					return nil
				}
				var m M
				if err := json.Unmarshal(out.Bytes(), &m); err != nil {
					t.Fatal(err)
				}
				return m
			}
			restart()
			in := `{"prepared_request":"` + key + `"}`
			plan := run(0, "plan", preparedApplyAction, "--input", in)["id"].(string)
			run(2, "call", preparedApplyAction, "--plan", plan, "--input", in)
			if f.model.Calls["osChange"] != 0 {
				t.Fatal("unconfirmed call staged a release")
			}
			stageKey := disk.ID()
			args := []string{"call", preparedApplyAction, "--input", in, "--apply", "--request-id", stageKey}
			staged := run(0, append(args, "--plan", plan)...)
			if staged["status"] != "running" || staged["request_id"] != stageKey || staged["owner"] != f.state.Tokens[0].ID || f.model.Calls["osChange"] != 1 {
				t.Fatal("CLI did not persist a pending host update")
			}
			restart()
			if !reflect.DeepEqual(run(0, "run", "lookup", stageKey), staged) || !reflect.DeepEqual(run(0, args...), staged) {
				t.Fatal("same-boot replay changed pending staging evidence")
			}
			f.model.Versions["host"] = "next-boot"
			f.model.OS["installed"] = tc.installedAfter
			observed := run(0, "run", "lookup", stageKey)
			if observed["status"] != "succeeded" || observed["id"] != staged["id"] || observed["results"].([]any)[0].(M)["status"] != "succeeded" || !reflect.DeepEqual(run(0, args...), observed) || f.model.Calls["osChange"] != 1 {
				t.Fatal("new-boot lookup or replay did not preserve a single verified dispatch")
			}
		})
	}
}
