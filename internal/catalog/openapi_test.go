package catalog

import (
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
