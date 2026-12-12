package server

import (
	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/catalog"
)

// Queuing, starting or retiring a mkdir requires the ordinary directory-create grant
// on the requested share in addition to the host and share queue grants.
func permittedShareQueueOperation(sub auth.Subject, a catalog.Action, input M) bool {
	if (!catalog.ShareQueueDispatchAction(a.ID) && a.ID != "shares.jobs.undo") || input["operation"] != "mkdir" {
		return true
	}
	share, ok := input["share"].(string)
	create, defined := catalog.Find("shares.directory", "create")
	return ok && defined && permitted(sub, create, []string{"share:" + share})
}

func queueChange(op operation) adapters.ShareQueueChange {
	var req adapters.ShareQueueChange
	req.Generation, _ = op.input["generation"].(string)
	req.Job, _ = op.input["job"].(string)
	return req
}

func shareDispatch(op operation) adapters.ShareQueueDispatch {
	var r adapters.ShareQueueDispatch
	r.Generation, _ = op.input["generation"].(string)
	r.Job, _ = op.input["job"].(string)
	r.Share, _ = op.input["share"].(string)
	r.Source, _ = op.input["source"].(string)
	r.Operation, _ = op.input["operation"].(string)
	r.Pattern, _ = op.input["pattern"].(string)
	r.Path, _ = op.input["path"].(string)
	return r
}
