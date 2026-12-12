package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

// render writes the agent's JSON payload in the requested output mode.
// stdout carries data only; diagnostics stay on stderr.
func render(w io.Writer, b []byte, mode string) error {
	b = bytes.TrimSpace(b)
	if mode == "" || mode == "json" {
		_, e := fmt.Fprintln(w, string(b))
		return e
	}
	var v any
	if e := json.Unmarshal(b, &v); e != nil {
		return fmt.Errorf("invalid JSON from agent")
	}
	switch mode {
	case "jsonl":
		return renderJSONL(w, v)
	case "table":
		return renderTable(w, v)
	}
	return fmt.Errorf("unknown output mode %q", mode)
}

func renderJSONL(w io.Writer, v any) error {
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			b, e := json.Marshal(item)
			if e != nil {
				return e
			}
			if _, e = fmt.Fprintln(w, string(b)); e != nil {
				return e
			}
		}
		return nil
	}
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	_, e = fmt.Fprintln(w, string(b))
	return e
}

// renderTable prints objects as KEY/VALUE pairs and arrays of objects as a
// column table, flattening nested objects with dotted keys.
func renderTable(w io.Writer, v any) error {
	switch t := v.(type) {
	case map[string]any:
		rows := flatten("", t)
		keys := make([]string, 0, len(rows))
		width := 0
		for k := range rows {
			keys = append(keys, k)
			if len(k) > width {
				width = len(k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, e := fmt.Fprintf(w, "%-*s  %s\n", width, k, cell(rows[k])); e != nil {
				return e
			}
		}
		return nil
	case []any:
		if len(t) == 0 {
			_, e := fmt.Fprintln(w, "(empty)")
			return e
		}
		var objects []map[string]string
		for _, item := range t {
			m, ok := item.(map[string]any)
			if !ok {
				objects = nil
				break
			}
			objects = append(objects, flatten("", m))
		}
		if objects == nil {
			for _, item := range t {
				if _, e := fmt.Fprintln(w, cell(item)); e != nil {
					return e
				}
			}
			return nil
		}
		seen := map[string]bool{}
		var cols []string
		for _, row := range objects {
			for k := range row {
				if !seen[k] {
					seen[k] = true
					cols = append(cols, k)
				}
			}
		}
		sort.Strings(cols)
		widths := make([]int, len(cols))
		for i, c := range cols {
			widths[i] = len(c)
			for _, row := range objects {
				if len(row[c]) > widths[i] {
					widths[i] = len(row[c])
				}
			}
		}
		for i, c := range cols {
			if _, e := fmt.Fprintf(w, "%-*s  ", widths[i], strings.ToUpper(c)); e != nil {
				return e
			}
		}
		fmt.Fprintln(w)
		for _, row := range objects {
			for i, c := range cols {
				if _, e := fmt.Fprintf(w, "%-*s  ", widths[i], row[c]); e != nil {
					return e
				}
			}
			fmt.Fprintln(w)
		}
		return nil
	}
	_, e := fmt.Fprintln(w, cell(v))
	return e
}

func flatten(prefix string, m map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		switch t := v.(type) {
		case map[string]any:
			for k2, v2 := range flatten(key, t) {
				out[k2] = v2
			}
		case nil:
			out[key] = ""
		default:
			out[key] = cell(v)
		}
	}
	return out
}

func cell(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, e := json.Marshal(v)
	if e != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
