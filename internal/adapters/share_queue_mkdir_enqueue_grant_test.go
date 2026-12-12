package adapters

import (
	"strings"
	"testing"
)

func TestManagedMkdirGrantIsBoundToExactQueueAction(t *testing.T) {
	keys := []string{"host", "share:media"}
	r := ShareQueueDispatch{Generation: strings.Repeat("d", 64), Operation: "mkdir", Share: "media", Path: "notes"}
	enqueue := WithShareQueueDirectoryGrant(WithGrant(t.Context(), enqueueSearch, keys), "media")
	if !r.authorized(enqueue, enqueueSearch) || r.authorized(WithGrant(t.Context(), enqueueSearch, keys), enqueueSearch) {
		t.Fatal("wrong independent enqueue permission")
	}
	start := WithShareQueueDirectoryGrant(WithGrant(t.Context(), startSearch, keys), "media")
	if r.authorized(WithGrant(start, enqueueSearch, keys), enqueueSearch) {
		t.Fatal("relabelled a start grant as enqueue")
	}
	r.Job = strings.Repeat("e", 64)
	if r.authorized(enqueue, enqueueSearch) || r.authorized(WithGrant(enqueue, startSearch, keys), startSearch) {
		t.Fatal("accepted a preselected job or relabelled grant")
	}
}
