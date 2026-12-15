package server

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/config"
)

func init() {
	for _, action := range []string{"software.community_apps.install", "software.community_apps.search", "software.plugin.update", "software.plugin.install_url", "software.plugin.install_language", "software.language.remove", "software.language.update", "software.language.check_updates", "software.languages.get", "software.plugins.update_all", "software.plugins.remove_selected", "software.plugin.reinstall", "software.plugin.check_updates", "software.os_update.apply", "software.os_rollback"} {
		domainWorkflowTests[action] = func(t *testing.T) { testSoftwareWorkflow(t, action) }
	}
}

func testSoftwareWorkflow(t *testing.T, action string) {
	f := setupDomains(t)
	in := M{"target": "sample"}
	key := "plugin:sample"
	switch action {
	case "software.community_apps.install", "software.community_apps.search":
		id := strings.Repeat("e", 64)
		in = M{"target": id}
		key = "package:" + id
		f.model.Versions[key] = "demo"
	case "software.plugin.install_url":
		in["url"] = "https://example.org/sample.plg"
	case "software.plugin.install_language", "software.language.remove", "software.language.update", "software.language.check_updates", "software.languages.get":
		key = "plugin:lang-de_DE"
		in["target"] = "lang-de_DE"
		f.model.Versions[key] = "initial"
		f.model.Installed["lang-de_DE"] = action != "software.plugin.install_language"
	case "software.plugins.update_all", "software.plugins.remove_selected":
		in = M{"targets": []string{"sample", "second"}}
		f.model.Versions["plugin:second"] = "initial"
	case "software.os_update.apply", "software.os_rollback":
		in = M{}
		key = "host"
		f.model.OS["target"] = "7.4.10"
	}
	if action == "software.plugins.remove_selected" || action == "software.plugin.reinstall" {
		in["confirm"] = true
	}
	pre, apply := paths(action)
	f.state.Tokens[0].Targets = []string{"plugin:another"}
	f.save()
	if action == "software.community_apps.search" || action == "software.languages.get" {
		check(t, f.req("POST", apply, f.admin, "", M{"input": in}), 403)
		f.state.Tokens[0].Targets = []string{key}
		f.save()
		got := check(t, f.req("POST", apply, f.admin, "", M{"input": in}), 200)
		if action == "software.languages.get" {
			rows := got["items"].([]any)
			if len(rows) != 1 || rows[0].(M)["id"] != "lang-de_DE" {
				t.Fatal(got)
			}
		} else if len(got["items"].([]any)) != 1 {
			t.Fatal(got)
		}
		return
	}
	check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
	if action == "software.plugin.check_updates" || action == "software.language.check_updates" {
		testSoftwareUpdateCheck(t, f, action, in, key)
		return
	}
	f.state.Tokens[0].Targets = []string{key}
	f.save()
	if action == "software.plugins.update_all" || action == "software.plugins.remove_selected" {
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
		f.state.Tokens[0].Targets = append(f.state.Tokens[0].Targets, "plugin:second")
		f.save()
	}
	plan := f.domainPlan(action, in)
	f.model.Versions[key] = "changed"
	check(t, f.req("POST", apply, f.admin, "stale", M{"plan": plan, "input": in}), 409)
	if f.model.Calls["changePlugin"]+f.model.Calls["osChange"] != 0 {
		t.Fatal("stale mutation")
	}
	if action == "software.plugins.update_all" || action == "software.plugins.remove_selected" {
		f.model.Fail["plugin:second"] = true
	}
	out := f.domainApply(action, in, f.domainPlan(action, in), "confirmed")
	if action == "software.community_apps.install" {
		if out["status"] != "succeeded" || !f.model.Installed[key] {
			t.Fatal(out)
		}
		return
	}
	switch action {
	case "software.language.remove":
		if out["status"] != "succeeded" || f.model.Installed["lang-de_DE"] {
			t.Fatal(out)
		}
	case "software.plugins.update_all", "software.plugins.remove_selected":
		if out["status"] != "partial" || len(out["results"].([]any)) != 2 {
			t.Fatal(out)
		}
	case "software.os_update.apply", "software.os_rollback":
		if out["status"] != "running" {
			t.Fatal(out)
		}
		check(t, f.req("GET", "/runs/by-request/confirmed", f.admin, "", nil), 200)
		f.model.Versions["host"] = "another-boot"
		f.model.OS["installed"] = "7.4.10"
		got := check(t, f.req("GET", "/runs/by-request/confirmed", f.admin, "", nil), 200)
		if got["status"] != "succeeded" || f.model.Calls["osChange"] != 1 {
			t.Fatal(got)
		}
	default:
		if out["status"] != "succeeded" || f.model.Calls["changePlugin"] != 1 {
			t.Fatal(out)
		}
	}
}

func testSoftwareUpdateCheck(t *testing.T, f *domainsFixture, action string, in M, key string) {
	pre, apply := paths(action)
	cache := action + ":" + in["target"].(string)
	f.state.Tokens[0].Grants = []config.Grant{{Action: action, Targets: []string{key}}}
	session := f.mcpInit(f.admin)
	for _, modes := range []struct{ global, software string }{{config.RO, config.RW}, {config.RW, config.RO}} {
		f.state.Mode, f.state.Domains["software"] = modes.global, modes.software
		f.save()
		doc := check(t, f.req("GET", "/openapi.json", f.admin, "", nil), 200)
		tools := f.mcpResult(f.admin, session, "tools/list", M{})["tools"].([]any)
		if doc["paths"].(M)[apply] != nil || len(tools) != 0 {
			t.Fatalf("refresh advertised under read-only ceiling: %+v", modes)
		}
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": in}), 403)
		check(t, f.req("POST", apply, f.admin, "", M{"input": in}), 403)
		if f.model.Calls["checkPlugin"] != 0 || f.model.Versions[cache] != "" {
			t.Fatal("read-only request refreshed the cache")
		}
	}

	f.state.Mode, f.state.Domains["software"] = config.RW, config.RW
	f.save()
	check(t, f.req("POST", apply, f.admin, "refresh", M{"input": in}), 409)
	plan := f.domainPlan(action, in)
	check(t, f.req("POST", apply, f.admin, "", M{"plan": plan, "input": in}), 422)
	f.model.Versions[key] = "1"
	check(t, f.req("POST", apply, f.admin, "stale", M{"plan": plan, "input": in}), 409)
	plan = f.domainPlan(action, in)
	if f.model.Calls["checkPlugin"] != 0 || f.model.Versions[cache] != "" {
		t.Fatal("planning or rejected execution refreshed the cache")
	}

	run := f.domainApply(action, in, plan, "refresh")
	row := run["results"].([]any)[0].(M)
	evidence := row["evidence"].(M)
	digest := f.model.Versions[cache]
	want := M{"id": in["target"], "installed": "1", "available": "2", "sha256": digest}
	if run["status"] != "succeeded" || row["target"] != key || run["request_id"] != "refresh" || len(digest) != 64 ||
		evidence["ref"] != digest || !reflect.DeepEqual(evidence["values"], want) {
		t.Fatal(run)
	}
	lookup := check(t, f.req("GET", "/runs/by-request/refresh", f.admin, "", nil), 200)
	replay := f.domainApply(action, in, plan, "refresh")
	if !reflect.DeepEqual(lookup, run) || !reflect.DeepEqual(replay, run) || f.model.Calls["checkPlugin"] != 1 || f.model.Calls["changePlugin"] != 0 {
		t.Fatal("refresh did not replay a single manager check", replay)
	}
}
