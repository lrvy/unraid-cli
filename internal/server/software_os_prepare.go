package server

import (
	"context"
	"errors"
	"strings"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
)

func osSelection(op operation) adapters.OSReleaseSelection {
	version, _ := op.input["version"].(string)
	return adapters.OSReleaseSelection{SHA256: op.input["sha256"].(string), Version: version}
}

func (s *Server) prepareOS(ctx context.Context, op operation) (adapters.Reference, error) {
	expected, ok := strings.CutPrefix(op.versions["host"], s.Backend+":")
	if !ok || expected == "" {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	selection := osSelection(op)
	ref, err := s.Software.PrepareOS(ctx, selection, expected)
	if err != nil {
		return adapters.Reference{}, err
	}
	values := M{}
	for key, val := range ref.Values {
		values[key] = val
	}
	if ref.KeyID != "" || ref.VMState != "" || ref.ExpiresAt != nil || ref.Values["release_sha256"] != selection.SHA256 || selection.Version != "" && ref.Values["version"] != selection.Version ||
		ref.Ref != "os-release-plg:"+ref.Values["version"]+":"+ref.Values["plugin_sha256"] ||
		!catalog.OSPrepareEvidence().Valid(M{"ref": ref.Ref, "values": values}) {
		return adapters.Reference{}, errors.New("invalid selected release receipt")
	}
	return ref, nil
}
