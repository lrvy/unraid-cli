// Package catalog is the wire contract for action discovery, validation and documentation.
package catalog

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type Schema struct {
	Type       string            `json:"type"`
	Properties map[string]Schema `json:"properties,omitempty"`
	Required   []string          `json:"required,omitempty"`
	Items      *Schema           `json:"items,omitempty"`
	Enum       []string          `json:"enum,omitempty"`
	MinLength  *int              `json:"minLength,omitempty"`
	MaxLength  *int              `json:"maxLength,omitempty"`
	WriteOnly  bool              `json:"writeOnly,omitempty"`
	Pattern    string            `json:"pattern,omitempty"`
	Minimum    *int              `json:"minimum,omitempty"`
	Maximum    *int              `json:"maximum,omitempty"`
	MinItems   *int              `json:"minItems,omitempty"`
	MaxItems   *int              `json:"maxItems,omitempty"`
	Additional *bool             `json:"additionalProperties,omitempty"`
	OneOf      []Schema          `json:"oneOf,omitempty"`
}

func Object(p map[string]Schema, required ...string) Schema {
	no := false
	return Schema{Type: "object", Properties: p, Required: required, Additional: &no}
}

var Str = Schema{Type: "string"}
var Number = Schema{Type: "integer"}
var Float = Schema{Type: "number"}
var Bool = Schema{Type: "boolean"}

func integerRange(min, max int) Schema {
	return Schema{Type: "integer", Minimum: &min, Maximum: &max}
}

func array(s Schema, max int) Schema {
	return Schema{Type: "array", Items: &s, MinItems: new(1), MaxItems: &max}
}

