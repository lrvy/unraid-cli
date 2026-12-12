package server

import (
	"reflect"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func init() {
	for _, id := range []string{catalog.IgnoredReleaseList, catalog.IgnoredReleaseAdd, catalog.IgnoredReleaseRemove, catalog.IgnoredReleaseClear} {
		domainWorkflowTests[id] = func(t *testing.T) { testIgnoredWorkflow(t, id) }
	}
}
func testIgnoredWorkflow(t *testing.T, id string) {
	f := setupDomains(t)
	const a, b = "7.4.1", "7.4.2-rc.2"
	const initial = `{"untouched":{"value":1.00},"updateOsIgnoredReleases":["7.4.1","7.4.2-rc.2","7.4.1"]}`
	f.model.Configs["software:release-ignore"] = map[string]string{"json": initial}
	pre, apply := paths(id)
	input := M{"target": a}
	f.state.Tokens[0].Targets = []string{"release:" + b}
	f.save()
	if id == catalog.IgnoredReleaseList {
		check(t, f.req("POST", apply, f.admin, "", M{"input": input}), 403)
		check(t, f.req("POST", apply, f.admin, "", M{"input": M{}}), 403)
		f.state.Tokens[0].Targets = []string{"release:" + a}
		f.save()
		read := check(t, f.req("POST", apply, f.admin, "", M{"input": input}), 200)
		if !reflect.DeepEqual(read["items"], []any{a, a}) {
			t.Fatal(read)
		}
		return
	}
	if id == catalog.IgnoredReleaseClear {
		input = M{"versions": []any{b, a}, "confirm": true}
	}
	check(t, f.req("POST", pre, f.admin, "", M{"input": input, "action": id}), 403)
	f.state.Tokens[0].Targets = []string{"release:" + a, "release:" + b}
	f.save()
	if id == catalog.IgnoredReleaseClear {
		for _, tc := range []struct {
			in     M
			status int
		}{
			{M{"versions": []any{a, a}, "confirm": true}, 422},
			{M{"versions": []any{a, b}, "confirm": false}, 422},
			{M{"versions": []any{a}, "confirm": true}, 502},
			{M{"versions": []any{}, "confirm": true}, 403},
		} {
			check(t, f.req("POST", pre, f.admin, "", M{"input": tc.in, "action": id}), tc.status)
		}
	}
	plan := f.domainPlan(id, input)
	f.model.Configs["software:release-ignore"]["json"] = initial + " "
	check(t, f.req("POST", apply, f.admin, "stale", M{"input": input, "plan": plan}), 409)
	if f.model.Calls["ignoredChange"] != 0 {
		t.Fatal("stale mutation")
	}
	plan = f.domainPlan(id, input)
	got := f.domainApply(id, input, plan, "changed")
	if got["status"] != "succeeded" {
		t.Fatal(got)
	}
	want := map[string]string{
		catalog.IgnoredReleaseAdd:    `{"untouched":{"value":1.00},"updateOsIgnoredReleases":["7.4.1","7.4.2-rc.2","7.4.1","7.4.1"]} `,
		catalog.IgnoredReleaseRemove: `{"untouched":{"value":1.00},"updateOsIgnoredReleases":["7.4.2-rc.2"]} `,
		catalog.IgnoredReleaseClear:  `{"untouched":{"value":1.00},"updateOsIgnoredReleases":[]} `,
	}[id]
	if f.model.Configs["software:release-ignore"]["json"] != want || !reflect.DeepEqual(got, f.domainApply(id, input, plan, "changed")) || f.model.Calls["ignoredChange"] != 1 {
		t.Fatal(f.model.Configs["software:release-ignore"])
	}
}
