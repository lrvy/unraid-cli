package server

import (
	"context"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

type shareSummary struct {
	Name      string `json:"name"`
	Comment   string `json:"comment"`
	Export    string `json:"export"`
	Security  string `json:"security"`
	Exclusive string `json:"exclusive"`
	COW       string `json:"cow"`
}

// sharesList answers with objects rather than bare names so a caller gets the
// share's export and policy state without a second round trip.
func (s *Server) sharesList(ctx context.Context, id string) (any, error) {
	names, e := s.Shares.Names(ctx, "")
	if e != nil {
		return nil, e
	}
	items := []shareSummary{}
	for _, name := range names.Items {
		if id != "" && name != id {
			continue
		}
		item := shareSummary{Name: name}
		if f, e := s.Shares.Config(ctx, name); e == nil {
			item.Comment = f.Values["comment"]
			item.Export = f.Values["export"]
			item.Security = f.Values["security"]
			item.Exclusive = f.Values["exclusive"]
			item.COW = f.Values["cow"]
		}
		items = append(items, item)
	}
	if id != "" && len(items) == 0 {
		return nil, adapters.ErrNotApplied
	}
	return map[string]any{"items": items}, nil
}
