package catalog

import (
	"encoding/json"
	"strings"
	"testing"
)

// Every operation must be discoverable and classifiable by an agent: a stable
// operationId, a human summary, and MCP tool-annotation hints.
func TestOpenAPICarriesAgentMetadata(t *testing.T) {
	spec := OpenAPI(Actions, "test")
	b, e := json.Marshal(spec)
	if e != nil {
		t.Fatal(e)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string          `json:"operationId"`
			Summary     string          `json:"summary"`
			MCP         map[string]bool `json:"x-mcp"`
			Action      struct {
				ID string `json:"id"`
			} `json:"x-action"`
		} `json:"paths"`
	}
	if json.Unmarshal(b, &doc) != nil {
		t.Fatal("spec is not an object")
	}
	n := 0
	for path, ops := range doc.Paths {
		for method, op := range ops {
			if op.Action.ID == "" {
				continue
			}
			n++
			if op.OperationID != strings.ReplaceAll(op.Action.ID, ".", "_") {
				t.Fatalf("%s %s: operationId %q", method, path, op.OperationID)
			}
			if op.Summary == "" {
				t.Fatalf("%s %s: empty summary", method, path)
			}
			for _, hint := range []string{"readOnlyHint", "destructiveHint", "idempotentHint", "openWorldHint"} {
				if _, ok := op.MCP[hint]; !ok {
					t.Fatalf("%s %s: missing %s", method, path, hint)
				}
			}
			if op.MCP["readOnlyHint"] == op.MCP["destructiveHint"] {
				t.Fatalf("%s %s: contradictory hints", method, path)
			}
		}
	}
	if n != len(Actions) {
		t.Fatalf("annotated %d of %d actions", n, len(Actions))
	}
}

func TestSummaryOrTitle(t *testing.T) {
	a := Action{ID: "storage.array.status.get"}
	if got := a.SummaryOrTitle(); got != "Storage array status" {
		t.Fatalf("summary: %q", got)
	}
	b := Action{ID: "shares.jobs.enqueue", Summary: "Enqueue a share job"}
	if b.SummaryOrTitle() != "Enqueue a share job" {
		t.Fatal("explicit summary lost")
	}
}
