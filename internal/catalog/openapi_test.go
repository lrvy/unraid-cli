package catalog

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func TestPlanSchemaBindsEachVisibleActionToItsInput(t *testing.T) {
	remove, _ := Find("docker.container", "remove")
	exec, _ := Find("docker.container", "exec")
	logs, _ := Find("docker.container.logs", "get")
	for _, visible := range [][]Action{{exec, remove, logs}, {remove, logs}, {logs}} {
		paths := OpenAPI(visible, "test")["paths"].(M)
		if _, ok := paths["/workflows/docker.container.logs/plans"]; ok {
			t.Fatal("a read action advertised a plan")
		}
		path, found := paths["/workflows/docker.container/plans"]
		expected := visible[:len(visible)-1]
		if len(expected) == 0 {
			if found {
				t.Fatal("plan route advertised with no visible writes")
			}
			continue
		}
		op := path.(M)["post"].(M)
		content := op["requestBody"].(M)["content"].(M)["application/json"].(M)
		variants := content["schema"].(M)["oneOf"].([]M)
		if len(variants) != len(expected) {
			t.Fatalf("plan variants = %d, want %d", len(variants), len(expected))
		}
		for i, a := range expected {
			props := variants[i]["properties"].(M)
			names := props["action"].(M)["enum"].([]string)
			if !slices.Equal(names, []string{a.ID[len(a.Workflow())+1:], a.ID}) || !reflect.DeepEqual(props["input"], a.Input) {
				t.Fatalf("wrong plan body for %s", a.ID)
			}
		}
	}
}

func TestBatchTargetLimits(t *testing.T) {
	ids, names := make([]any, 3000), make([]any, 3000)
	for i := range ids {
		ids[i] = fmt.Sprintf("%064x", i+1)
		names[i] = fmt.Sprintf("item-%04d", i+1)
	}
	a, _ := Find("docker.containers", "rebuild_all")
	run := OpenAPI([]Action{a}, "test")["components"].(M)["schemas"].(M)["Run"].(Schema).OneOf[0]
	if !run.Properties["targets"].Valid(ids[:maxExplicitTargets]) || !run.Properties["members"].Valid(ids) {
		t.Fatal("OpenAPI Run must allow a full batch and larger wildcard expansions")
	}
	for _, tc := range []struct {
		workflow, action string
		input            M
		field            string
		values           []any
		limit            int
	}{
		{"docker.lifecycle", "stop", M{}, "targets", ids, maxExplicitTargets},
		{"docker.containers", "rebuild_all", M{}, "targets", ids, maxExplicitTargets},
		{"docker.container", "update_image", M{"target": ids[0]}, "networks", names, maxExplicitTargets - 1},
		{"software.plugins", "update_all", M{}, "targets", names, maxExplicitTargets},
		{"software.plugins", "remove_selected", M{"confirm": true}, "targets", names, maxExplicitTargets},
		{"system.tasks", "clear", M{}, "targets", ids, maxExplicitTargets},
	} {
		t.Run(tc.workflow+"."+tc.action, func(t *testing.T) {
			a, _ := Find(tc.workflow, tc.action)
			tc.input[tc.field] = tc.values[:tc.limit]
			targets, err := a.Targets(tc.input)
			if err != nil || len(targets) != maxExplicitTargets || !a.Output.Properties["targets"].Valid(ids[:len(targets)]) {
				t.Fatalf("full batch: %d targets, error %v", len(targets), err)
			}
			if providers, ok := a.Output.Properties["network_providers"]; ok && !providers.Valid(ids[:tc.limit]) {
				t.Fatal("receipt cannot hold one provider per rebuild target")
			}
			for _, n := range []int{tc.limit + 1, len(tc.values)} {
				tc.input[tc.field] = tc.values[:n]
				if a.Input.Valid(tc.input) {
					t.Errorf("accepted %d explicit %s", n, tc.field)
				}
			}
		})
	}
}
