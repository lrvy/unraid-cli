package adapters

import (
	"strings"
	"testing"
)

func TestManagedMkdirUndoGrantCannotReuseStartOrEnqueue(t *testing.T) {
	keys := []string{"host", "share:media"}
	r := ShareQueueDispatch{Generation: strings.Repeat("a", 64), Job: strings.Repeat("b", 64), Operation: "mkdir", Share: "media", Path: "notes"}
	fresh := WithGrant(t.Context(), undoShareQueue, keys)
	if r.authorized(fresh, undoShareQueue) || !r.authorized(WithShareQueueDirectoryGrant(fresh, "media"), undoShareQueue) {
		t.Fatal("undo directory permission not independently bound")
	}
	for _, action := range []string{enqueueSearch, startSearch} {
		old := WithShareQueueDirectoryGrant(WithGrant(t.Context(), action, keys), "media")
		if r.authorized(WithGrant(old, undoShareQueue, keys), undoShareQueue) {
			t.Fatal("relabelled existing queue grant", action)
		}
	}
}
