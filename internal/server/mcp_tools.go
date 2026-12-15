package server

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/catalog"
)

func mcpToolName(id string) string {
	return "unraid_" + strings.ReplaceAll(id, ".", "_")
}

// Action IDs already contain underscores. Never try to infer the original ID
// from a client's tool name or depend on which grants happen to be visible.
func indexMCPTools(actions []catalog.Action) (map[string]string, error) {
	index := make(map[string]string, len(actions))
	for _, a := range actions {
		name := mcpToolName(a.ID)
		if other, ok := index[name]; ok {
			return nil, fmt.Errorf("MCP tool name %q collides for %q and %q", name, other, a.ID)
		}
		index[name] = a.ID
	}
	return index, nil
}

type mcpTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema catalog.Schema  `json:"inputSchema"`
	Annotations map[string]bool `json:"annotations"`
}

// Keep the catalog's direct input form. Add transport controls to each closed
// alternative, not to a shared catalog map or to a nested domain object.
func mcpWriteSchema(schema catalog.Schema, preflight bool) catalog.Schema {
	if len(schema.OneOf) != 0 {
		schema.OneOf = slices.Clone(schema.OneOf)
		for i, variant := range schema.OneOf {
			schema.OneOf[i] = mcpWriteSchema(variant, preflight)
		}
		return schema
	}
	schema.Properties = maps.Clone(schema.Properties)
	if schema.Properties == nil {
		schema.Properties = make(map[string]catalog.Schema)
	}
	schema.Properties["request_id"] = catalog.Str
	if preflight {
		schema.Properties["plan"] = catalog.Bool
		schema.Properties["plan_id"] = catalog.Str
	}
	return schema
}

func (s *Server) listMCPTools(r *http.Request) []mcpTool {
	actions := s.visibleActions(auth.From(r.Context()), s.registry.Snapshot(r.Context()))
	tools := make([]mcpTool, 0, len(actions))
	for _, a := range actions {
		schema, desc := a.Input, a.SummaryOrTitle()
		if a.Effect != "read" {
			schema = mcpWriteSchema(schema, a.Preflight)
			if a.Preflight {
				desc += ". Set plan=true to preview; supply plan_id and request_id to apply."
			} else {
				desc += ". Supply a unique request_id."
			}
		}
		tools = append(tools, mcpTool{Name: mcpToolName(a.ID), Description: desc, InputSchema: schema, Annotations: a.MCPHints()})
	}
	slices.SortFunc(tools, func(a, b mcpTool) int { return strings.Compare(a.Name, b.Name) })
	return tools
}

// The workflow already emits the validated JSON result, plan, receipt or
// failure. Capture it in-process for MCP's text and structured representations.
type mcpWorkflowResponse struct {
	bytes.Buffer
	header http.Header
	status int
}

func (w *mcpWorkflowResponse) Header() http.Header    { return w.header }
func (w *mcpWorkflowResponse) WriteHeader(status int) { w.status = status }

// Optional controls must have the advertised type. In particular a malformed
// plan flag must never silently turn a preview into an apply.
func takeMCPControl[T bool | string](args M, name string) (T, bool) {
	raw, present := args[name]
	delete(args, name)
	value, ok := raw.(T)
	return value, !present || ok
}

func (s *Server) callMCPTool(w http.ResponseWriter, r *http.Request, q mcpRequest) {
	var params struct {
		Name      string `json:"name"`
		Arguments M      `json:"arguments"`
	}
	params.Arguments = M{} // omitted arguments mean {}, not an explicit null
	if json.Unmarshal(q.Params, &params) != nil || params.Name == "" || params.Arguments == nil {
		q.fail(w, 200, -32602, "Invalid params")
		return
	}
	id, ok := s.mcpTools[params.Name]
	if !ok {
		q.fail(w, 200, -32602, "Unknown tool")
		return
	}
	input := params.Arguments
	planning, planOK := takeMCPControl[bool](input, "plan")
	planID, idOK := takeMCPControl[string](input, "plan_id")
	key, keyOK := takeMCPControl[string](input, "request_id")
	if !planOK || !idOK || !keyOK {
		q.fail(w, 200, -32602, "Invalid workflow controls")
		return
	}
	// A JSON-RPC ID is not a durable request key. Preserve the REST header
	// if supplied, or bind an explicit request_id to the same run lease.
	if key != "" {
		if h := r.Header.Get("Idempotency-Key"); h != "" && key != h {
			q.fail(w, 200, -32602, "Invalid request_id")
			return
		}
		r = r.Clone(r.Context())
		r.Header.Set("Idempotency-Key", key)
	}
	workflow, name, _ := strings.CutLast(id, ".")
	body := envelope{Input: input, Plan: planID}
	if planning {
		body.Action, name = name, ""
	}
	out := &mcpWorkflowResponse{header: make(http.Header)}
	s.runWorkflow(out, r, workflow, name, body)
	if out.status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
		q.fail(w, out.status, -32000, "Unauthorized")
		return
	}
	data := bytes.TrimSpace(out.Bytes())
	result := M{"isError": out.status >= 400, "content": []M{{"type": "text", "text": string(data)}}}
	if len(data) > 0 && data[0] == '{' {
		result["structuredContent"] = jsontext.Value(data)
	}
	q.result(w, result)
}
