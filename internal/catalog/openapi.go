package catalog

import (
	"cmp"
	"strings"
)

type M = map[string]any

func media(schema any) M       { return M{"schema": schema} }
func jsonContent(schema any) M { return M{"application/json": media(schema)} }
func response(description string, content M) M {
	return M{"description": description, "content": content}
}
func parameter(name, location string, required bool) M {
	return M{"name": name, "in": location, "schema": Str, "required": required}
}

// OpenAPI uses concrete workflow/action paths so hidden actions are not advertised.
func OpenAPI(actions []Action, version string) M {
	paths := M{}
	obj := Schema{Type: "object"}
	add := func(method, path string, in, out any) M {
		op := M{"responses": M{
			"200":     response("Success", jsonContent(out)),
			"default": response("Error", jsonContent(M{"$ref": "#/components/schemas/Error"})),
		}}
		if in != nil {
			op["requestBody"] = M{"required": true, "content": jsonContent(in)}
		}
		var params []M
		for _, s := range strings.Split(path, "/") {
			if strings.HasPrefix(s, "{") {
				params = append(params, parameter(strings.Trim(s, "{}"), "path", true))
			}
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		paths[path] = M{method: op}
		return op
	}
	for _, p := range []string{"/info", "/domains", "/workflows", "/openapi.json"} {
		add("get", p, nil, obj)
	}
	for _, p := range []string{"/runs/{id}", "/runs/by-request/{requestId}"} {
		add("get", p, nil, M{"$ref": "#/components/schemas/Run"})
	}
	cred := Object(map[string]Schema{
		"action": Str, "target": Str, "secret": Str, "value": Str,
		"kind": pattern(`^(text|password|license_key|json)?$`),
	}, "action", "target")
	add("post", "/credentials", cred, Object(map[string]Schema{"ref": Str}, "ref"))
	binary := M{"type": "string", "format": "binary"}
	upload := add("post", "/artifacts", nil, obj)
	filename := parameter("X-Filename", "header", false)
	filename["description"] = "Required for raw uploads"
	upload["parameters"] = []M{filename, parameter("X-Action", "header", false), parameter("X-Target", "header", false)}
	upload["requestBody"] = M{"required": true, "content": M{
		"application/octet-stream": media(binary),
		"multipart/form-data":      media(M{"type": "object", "required": []string{"file"}, "properties": M{"file": binary}}),
	}}
	download := add("get", "/artifacts/{id}", nil, obj)
	download["responses"].(M)["200"] = response("Artifact bytes", M{"application/octet-stream": media(binary)})
	planSchemas := make(map[string][]M)
	for _, a := range actions {
		if a.ID == "identity.apikeys.create" {
			add("post", "/issued-keys/{ref}/claim", Object(map[string]Schema{"target": Str}, "target"), Object(map[string]Schema{"key": Str}, "key"))
		}
		p := "/workflows/" + a.Workflow()
		add("get", p, nil, obj)
		verb := strings.TrimPrefix(a.ID, a.Workflow()+".")
		if a.Preflight {
			planSchemas[p] = append(planSchemas[p], M{
				"type": "object", "required": []string{"action", "input"}, "additionalProperties": false,
				"properties": M{
					"action": M{"type": "string", "enum": []string{verb, a.ID}},
					"input":  a.Input,
				},
			})
		}
		path := p + "/actions/" + verb
		required := []string{"input"}
		if a.Preflight {
			required = append(required, "plan")
		}
		op := add("post", path, Object(map[string]Schema{"input": a.Input, "plan": Str}, required...), a.Output)
		op["x-action"] = a
		op["operationId"] = strings.ReplaceAll(a.ID, ".", "_")
		op["summary"] = a.SummaryOrTitle()
		op["x-mcp"] = a.MCPHints()
		op["x-unraid-backend"] = cmp.Or(a.Backend, "local")
		if len(a.Requires) > 0 {
			op["x-unraid-requires"] = a.Requires
		}
		if a.Effect != "read" {
			op["parameters"] = []M{parameter("Idempotency-Key", "header", true)}
		}
	}
	for path, variants := range planSchemas {
		add("post", path+"/plans", M{"oneOf": variants}, obj)
	}
	return M{
		"openapi": "3.0.3", "info": M{"title": "Unraid Agent", "version": version},
		"servers": []M{{"url": "/api/v2"}}, "paths": paths, "security": []M{{"bearer": []string{}}},
		"components": M{
			"securitySchemes": M{"bearer": M{"type": "http", "scheme": "bearer"}},
			"schemas":         M{"Error": Object(map[string]Schema{"code": Str, "message": Str, "missing": {Type: "array", Items: &Str}}, "code", "message"), "Run": runSchema(obj)},
		},
	}
}
