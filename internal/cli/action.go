package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
	"io"
	"net/url"
	"os"
	"strings"
)

func (c client) action(args []string) ([]byte, error) {
	if len(args) < 2 {
		return nil, usage("workflow name required")
	}
	wf := args[1]
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	name := f.String("action", "", "action name")
	raw := f.String("input", "{}", "JSON or @file")
	apply := f.Bool("apply", false, "confirm mutation")
	plan := f.String("plan", "", "preflight plan ID")
	if f.Parse(args[2:]) != nil || f.NArg() != 0 || *name == "" {
		return nil, usage("expected --action NAME --input JSON|@file")
	}
	if strings.HasPrefix(*raw, "@") {
		b, e := os.ReadFile((*raw)[1:])
		if e != nil {
			return nil, usage("cannot read input file")
		}
		*raw = string(b)
	}
	var in map[string]any
	if json.Unmarshal([]byte(*raw), &in) != nil || in == nil {
		return nil, usage("input must be a JSON object")
	}
	base := "/workflows/" + url.PathEscape(wf)
	path := base + "/actions/" + url.PathEscape(strings.TrimPrefix(*name, wf+"."))
	doc, e := c.do("GET", "/openapi.json", nil, "")
	if e != nil {
		return nil, e
	}
	var spec struct {
		Paths map[string]struct {
			Post struct {
				Action catalog.Action `json:"x-action"`
			} `json:"post"`
		} `json:"paths"`
	}
	if json.Unmarshal(doc, &spec) != nil {
		return nil, fmt.Errorf("invalid OpenAPI response")
	}
	a := spec.Paths[path].Post.Action
	if a.ID == "" {
		return nil, usage("unknown or unauthorized action")
	}
	if _, e := a.Targets(in); e != nil {
		return nil, usage("input does not match action schema")
	}
	planning := args[0] == "plan"
	if !planning && a.Effect != "read" && !*apply {
		return nil, usage("mutation requires --apply; nothing submitted")
	}
	key := ""
	if !planning && *apply {
		key = disk.ID()
		fmt.Fprintln(c.err, key)
	}
	if planning || a.Preflight && *plan == "" {
		b, e := c.do("POST", base+"/plans", map[string]any{"input": in, "action": *name}, "")
		if e != nil || planning {
			return b, e
		}
		var p struct{ ID string }
		if json.Unmarshal(b, &p) != nil || p.ID == "" {
			return nil, fmt.Errorf("invalid plan response")
		}
		*plan = p.ID
	}
	return c.do("POST", path, map[string]any{"input": in, "plan": *plan}, key)
}
