package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
	"io"
	"net/http"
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
	inputFile := f.String("input-file", "", "JSON input file")
	apply := f.Bool("apply", false, "confirm mutation")
	dryRun := f.Bool("dry-run", false, "create the plan and stop before applying")
	requestID := f.String("request-id", "", "reuse a mutation request UUID")
	plan := f.String("plan", "", "preflight plan ID")
	if f.Parse(args[2:]) != nil || f.NArg() != 0 {
		return nil, usage("expected --action NAME --input JSON|@file")
	}
	if *name == "" {
		i := strings.LastIndexByte(wf, '.')
		if i < 1 || i+1 >= len(wf) {
			return nil, usage("expected a full action ID or --action NAME")
		}
		wf, *name = wf[:i], wf[i+1:]
	}
	if *inputFile != "" {
		duplicate := false
		f.Visit(func(fl *flag.Flag) {
			if fl.Name == "input" {
				duplicate = true
			}
		})
		if duplicate {
			return nil, usage("choose a single input source")
		}
		*raw = "@" + *inputFile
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
	planning := args[0] == "plan" || *dryRun
	if *dryRun && a.Effect == "read" {
		return nil, usage("--dry-run applies to mutations only")
	}
	if planning && !a.Preflight {
		return nil, usage("preflight unsupported for " + a.ID + "; nothing submitted")
	}
	if !planning && a.Effect != "read" && !*apply {
		return nil, usage("mutation requires --apply; nothing submitted")
	}
	if *requestID != "" && (planning || a.Effect == "read" || !*apply || !uuidRef.MatchString(*requestID)) {
		return nil, usage("--request-id requires a mutation with --apply and a request UUID")
	}
	key := ""
	existing := false
	if !planning && a.Effect != "read" && *apply {
		key = *requestID
		if key == "" {
			key = disk.ID()
		}
		fmt.Fprintln(c.err, key)
		if *requestID != "" && a.Preflight && *plan == "" {
			// An already-dispatched target may no longer exist or be eligible
			// for a new plan. Replay the original request and its input hash.
			_, err := c.do("GET", "/runs/by-request/"+key, nil, "")
			var p *problem
			if err != nil && !(errors.As(err, &p) && p.status == http.StatusNotFound) {
				return nil, err
			}
			existing = err == nil
		}
	}
	if planning || a.Preflight && *plan == "" && !existing {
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