// Valid checks a JSON-decoded value against all applicable keywords.
func (s Schema) Valid(v any) bool {
	if len(s.Enum) != 0 {
		x, ok := v.(string)
		if !ok || !slices.Contains(s.Enum, x) {
			return false
		}
	}
	switch x := v.(type) {
	case map[string]any:
		if s.Type != "" && s.Type != "object" {
			return false
		}
		for _, k := range s.Required {
			if _, ok := x[k]; !ok {
				return false
			}
		}
		for k, val := range x {
			if p, ok := s.Properties[k]; ok {
				if !p.Valid(val) {
					return false
				}
			} else if s.Additional != nil && !*s.Additional {
				return false
			}
		}
	case string:
		if s.Type != "" && s.Type != "string" || s.MinLength != nil && utf8.RuneCountInString(x) < *s.MinLength || s.MaxLength != nil && utf8.RuneCountInString(x) > *s.MaxLength {
			return false
		}
		if s.Pattern != "" {
			if ok, _ := regexp.MatchString(s.Pattern, x); !ok {
				return false
			}
		}
	case float64:
		switch s.Type {
		case "integer":
			if math.Trunc(x) != x {
				return false
			}
		case "number", "":
		default:
			return false
		}
		if math.IsNaN(x) || math.IsInf(x, 0) || s.Minimum != nil && x < float64(*s.Minimum) || s.Maximum != nil && x > float64(*s.Maximum) {
			return false
		}
	case []any:
		if s.Type != "" && s.Type != "array" || s.MinItems != nil && len(x) < *s.MinItems || s.MaxItems != nil && len(x) > *s.MaxItems {
			return false
		}
		if s.Items != nil {
			for _, item := range x {
				if !s.Items.Valid(item) {
					return false
				}
			}
		}
	case bool:
		if s.Type != "" && s.Type != "boolean" {
			return false
		}
	case nil:
		if s.Type != "" {
			return false
		}
	default:
		return false
	}
	if len(s.OneOf) != 0 {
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

// SummaryOrTitle renders a stable human title from the action ID when the
// catalog did not set one ("storage.array.status.get" -> "Storage array status").
func (a Action) SummaryOrTitle() string {
	if a.Summary != "" {
		return a.Summary
	}
	parts := strings.Split(a.ID, ".")
	if len(parts) > 1 && (parts[len(parts)-1] == "get" || parts[len(parts)-1] == "list") {
		parts = parts[:len(parts)-1]
	}
	out := make([]string, 0, len(parts))
	for i, p := range parts {
		p = strings.ReplaceAll(p, "_", " ")
		if i > 0 {
			out = append(out, p)
			continue
		}
		if p != "" {
			out = append(out, strings.ToUpper(p[:1])+p[1:])
		}
	}
	return strings.Join(out, " ")
}

// MCPHints expresses the action in MCP tool-annotation terms so an agent can
// decide whether a call needs confirmation or is safe to retry.
func (a Action) MCPHints() map[string]bool {
	read := a.Effect == "read"
	open := a.Backend == "graphql" || strings.HasPrefix(a.ID, "software.") || strings.HasPrefix(a.ID, "network.")
	return map[string]bool{
		"readOnlyHint":    read,
		"destructiveHint": !read,
		"idempotentHint":  read || strings.HasSuffix(a.ID, ".set") || strings.Contains(a.ID, ".assign") || strings.Contains(a.ID, ".unassign"),
		"openWorldHint":   open,
	}
}

type Action struct {
	Backend   string   `json:"backend,omitempty"`
	Requires  []string `json:"requires,omitempty"`
	ID        string   `json:"id"`
	Summary   string   `json:"summary,omitempty"`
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

// Bound explicit selectors, not the inventory expanded from a wildcard.
const maxExplicitTargets = 512

// Mutating actions return a run; the native evidence type varies by action.
func runSchema(evidence Schema) Schema {
	row := Object(map[string]Schema{"target": Str, "status": Str, "evidence": evidence, "not_started": Bool}, "target", "status")
	return Object(map[string]Schema{
		"id": Str, "request_id": Str, "owner": Str, "action": Str, "input_hash": Str,
		"targets": array(Str, maxExplicitTargets), "members": {Type: "array", Items: &Str}, "dispatching": Str,
		"policy_version": Number, "status": Str, "created": Str, "results": {Type: "array", Items: &row},
	}, "id", "request_id", "owner", "action", "input_hash", "targets", "status", "created", "results")
}

func definitions() []Action {
	id := Schema{Type: "string", Pattern: "^[0-9a-f]{64}$"}
	single := Object(map[string]Schema{"target": id}, "target")
	batch := Object(map[string]Schema{"targets": array(id, maxExplicitTargets)}, "targets")
	multi := Schema{Type: "object", OneOf: []Schema{single, batch}}
	container := Object(map[string]Schema{"id": id, "state": Str, "version": Str, "started_at": Str}, "id", "state", "version")
	logsInput := Object(map[string]Schema{"target": id, "tail": integerRange(1, 1000)}, "target")
	logs := Object(map[string]Schema{"id": id, "stdout": Str, "stderr": Str, "truncated": Bool}, "id", "stdout", "stderr", "truncated")
	stats := Object(map[string]Schema{"id": id, "read_at": Str, "cpu_usage_ns": Number, "memory_usage_bytes": Number, "memory_limit_bytes": Number, "network_rx_bytes": Number, "network_tx_bytes": Number}, "id", "read_at", "cpu_usage_ns", "network_rx_bytes", "network_tx_bytes")
	size := Object(map[string]Schema{"id": id, "writable_bytes": Number, "root_fs_bytes": Number}, "id", "writable_bytes", "root_fs_bytes")
	host := Schema{Type: "string", Pattern: "^host$"}
	hostInput := Object(map[string]Schema{"target": host})
	exec := Object(map[string]Schema{"target": host, "argv": array(Str, 128), "timeout": integerRange(1, 300)}, "argv")
	result := Object(map[string]Schema{"exit_code": Number, "stdout": Str, "stderr": Str, "truncated": Bool, "timeout": Bool, "timeout_reason": Str}, "stdout", "stderr", "truncated", "timeout")
	info := Object(map[string]Schema{"hostname": Str, "version": Str, "unraid_version": Str, "uptime_seconds": Number}, "hostname", "version", "uptime_seconds")
	a := []Action{
		{ID: "docker.container.remove", Effect: "write", Target: "container", Input: single, Output: runSchema(Object(map[string]Schema{"id": id, "absent": Bool}, "id", "absent")), Preflight: true, Evidence: "Stopped container deleted without force or volume removal, followed by Engine 404 for the same full ID", Requires: []string{"docker_socket"}},
		{ID: "docker.inspect.get", Effect: "read", Target: "container", Input: single, Output: container, Evidence: "Docker Engine inspect by full ID", Requires: []string{"docker_socket"}},
		{ID: "docker.container.logs.get", Effect: "read", Target: "container", Input: logsInput, Output: logs, Evidence: "Bounded stdout and stderr from the full container ID", Requires: []string{"docker_socket"}},
		{ID: "docker.container.stats.get", Effect: "read", Target: "container", Input: single, Output: stats, Evidence: "Timestamped CPU, memory and network counters from the full container ID", Requires: []string{"docker_socket"}},
		{ID: "docker.container.size.get", Effect: "read", Target: "container", Input: single, Output: size, Evidence: "Docker Engine inspect writable-layer and root filesystem byte counts for the full ID", Requires: []string{"docker_socket"}},
		{ID: "system.info.get", Effect: "read", Target: "host", Input: hostInput, Output: info, Evidence: "Host name, agent version, native Unraid release when available, and uptime", Backend: "auto"},
		{ID: "system.resources.get", Effect: "read", Target: "host", Input: hostInput, Output: Object(map[string]Schema{"cpu_percent": Float, "load1": Float, "load5": Float, "load15": Float, "cores": Number, "memory": Object(map[string]Schema{"total_bytes": Number, "used_bytes": Number, "free_bytes": Number, "available_bytes": Number, "cached_bytes": Number, "swap_total_bytes": Number, "swap_used_bytes": Number}, "total_bytes", "used_bytes")}, "cpu_percent", "cores"), Evidence: "CPU utilization sampled from /proc/stat, load average and memory/swap from /proc/meminfo", Backend: "auto"},
		{ID: "docker.container.exec", Effect: "exec", Target: "container", Input: Object(map[string]Schema{"target": id, "argv": array(Str, 128), "timeout": integerRange(1, 300)}, "target", "argv"), Output: runSchema(result), Preflight: true, Evidence: "Bounded streams and observed exit from the exec instance in the approved container", Requires: []string{"docker_socket"}},
		{ID: "system.exec.host", Effect: "exec", Target: "host", Input: exec, Output: runSchema(result), Evidence: "Observed exit, bounded stdout/stderr and timeout"},
	}
	for _, v := range []string{"start", "stop", "restart", "pause", "unpause"} {
		a = append(a, Action{ID: "docker.lifecycle." + v, Effect: "write", Target: "container", Input: multi, Output: runSchema(container), Preflight: true, Evidence: "Post-operation inspect of the same ID, state and native version", Requires: []string{"docker_socket"}})
	}
	a = append(a, dockerManagementActions()...)
	a = append(a, domainActions()...)
	// Some definitions reuse the same envelope. Bind a separate copy to each
	// action so lookup can discriminate even receipts with no evidence yet.
	for i := range a {
		if a[i].Effect != "read" {
			props := maps.Clone(a[i].Output.Properties)
			props["action"] = Schema{Type: "string", Enum: []string{a[i].ID}}
			a[i].Output.Properties = props
		}
	}
	return a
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
	if a.Domain() == "docker" {
		if err := a.validateDockerInput(m); err != nil {
			return nil, err
		}
		if a.ID == "docker.container.update_image" {
			return imageUpdateTargets(m)
		}
	}
	if strings.HasPrefix(a.ID, "docker.containers.") && (a.ID != "docker.containers.rebuild_all" || m["targets"] == nil) {
		return []string{"*"}, nil
	}
	if a.dockerNamedResource() {
		if t, ok := m["target"].(string); ok {
			return []string{a.Target + ":" + t}, nil
		}
		return []string{"*"}, nil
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
