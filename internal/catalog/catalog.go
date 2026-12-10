// Package catalog is the wire contract for action discovery, validation and documentation.
package catalog

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
)

type Schema struct {
	Type       string            `json:"type"`
	Properties map[string]Schema `json:"properties,omitempty"`
	Required   []string          `json:"required,omitempty"`
	Items      *Schema           `json:"items,omitempty"`
	Pattern    string            `json:"pattern,omitempty"`
	Minimum    int               `json:"minimum,omitempty"`
	Maximum    int               `json:"maximum,omitempty"`
	MinItems   int               `json:"minItems,omitempty"`
	MaxItems   int               `json:"maxItems,omitempty"`
	Additional *bool             `json:"additionalProperties,omitempty"`
	OneOf      []Schema          `json:"oneOf,omitempty"`
}

func Object(p map[string]Schema, required ...string) Schema {
	no := false
	return Schema{Type: "object", Properties: p, Required: required, Additional: &no}
}

var Str = Schema{Type: "string"}
var Number = Schema{Type: "integer"}
var Bool = Schema{Type: "boolean"}

func array(s Schema, max int) Schema {
	return Schema{Type: "array", Items: &s, MinItems: 1, MaxItems: max}
}
func (s Schema) Valid(v any) bool {
	switch s.Type {
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			return false
		}
		for _, k := range s.Required {
			if _, ok := m[k]; !ok {
				return false
			}
		}
		for k, val := range m {
			p, ok := s.Properties[k]
			if !ok {
				if s.Additional != nil && !*s.Additional {
					return false
				}
				continue
			}
			if !p.Valid(val) {
				return false
			}
		}
	case "string":
		x, ok := v.(string)
		if !ok {
			return false
		}
		if s.Pattern != "" {
			ok, _ = regexp.MatchString(s.Pattern, x)
			return ok
		}
	case "integer":
		x, ok := v.(float64)
		return ok && math.Trunc(x) == x && (s.Minimum == 0 || x >= float64(s.Minimum)) && (s.Maximum == 0 || x <= float64(s.Maximum))
	case "array":
		a, ok := v.([]any)
		if !ok || len(a) < s.MinItems || s.MaxItems != 0 && len(a) > s.MaxItems {
			return false
		}
		for _, x := range a {
			if !s.Items.Valid(x) {
				return false
			}
		}
	case "boolean":
		_, ok := v.(bool)
		return ok
	}
	if len(s.OneOf) > 0 {
		n := 0
		for _, o := range s.OneOf {
			if o.Valid(v) {
				n++
			}
		}
		return n == 1
	}
	return true
}

type Action struct {
	Backend   string   `json:"backend,omitempty"`
	Requires  []string `json:"requires,omitempty"`
	ID        string   `json:"id"`
	Effect    string   `json:"effect"`
	Target    string   `json:"target_kind"`
	Input     Schema   `json:"input_schema"`
	Output    Schema   `json:"output_schema"`
	Preflight bool     `json:"preflight"`
	Evidence  string   `json:"completion_evidence"`
}

func (a Action) Workflow() string {
	return a.ID[:strings.LastIndexByte(a.ID, '.')]
}
func (a Action) Domain() string { d, _, _ := strings.Cut(a.ID, "."); return d }

var Actions = definitions()

// Mutating actions return a run; the native evidence type varies by action.
func runSchema(evidence Schema) Schema {
	row := Object(map[string]Schema{"target": Str, "status": Str, "evidence": evidence}, "target", "status")
	return Object(map[string]Schema{"id": Str, "request_id": Str, "owner": Str, "action": Str, "input_hash": Str, "targets": array(Str, 64), "status": Str, "created": Str, "results": {Type: "array", Items: &row}}, "id", "request_id", "owner", "action", "input_hash", "targets", "status", "created", "results")
}

func definitions() []Action {
	id := Schema{Type: "string", Pattern: "^[0-9a-f]{64}$"}
	single := Object(map[string]Schema{"target": id}, "target")
	batch := Object(map[string]Schema{"targets": array(id, 64)}, "targets")
	multi := Schema{Type: "object", OneOf: []Schema{single, batch}}
	container := Object(map[string]Schema{"id": id, "state": Str, "version": Str, "started_at": Str}, "id", "state", "version")
	host := Schema{Type: "string", Pattern: "^host$"}
	hostInput := Object(map[string]Schema{"target": host})
	exec := Object(map[string]Schema{"target": host, "argv": array(Str, 128), "timeout": {Type: "integer", Minimum: 1, Maximum: 300}}, "argv")
	result := Object(map[string]Schema{"exit_code": Number, "stdout": Str, "stderr": Str, "truncated": Bool, "timeout": Bool}, "stdout", "stderr", "truncated", "timeout")
	info := Object(map[string]Schema{"hostname": Str, "version": Str, "uptime_seconds": Number}, "hostname", "version", "uptime_seconds")
	a := []Action{
		{ID: "docker.inspect.get", Effect: "read", Target: "container", Input: single, Output: container, Evidence: "Docker Engine inspect by full ID", Requires: []string{"docker_socket"}},
		{ID: "system.info.get", Effect: "read", Target: "host", Input: hostInput, Output: info, Evidence: "Host name, agent version and uptime", Backend: "auto"},
		{ID: "system.exec.host", Effect: "exec", Target: "host", Input: exec, Output: runSchema(result), Evidence: "Observed exit, bounded stdout/stderr and timeout"},
	}
	for _, v := range []string{"start", "stop", "restart"} {
		a = append(a, Action{ID: "docker.lifecycle." + v, Effect: "write", Target: "container", Input: multi, Output: runSchema(container), Preflight: true, Evidence: "Post-operation inspect of the same ID, state and native version", Requires: []string{"docker_socket"}})
	}
	return append(a, domainActions()...)
}
func Find(w, n string) (Action, bool) {
	for _, a := range Actions {
		if a.Workflow() == w && (a.ID == n || a.ID == w+"."+n) {
			return a, true
		}
	}
	return Action{}, false
}
func (a Action) Targets(m map[string]any) ([]string, error) {
	if !a.Input.Valid(m) {
		return nil, fmt.Errorf("input does not match %s schema", a.ID)
	}
	if a.Domain() != "docker" && a.ID != "system.exec.host" && a.ID != "system.info.get" {
		return a.domainTargets(m)
	}
	if v, ok := m["targets"].([]any); ok {
		var t []string
		for _, i := range v {
			x := i.(string)
			if slices.Contains(t, x) {
				return nil, fmt.Errorf("duplicate target")
			}
			t = append(t, x)
		}
		return t, nil
	}
	if t, ok := m["target"].(string); ok {
		return []string{t}, nil
	}
	return []string{"host"}, nil
}
