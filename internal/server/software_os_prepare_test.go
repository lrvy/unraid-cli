package server

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func init() { domainWorkflowTests[catalog.OSPrepare] = testSoftwareOSPrepare }

func prepareReleaseFixture(t *testing.T) (*domainsFixture, string, string) {
	t.Helper()
	f := setupDomains(t)
	sha := strings.Repeat("a", 64)
	manifest := "<PLUGIN name='sample'/>"
	f.model.OS["installed"] = "7.4.1"
	f.model.OS["report_status"] = "update_available"
	f.model.OS["report_version"] = "7.4.2"
	f.model.OS["report_sha256"] = sha
	f.model.OS["report_eligible"] = "true"
	f.model.Versions["os-registration"] = "fixture-revision"
	f.model.Configs["os-release:"+sha] = map[string]string{"version": "7.4.2", "manifest": manifest}
	return f, sha, disk.Hash([]byte(manifest))
}

func testSoftwareOSPrepare(t *testing.T) {
	const action = catalog.OSPrepare
	f, sha, pluginSHA := prepareReleaseFixture(t)
	input := M{"sha256": sha}
	pre, apply := paths(action)
	body := M{"action": action, "input": input}
	f.state.Tokens[0].Actions = []string{"software.os_update.apply"}
	f.save()
	check(t, f.req("POST", pre, f.admin, "", body), 403)
	f.state.Tokens[0].Actions = []string{action}
	f.state.Tokens[0].Targets = []string{"plugin:sample"}
	f.save()
	check(t, f.req("POST", pre, f.admin, "", body), 403)
	f.state.Tokens[0].Targets = []string{"host"}
	f.state.Mode = config.RO
	f.save()
	check(t, f.req("POST", pre, f.admin, "", body), 403)
	f.state.Mode = config.RW
	f.save()

	for _, invalid := range []M{{}, {"sha256": strings.ToUpper(sha)}, {"sha256": sha[:63]}, {"sha256": sha, "target": "host"}, {"sha256": sha, "url": "https://example.invalid"}, {"sha256": sha, "keyfile": "unused"}} {
		check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": invalid}), 422)
	}
	if f.model.Calls["osPrepareVersion"] != 0 {
		t.Fatal("denied request reached the adapter")
	}
	for _, key := range []string{"os-registration", "host"} {
		plan := f.domainPlan(action, input)
		f.model.Versions[key] += "-changed"
		check(t, f.req("POST", apply, f.admin, "stale-"+key, M{"plan": plan, "input": input}), 409)
	}
	plan := f.domainPlan(action, input)
	f.model.OS["candidate_sha256"] = strings.Repeat("c", 64)
	check(t, f.req("POST", apply, f.admin, "stale-cache", M{"plan": plan, "input": input}), 409)
	if f.model.Calls["prepareOS"] != 0 {
		t.Fatal("stale plan reached the publisher")
	}
	plan = f.domainPlan(action, input)
	run := f.domainApply(action, input, plan, "prepare-release")
	row := run["results"].([]any)[0].(M)
	want := M{"ref": "os-release-plg:7.4.2:" + pluginSHA, "values": M{"version": "7.4.2", "release_sha256": sha, "plugin_sha256": pluginSHA}}
	if run["status"] != "succeeded" || row["target"] != "host" || !reflect.DeepEqual(row["evidence"], want) ||
		f.model.OS["installed"] != "7.4.1" || f.model.OS["target"] != "7.4.2" || f.model.OS["candidate_sha256"] != pluginSHA || f.model.Calls["osChange"] != 0 {
		t.Fatal(run)
	}
	got := check(t, f.req("GET", "/runs/by-request/prepare-release", f.admin, "", nil), 200)
	if !reflect.DeepEqual(got, run) || !reflect.DeepEqual(f.domainApply(action, input, plan, "prepare-release"), run) || f.model.Calls["prepareOS"] != 1 {
		t.Fatal("changed or repeated release receipt")
	}
	plan = f.domainPlan(action, input)
	f.model.Configs["os-release:"+sha]["version"] = "7.4.3"
	run = f.domainApply(action, input, plan, "mismatch-release")
	row = run["results"].([]any)[0].(M)
	if run["status"] != "failed" || row["evidence"] != nil || f.model.OS["candidate_sha256"] != pluginSHA {
		t.Fatal(run)
	}
}

type badPublisherReceipt struct {
	adapters.Software
	evidence adapters.Reference
}

func (b badPublisherReceipt) PrepareOS(context.Context, adapters.OSReleaseSelection, string) (adapters.Reference, error) {
	return b.evidence, nil
}

func TestOSPrepareSuppressesMalformedReceipt(t *testing.T) {
	for _, name := range []string{"private field", "release sha differs from selected digest", "manifest digest differs from ref", "unexpected version in ref", "missing manifest digest"} {
		t.Run(name, func(t *testing.T) {
			f, sha, plg := prepareReleaseFixture(t)
			evidence := adapters.Reference{Ref: "os-release-plg:7.4.2:" + plg, Values: map[string]string{"version": "7.4.2", "release_sha256": sha, "plugin_sha256": plg}}
			switch name {
			case "private field":
				evidence.Values["private"] = "fixture-private"
			case "release sha differs from selected digest":
				evidence.Values["release_sha256"] = strings.Repeat("0", 64)
			case "manifest digest differs from ref":
				evidence.Values["plugin_sha256"] = strings.Repeat("0", 64)
			case "unexpected version in ref":
				evidence.Ref = "os-release-plg:7.4.3:" + plg
			case "missing manifest digest":
				delete(evidence.Values, "plugin_sha256")
			}
			f.s.Software = badPublisherReceipt{f.s.Software, evidence}
			in := M{"sha256": sha}
			run := f.domainApply(catalog.OSPrepare, in, f.domainPlan(catalog.OSPrepare, in), "bad-publisher-receipt")
			if run["status"] != "unknown" || run["results"].([]any)[0].(M)["evidence"] != nil {
				t.Fatal("malformed evidence was accepted")
			}
			lookup := check(t, f.req("GET", "/runs/by-request/bad-publisher-receipt", f.admin, "", nil), 200)
			if !reflect.DeepEqual(run, lookup) {
				t.Fatal("malformed evidence persisted")
			}
		})
	}
}
