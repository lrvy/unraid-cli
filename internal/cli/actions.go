package cli

import (
	"encoding/json"
	"flag"
	"io"
	"slices"
	"strings"
)

type actionInfo struct {
	ID      string `json:"id"`
	Domain  string `json:"domain"`
	Effect  string `json:"effect"`
	Target  string `json:"target"`
	Summary string `json:"summary,omitempty"`
	Backend string `json:"backend,omitempty"`
}

// listActions answers the catalog from the agent's own OpenAPI so a caller can
// discover action IDs, effects and input requirements without reading the repo.
func (c client) listActions(args []string) ([]byte, error) {
	f := flag.NewFlagSet("actions", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	domain := f.String("domain", "", "filter by domain")
	effect := f.String("effect", "", "filter by effect: read, write or exec")
	search := f.String("search", "", "match the action ID or summary")
	writes := f.Bool("write", false, "only mutations and exec actions")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 {
		return nil, usage("actions [--domain D] [--effect read|write|exec] [--search S] [--write]")
	}
	doc, e := c.do("GET", "/openapi.json", nil, "")
	if e != nil {
		return nil, e
	}
	var spec struct {
		Paths map[string]struct {
			Post struct {
				Action struct {
					ID      string `json:"id"`
					Effect  string `json:"effect"`
					Target  string `json:"target"`
					Summary string `json:"summary"`
					Backend string `json:"backend"`
				} `json:"x-action"`
			} `json:"post"`
		} `json:"paths"`
	}
	if json.Unmarshal(doc, &spec) != nil {
		return nil, usage("invalid OpenAPI response")
	}
	out := []actionInfo{}
	for _, op := range spec.Paths {
		a := op.Post.Action
		if a.ID == "" {
			continue
		}
		if *domain != "" && !strings.HasPrefix(a.ID, *domain+".") {
			continue
		}
		if *effect != "" && a.Effect != *effect {
			continue
		}
		if *writes && a.Effect == "read" {
			continue
		}
		if *search != "" && !strings.Contains(a.ID, *search) && !strings.Contains(strings.ToLower(a.Summary), strings.ToLower(*search)) {
			continue
		}
		info := actionInfo{ID: a.ID, Effect: a.Effect, Target: a.Target, Summary: a.Summary, Backend: a.Backend}
		if i := strings.IndexByte(a.ID, '.'); i > 0 {
			info.Domain = a.ID[:i]
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b actionInfo) int { return strings.Compare(a.ID, b.ID) })
	return json.Marshal(out)
}
